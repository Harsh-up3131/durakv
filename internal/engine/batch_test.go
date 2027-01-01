package engine

import (
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// slowLog lets a test decide when each write finishes, and with what result.
type slowLog struct {
	memoryLog
	started chan []aof.Record
	finish  chan error
}

func newSlowLog() *slowLog {
	return &slowLog{started: make(chan []aof.Record), finish: make(chan error)}
}

func (l *slowLog) Append(records ...aof.Record) error {
	l.started <- slices.Clone(records)
	return <-l.finish
}

// Commands that arrive during a write must share the next one.
func TestWaitingCommandsShareOneWrite(t *testing.T) {
	withClock(t, func(t *testing.T) {
		const waiting = 100
		log := newSlowLog()
		e := New()
		e.LogTo(log)
		var wg sync.WaitGroup
		incr := func() {
			if _, err := e.Incr("n"); err != nil {
				t.Error(err)
			}
		}
		wg.Go(incr)
		<-log.started
		for range waiting {
			wg.Go(incr)
		}
		synctest.Wait() // all are in the queue
		log.finish <- nil
		records := <-log.started
		if len(records) != waiting {
			t.Errorf("second write has %d changes, want %d", len(records), waiting)
		}
		log.finish <- nil
		wg.Wait()
		wantValue(t, e, "n", strconv.Itoa(waiting+1))
		if e.queue.led || e.queue.waiting != nil {
			t.Error("the queue is not idle")
		}
	})
}

// The results of a failed batch must not depend on changes that were undone. Here
// the second SET sees the first one's key, and must not be told that it exists.
func TestEachCommandOfFailedBatchGetsItsOwnResult(t *testing.T) {
	withClock(t, func(t *testing.T) {
		log := newSlowLog()
		e := New()
		e.Set("old", "1", Always)
		e.LogTo(log)
		var wg sync.WaitGroup
		wg.Go(func() { e.Set("x", "1", Always) })
		<-log.started

		full := errors.New("disk full")
		var big, nx, missing error
		var stored bool
		var removed int
		wg.Go(func() { _, big = e.Set("k", strings.Repeat("v", 1000), Always) })
		synctest.Wait() // fixes the order in the queue
		wg.Go(func() { stored, nx = e.Set("k", "small", IfMissing) })
		synctest.Wait()
		wg.Go(func() { removed, missing = e.Del("missing") })
		synctest.Wait()

		log.finish <- nil
		if records := <-log.started; len(records) != 1 {
			t.Errorf("batch has %d changes, want 1", len(records))
		}
		log.finish <- full // the batch
		<-log.started
		log.finish <- full // the big value again, alone
		if records := <-log.started; !slices.Equal(records, []aof.Record{set("k", "small")}) {
			t.Errorf("logged %+v, want the small value", records)
		}
		log.finish <- nil
		wg.Wait()
		if big != full || nx != nil || !stored || missing != nil || removed != 0 {
			t.Errorf("big: %v; small: %v, %v; missing: %d, %v", big, stored, nx, removed, missing)
		}
		wantValue(t, e, "k", "small")
		wantValue(t, e, "old", "1")
	})
}

func TestBatchLimits(t *testing.T) {
	for name, tt := range map[string]struct{ requests, size, want int }{
		"number": {maxBatch + 500, 1, maxBatch},
		"bytes":  {10, maxBatchBytes/4 + 1, 4},
	} {
		t.Run(name, func(t *testing.T) {
			withClock(t, func(t *testing.T) {
				log := newSlowLog()
				e := New()
				e.LogTo(log)
				var wg sync.WaitGroup
				value := strings.Repeat("v", tt.size)
				for i := range tt.requests + 1 {
					wg.Go(func() {
						if _, err := e.Set(strconv.Itoa(i), value, Always); err != nil {
							t.Error(err)
						}
					})
				}
				synctest.Wait()
				first := len(<-log.started)
				synctest.Wait()
				log.finish <- nil
				if got := len(<-log.started); got != tt.want {
					t.Errorf("batch has %d changes, want %d", got, tt.want)
				}
				log.finish <- nil
				left := tt.requests + 1 - first - tt.want
				for left > 0 {
					left -= len(<-log.started)
					log.finish <- nil
				}
				wg.Wait()
				if e.Len() != tt.requests+1 {
					t.Errorf("%d keys, want %d", e.Len(), tt.requests+1)
				}
			})
		})
	}
}

// After a failed batch, everything must be as before: values, expiries, order of
// use, memory and counts. Each batch is random and causes many evictions.
func TestFailedBatchIsUndoneExactly(t *testing.T) {
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 0))
	e, log := limited(t, room(12))
	change := func() *request {
		key := strconv.Itoa(r.IntN(20))
		size, ttl := r.IntN(300), int64(r.IntN(3_600_000)-1000)
		kind := r.IntN(4)
		return &request{run: func() error {
			ent, ok := e.lookup(key)
			switch {
			case kind == 0 && ok:
				e.logChange(del(key))
				e.remove(key)
			case kind == 1 && ok:
				return e.setExpiry(key, ent, 1<<60+ttl)
			case kind >= 2:
				ent := entry{value: strings.Repeat("v", size)}
				return e.put(setRecord(key, ent), ent)
			}
			return nil
		}}
	}
	for range 5000 {
		batch := make([]*request, 1+r.IntN(20))
		for i := range batch {
			batch[i] = change()
		}
		data, keys, stats := contents(e), order(t, e), e.Stats()
		log.err = errors.New("disk full")
		e.mu.Lock()
		_, err := e.try(batch)
		e.mu.Unlock()
		if err != nil && (!maps.Equal(contents(e), data) || !slices.Equal(order(t, e), keys) || e.Stats() != stats) {
			t.Fatalf("after a failed batch:\nkeys  %q\nwant  %q\nstats %+v\nwant  %+v", order(t, e), keys, e.Stats(), stats)
		}
		log.err = nil
		e.mu.Lock()
		e.try(batch[:1+r.IntN(len(batch))]) // so that the next round starts from other data
		e.mu.Unlock()
		order(t, e)
	}
	if again := replay(t, log.records); !maps.Equal(contents(again), contents(e)) {
		t.Error("replaying the log gives different data")
	}
}
