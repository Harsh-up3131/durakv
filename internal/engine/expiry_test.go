package engine

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// withClock runs f with a fake clock that only moves when f sleeps.
func withClock(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, f)
}

func wantTTL(t *testing.T, e *Engine, key string, want int64) {
	t.Helper()
	if got := e.TTL(key); got != want {
		t.Errorf("TTL(%q) = %d, want %d", key, got, want)
	}
}

func TestKeyExpiresExactlyOnTime(t *testing.T) {
	withClock(t, func(t *testing.T) {
		e := New()
		if ok, err := e.SetWithTTL("otp", "1234", Always, 5000); !ok || err != nil {
			t.Fatal(ok, err)
		}
		wantTTL(t, e, "otp", 5000)
		time.Sleep(4999 * time.Millisecond)
		wantValue(t, e, "otp", "1234")
		wantTTL(t, e, "otp", 1)
		time.Sleep(time.Millisecond)
		wantMissing(t, e, "otp")
		wantTTL(t, e, "otp", NoKey)
	})
}

// Every command must treat an expired key as missing. Each gets a new engine,
// because the first look at the key removes it.
func TestExpiredKeyIsMissingForEveryCommand(t *testing.T) {
	for name, check := range map[string]func(*Engine) bool{
		"get":     func(e *Engine) bool { _, ok := e.Get("k"); return !ok },
		"exists":  func(e *Engine) bool { return e.Exists("k") == 0 },
		"del":     func(e *Engine) bool { n, _ := e.Del("k"); return n == 0 },
		"ttl":     func(e *Engine) bool { return e.TTL("k") == NoKey },
		"expire":  func(e *Engine) bool { ok, _ := e.Expire("k", 1000); return !ok },
		"persist": func(e *Engine) bool { ok, _ := e.Persist("k"); return !ok },
		"set nx":  func(e *Engine) bool { ok, _ := e.Set("k", "v", IfMissing); return ok },
		"set xx":  func(e *Engine) bool { ok, _ := e.Set("k", "v", IfExists); return !ok },
		"incr":    func(e *Engine) bool { n, _ := e.Incr("k"); return n == 1 && e.TTL("k") == NoExpiry },
	} {
		t.Run(name, func(t *testing.T) {
			withClock(t, func(t *testing.T) {
				e := New()
				e.SetWithTTL("k", "41", Always, 1000)
				time.Sleep(time.Second)
				if !check(e) {
					t.Error("the expired key was used")
				}
			})
		})
	}
}

func TestWhatHappensToAnExistingExpiry(t *testing.T) {
	withClock(t, func(t *testing.T) {
		e := New()
		e.SetWithTTL("n", "1", Always, 5000)
		e.Incr("n")
		wantTTL(t, e, "n", 5000)
		e.Set("n", "x", IfMissing) // not met, so nothing changes
		wantTTL(t, e, "n", 5000)
		e.Set("n", "1", Always)
		wantTTL(t, e, "n", NoExpiry)

		if ok, _ := e.Persist("n"); ok {
			t.Error("Persist without an expiry = true")
		}
		if ok, _ := e.Expire("n", 3000); !ok {
			t.Error("Expire = false")
		}
		wantTTL(t, e, "n", 3000)
		if ok, _ := e.Persist("n"); !ok {
			t.Error("Persist = false")
		}
		time.Sleep(time.Hour)
		wantValue(t, e, "n", "1")
		if len(e.expiring) != 0 {
			t.Errorf("expiring = %v, want nothing", e.expiring)
		}
	})
}

func TestExpireWithoutTimeLeftDeletes(t *testing.T) {
	for _, ttl := range []int64{0, -1, math.MinInt64} {
		e := New()
		e.Set("k", "v", Always)
		if ok, err := e.Expire("k", ttl); !ok || err != nil {
			t.Errorf("Expire(%d) = %v, %v", ttl, ok, err)
		}
		wantMissing(t, e, "k")
	}
}

func TestInvalidTTL(t *testing.T) {
	e := New()
	e.Set("k", "v", Always)
	for _, ttl := range []int64{0, -1, math.MaxInt64} {
		if _, err := e.SetWithTTL("k", "new", Always, ttl); !errors.Is(err, ErrInvalidExpiry) {
			t.Errorf("SetWithTTL(%d): %v", ttl, err)
		}
	}
	if _, err := e.Expire("k", math.MaxInt64); !errors.Is(err, ErrInvalidExpiry) {
		t.Errorf("Expire: %v", err)
	}
	wantValue(t, e, "k", "v")
	wantTTL(t, e, "k", NoExpiry)
}

func replay(t *testing.T, records []aof.Record) *Engine {
	t.Helper()
	e := New()
	for _, r := range records {
		if err := e.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
	e.RemoveExpired()
	return e
}

func TestExpiryIsLoggedAsAnExactTime(t *testing.T) {
	withClock(t, func(t *testing.T) {
		at := time.Now().UnixMilli() + 5000
		log := &memoryLog{}
		e := New()
		e.LogTo(log)
		e.SetWithTTL("n", "1", Always, 5000)
		e.Incr("n")
		e.Persist("n")
		e.Expire("n", 5000)
		e.Expire("n", 0)
		want := []aof.Record{
			{Op: aof.OpSet, Key: "n", Value: "1", ExpireAt: at},
			{Op: aof.OpSet, Key: "n", Value: "2", ExpireAt: at},
			{Op: aof.OpExpire, Key: "n"},
			{Op: aof.OpExpire, Key: "n", ExpireAt: at},
			{Op: aof.OpDel, Key: "n"},
		}
		if !slices.Equal(log.records, want) {
			t.Errorf("logged %+v\nwant   %+v", log.records, want)
		}

		// Natural expiry adds nothing to the log.
		log.records = nil
		e.SetWithTTL("k", "v", Always, 1000)
		time.Sleep(time.Second)
		e.Get("k")
		e.RemoveExpired()
		if len(log.records) != 1 {
			t.Errorf("logged %+v, want only the set", log.records)
		}
	})
}

func TestRestartDoesNotRestartTheCountdown(t *testing.T) {
	withClock(t, func(t *testing.T) {
		log := &memoryLog{}
		e := New()
		e.LogTo(log)
		e.SetWithTTL("short", "v", Always, 5000)
		e.SetWithTTL("long", "v", Always, 60_000)
		time.Sleep(10 * time.Second)
		e = replay(t, log.records)
		wantTTL(t, e, "long", 50_000)
		if e.Len() != 1 {
			t.Errorf("%d keys after restart, want 1", e.Len())
		}
	})
}

// The case from docs/04-storage.md: replay happens after the first expiry time,
// but the key was made permanent before it. Dropping it early would lose data.
func TestReplayKeepsKeyThatWasMadePermanent(t *testing.T) {
	withClock(t, func(t *testing.T) {
		log := &memoryLog{}
		e := New()
		e.LogTo(log)
		e.SetWithTTL("k", "v", Always, 1000)
		e.Persist("k")
		time.Sleep(time.Hour)
		e = replay(t, log.records)
		wantValue(t, e, "k", "v")
		wantTTL(t, e, "k", NoExpiry)
	})
}

func TestFailedLogKeepsExpiry(t *testing.T) {
	full := errors.New("disk full")
	for name, run := range map[string]func(*Engine) error{
		"set":           func(e *Engine) error { _, err := e.SetWithTTL("k", "new", Always, 1000); return err },
		"expire":        func(e *Engine) error { _, err := e.Expire("k", 1000); return err },
		"expire by now": func(e *Engine) error { _, err := e.Expire("k", 0); return err },
		"persist":       func(e *Engine) error { _, err := e.Persist("k"); return err },
	} {
		e := New()
		e.SetWithTTL("k", "v", Always, 60_000)
		before := contents(e)
		e.LogTo(&memoryLog{err: full})
		if err := run(e); !errors.Is(err, full) {
			t.Errorf("%s: err = %v, want %v", name, err, full)
		}
		if !maps.Equal(contents(e), before) {
			t.Errorf("%s: data = %v, want %v", name, contents(e), before)
		}
	}
}

func TestBackgroundRemovesForgottenKeys(t *testing.T) {
	withClock(t, func(t *testing.T) {
		const n = 1000
		e := New()
		for i := range n {
			e.SetWithTTL("short"+strconv.Itoa(i), "v", Always, 1000)
			e.SetWithTTL("long"+strconv.Itoa(i), "v", Always, 3_600_000)
			e.Set("forever"+strconv.Itoa(i), "v", Always)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go e.RemoveExpiredInBackground(ctx)

		time.Sleep(900 * time.Millisecond)
		if e.Len() != 3*n {
			t.Errorf("%d keys before any expired, want %d", e.Len(), 3*n)
		}
		// Sampling is random, so a few keys can stay for a while. Measured over
		// 300 runs: about 100 are left after 10 seconds, 5 after 30 seconds, and
		// in 3% of runs one after a minute. Five minutes leaves a wide margin.
		time.Sleep(5 * time.Minute)
		if got := e.Len(); got != 2*n {
			t.Errorf("%d keys five minutes later, want %d", got, 2*n)
		}
		cancel()
		synctest.Wait()
	})
}

// When many keys expire together, one sample each time would take far too long:
// these would need 50 seconds.
func TestBackgroundCatchesUpQuickly(t *testing.T) {
	withClock(t, func(t *testing.T) {
		const n = 10_000
		e := New()
		for i := range n {
			e.SetWithTTL(strconv.Itoa(i), "v", Always, 1000)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go e.RemoveExpiredInBackground(ctx)
		time.Sleep(1000*time.Millisecond + 2*expiryInterval)
		synctest.Wait()
		if got := e.Len(); got != 0 {
			t.Errorf("%d of %d expired keys left", got, n)
		}
		cancel()
		synctest.Wait()
	})
}
