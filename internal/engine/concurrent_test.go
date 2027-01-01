package engine

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

const workers = 50

// inParallel runs f in many goroutines, released together, and waits for them.
func inParallel(f func(worker int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			f(w)
		}()
	}
	close(start)
	wg.Wait()
}

func TestConcurrentIncrLosesNoUpdates(t *testing.T) {
	const perWorker = 1000
	e := New()
	inParallel(func(int) {
		for range perWorker {
			if _, err := e.Incr("n"); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wantValue(t, e, "n", strconv.Itoa(workers*perWorker))
}

func TestConcurrentSetIfMissingHasOneWinner(t *testing.T) {
	for range 100 {
		e := New()
		var wins, winner atomic.Int64
		inParallel(func(w int) {
			if ok, _ := e.Set("lock", strconv.Itoa(w), IfMissing); ok {
				wins.Add(1)
				winner.Store(int64(w))
			}
		})
		if wins.Load() != 1 {
			t.Fatalf("%d callers won, want 1", wins.Load())
		}
		wantValue(t, e, "lock", strconv.FormatInt(winner.Load(), 10))
	}
}

func TestConcurrentDelCountsEachKeyOnce(t *testing.T) {
	const keys = 100
	e := New()
	names := make([]string, keys)
	for i := range names {
		names[i] = strconv.Itoa(i)
		e.Set(names[i], "v", Always)
	}
	var removed atomic.Int64
	inParallel(func(int) {
		n, _ := e.Del(names...)
		removed.Add(int64(n))
	})
	if removed.Load() != keys {
		t.Errorf("removed %d in total, want %d", removed.Load(), keys)
	}
}

// Every method runs at once here, so the race detector sees each pair.
func TestConcurrentMixedCommands(t *testing.T) {
	e := New()
	inParallel(func(w int) {
		own := "own" + strconv.Itoa(w)
		for i := range 200 {
			want := strconv.Itoa(i)
			e.Set(own, want, Always)
			if got, ok := e.Get(own); !ok || got != want {
				t.Errorf("Get(%q) = %q, %v; want %q, true", own, got, ok, want)
				return
			}
			e.Set("shared", want, Always)
			e.Get("shared")
			e.Exists("shared", own)
			e.Incr("shared")
			e.Del("shared")
		}
	})
}
