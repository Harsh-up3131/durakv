package engine

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// openLogged returns an engine with the data in dir and a real log.
func openLogged(t *testing.T, dir string) (*Engine, *aof.Log) {
	t.Helper()
	e := New()
	log, err := aof.Open(dir, aof.Options{Fsync: aof.Never, Logger: slog.New(slog.DiscardHandler)}, e.Replay)
	if err != nil {
		t.Fatal(err)
	}
	e.RemoveExpired()
	e.LogTo(log)
	return e, log
}

func TestCompactionKeepsValuesExpiryAndOrder(t *testing.T) {
	dir := t.TempDir()
	e, log := openLogged(t, dir)
	for i := range 1000 {
		e.Set(strconv.Itoa(i%10), strings.Repeat("v", i), Always)
	}
	e.Expire("4", 3_600_000)
	e.Del("5")
	e.Get("0") // reads are not logged, but the compacted log keeps their order
	if err := e.Compact(); err != nil {
		t.Fatal(err)
	}
	want, wantOrder := contents(e), order(t, e)
	log.Close()

	e, log = openLogged(t, dir)
	defer log.Close()
	if !maps.Equal(contents(e), want) {
		t.Error("data differs after compaction and restart")
	}
	if got := order(t, e); !slices.Equal(got, wantOrder) {
		t.Errorf("order = %q, want %q", got, wantOrder)
	}
}

func TestCompactionDuringConcurrentCommands(t *testing.T) {
	dir := t.TempDir()
	e, log := openLogged(t, dir)
	e.LimitMemory(room(100)) // so that evictions happen as well
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if err := e.Compact(); err != nil {
					t.Error(err)
				}
			}
		}
	}()
	inParallel(func(w int) {
		for i := range 400 {
			key := strconv.Itoa((w*7 + i) % 200)
			switch i % 6 {
			case 0, 1:
				e.Set(key, strconv.Itoa(i), Always)
			case 2:
				e.Incr(key)
			case 3:
				e.Expire(key, 3_600_000)
			case 4:
				e.Persist(key)
			case 5:
				e.Del(key)
			}
		}
	})
	close(stop)
	<-done
	want := contents(e)
	log.Close()
	e, log = openLogged(t, dir)
	defer log.Close()
	if !maps.Equal(contents(e), want) {
		t.Error("data differs after restart")
	}
}

// The trigger compares the log with an estimate of what it would be after
// compaction. The estimate must be exact, apart from the file header.
func TestNeededSizeIsExact(t *testing.T) {
	e, log := openLogged(t, t.TempDir())
	defer log.Close()
	for i := range 100 {
		e.Set(strconv.Itoa(i), strings.Repeat("v", i), Always)
		e.SetWithTTL("ttl"+strconv.Itoa(i), "v", Always, 3_600_000)
	}
	e.Compact()
	const header = 7
	needed := log.Size() - header
	fake := &memoryLog{}
	e.LogTo(fake)
	if fake.size = 2 * needed; e.shouldCompact(0) {
		t.Error("compacts at twice the needed size")
	}
	if fake.size++; !e.shouldCompact(0) {
		t.Error("does not compact above twice the needed size")
	}
	if e.shouldCompact(fake.size) {
		t.Error("compacts a log that is not over the minimum")
	}
}

// countingLog counts compactions, which all fail.
type countingLog struct {
	memoryLog
	size, compactions atomic.Int64
}

func (l *countingLog) Stats() aof.Stats { return aof.Stats{Size: l.size.Load()} }

func (l *countingLog) Compact(func(func()) []aof.Record) error {
	l.compactions.Add(1)
	return errors.New("disk full")
}

func TestCompactAutomatically(t *testing.T) {
	withClock(t, func(t *testing.T) {
		log := &countingLog{}
		e := New()
		e.LogTo(log)
		ctx, cancel := context.WithCancel(t.Context())
		go e.CompactAutomatically(ctx, 1000)
		expect := func(when string, want int64) {
			t.Helper()
			synctest.Wait()
			if got := log.compactions.Load(); got != want {
				t.Errorf("%s: %d compactions, want %d", when, got, want)
			}
		}
		time.Sleep(time.Hour)
		expect("small log", 0)

		log.size.Store(5000)
		time.Sleep(compactCheck)
		expect("large log", 1)
		time.Sleep(compactRetry - time.Second)
		expect("soon after a failure", 1)
		time.Sleep(time.Second)
		expect("a minute after a failure", 2)
		cancel()
		time.Sleep(time.Hour)
		expect("after the end", 2)
	})
}

// blockingLog compacts until it is released.
type blockingLog struct {
	memoryLog
	release chan struct{}
}

func (l *blockingLog) Compact(func(func()) []aof.Record) error { <-l.release; return nil }

func TestOnlyOneCompactionAtATime(t *testing.T) {
	withClock(t, func(t *testing.T) {
		log := &blockingLog{release: make(chan struct{})}
		e := New()
		e.LogTo(log)
		if err := e.StartCompaction(); err != nil {
			t.Fatal(err)
		}
		if err := e.StartCompaction(); err != ErrCompacting {
			t.Errorf("second StartCompaction = %v", err)
		}
		if err := e.Compact(); err != ErrCompacting {
			t.Errorf("Compact = %v", err)
		}
		close(log.release)
		synctest.Wait()
		if err := e.Compact(); err != nil {
			t.Errorf("Compact afterwards = %v", err)
		}
	})
}
