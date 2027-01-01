package engine

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// contents returns a copy of the data.
func contents(e *Engine) map[string]entry {
	m := make(map[string]entry, len(e.data))
	for key, n := range e.data {
		m[key] = n.entry
	}
	return m
}

// order returns the keys, least recently used first, and checks that the list
// is linked correctly both ways and that the other fields agree with it.
func order(t *testing.T, e *Engine) []string {
	t.Helper()
	var keys []string
	var used int64
	expiring := 0
	for n := e.usage.root.newer; n != &e.usage.root; n = n.newer {
		if n.newer.older != n || n.older.newer != n || e.data[n.key] != n {
			t.Fatalf("list is broken at %q", n.key)
		}
		keys = append(keys, n.key)
		used += cost(n.key, n.entry)
		if n.expireAt != 0 {
			expiring++
		}
	}
	if len(keys) != len(e.data) || used != e.used || expiring != len(e.expiring) {
		t.Fatalf("list has %d keys, %d bytes, %d expiring; engine has %d, %d, %d",
			len(keys), used, expiring, len(e.data), e.used, len(e.expiring))
	}
	return keys
}

// room returns a limit for n keys of one byte with values of one byte.
func room(n int) int64 { return int64(n) * cost("k", entry{value: "v"}) }

func limited(t *testing.T, limit int64) (*Engine, *memoryLog) {
	t.Helper()
	log := &memoryLog{}
	e := New()
	e.LogTo(log)
	if _, err := e.LimitMemory(limit); err != nil {
		t.Fatal(err)
	}
	return e, log
}

func TestWhatCountsAsUse(t *testing.T) {
	for name, tt := range map[string]struct {
		run  func(*Engine)
		used bool
	}{
		"get":                 {func(e *Engine) { e.Get("a") }, true},
		"set":                 {func(e *Engine) { e.Set("a", "1", Always) }, true},
		"incr":                {func(e *Engine) { e.Incr("a") }, true},
		"expire":              {func(e *Engine) { e.Expire("a", 1000) }, true},
		"exists":              {func(e *Engine) { e.Exists("a") }, false},
		"ttl":                 {func(e *Engine) { e.TTL("a") }, false},
		"set that is refused": {func(e *Engine) { e.Set("a", "1", IfMissing) }, false},
		"get of another key":  {func(e *Engine) { e.Get("x") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := New()
			for _, key := range []string{"a", "b", "c"} {
				e.Set(key, "1", Always)
			}
			tt.run(e)
			want := []string{"a", "b", "c"}
			if tt.used {
				want = []string{"b", "c", "a"}
			}
			if got := order(t, e); !slices.Equal(got, want) {
				t.Errorf("order = %q, want %q", got, want)
			}
		})
	}
}

func TestEvictsLeastRecentlyUsed(t *testing.T) {
	e, log := limited(t, room(3))
	for _, key := range []string{"a", "b", "c"} {
		e.Set(key, "v", Always)
	}
	e.Get("a")
	log.records = nil
	e.Set("d", "v", Always)
	if got := order(t, e); !slices.Equal(got, []string{"c", "a", "d"}) {
		t.Errorf("keys = %q, want b evicted", got)
	}
	if want := []aof.Record{del("b"), set("d", "v")}; !slices.Equal(log.records, want) {
		t.Errorf("logged %+v, want %+v", log.records, want)
	}
	if e.MemoryUsed() != room(3) {
		t.Errorf("used = %d, want %d", e.MemoryUsed(), room(3))
	}
}

// Every change that needs more memory must make room, and must never do so by
// evicting the key it is changing.
func TestGrowingKeyEvictsOthers(t *testing.T) {
	for name, grow := range map[string]func(*Engine) error{
		"set":    func(e *Engine) error { _, err := e.Set("a", "vv", Always); return err },
		"incr":   func(e *Engine) error { _, err := e.Incr("a"); return err }, // 9 to 10
		"expire": func(e *Engine) error { _, err := e.Expire("a", 1000); return err },
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := limited(t, room(3))
			e.Set("a", "9", Always) // the least recently used
			e.Set("b", "v", Always)
			e.Set("c", "v", Always)
			if err := grow(e); err != nil {
				t.Fatal(err)
			}
			if got := order(t, e); !slices.Equal(got, []string{"c", "a"}) {
				t.Errorf("keys = %q, want c and a", got)
			}
		})
	}
}

func TestTooLargeForLimit(t *testing.T) {
	e, log := limited(t, room(2))
	e.Set("a", "v", Always)
	e.Set("b", "v", Always)
	log.records = nil
	for _, key := range []string{"a", "new"} {
		if _, err := e.Set(key, strings.Repeat("v", int(room(2))), Always); err != ErrTooLarge {
			t.Errorf("Set(%q) = %v, want ErrTooLarge", key, err)
		}
	}
	if got := order(t, e); !slices.Equal(got, []string{"a", "b"}) || log.records != nil {
		t.Errorf("keys = %q, logged %+v; want no change", got, log.records)
	}
	// A value that exactly fits may take all the room.
	if _, err := e.Set("c", strings.Repeat("v", int(room(2)-cost("c", entry{}))), Always); err != nil {
		t.Errorf("Set of the largest value = %v", err)
	}
	if got := order(t, e); !slices.Equal(got, []string{"c"}) {
		t.Errorf("keys = %q, want c", got)
	}
}

func TestFailedLogEvictsNothing(t *testing.T) {
	e, log := limited(t, room(2))
	e.Set("a", "v", Always)
	e.Set("b", "v", Always)
	log.err = errors.New("disk full")
	if _, err := e.Set("c", "v", Always); err != log.err {
		t.Errorf("Set = %v", err)
	}
	if got := order(t, e); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("keys = %q, want a and b", got)
	}
}

func TestExpiredKeyIsEvictedWithoutLogging(t *testing.T) {
	withClock(t, func(t *testing.T) {
		e, log := limited(t, room(2)+expiryOverhead)
		e.SetWithTTL("a", "v", Always, 1000)
		e.Set("b", "v", Always)
		time.Sleep(time.Second)
		log.records = nil
		e.Set("c", "v", Always)
		if want := []aof.Record{set("c", "v")}; !slices.Equal(log.records, want) {
			t.Errorf("logged %+v, want %+v", log.records, want)
		}
		if got := order(t, e); !slices.Equal(got, []string{"b", "c"}) {
			t.Errorf("keys = %q", got)
		}
	})
}

// A lower limit at the next start must evict at once, and for good.
func TestLimitAppliesToExistingData(t *testing.T) {
	const n = 2500 // several batches
	log := &memoryLog{}
	e := New()
	e.LogTo(log)
	e.Set("", "", Always) // also a key like any other
	for i := range n {
		e.Set(strconv.Itoa(i), "v", Always)
	}
	limit := cost("2499", entry{value: "v"}) * 10
	evicted, err := e.LimitMemory(limit)
	if err != nil || evicted != n+1-10 {
		t.Errorf("evicted %d, %v; want %d", evicted, err, n+1-10)
	}
	if got := order(t, e); len(got) != 10 || got[9] != "2499" {
		t.Errorf("keys = %q, want the last 10", got)
	}
	if again := replay(t, log.records); !maps.Equal(contents(again), contents(e)) {
		t.Errorf("evicted keys are back after a restart: %d keys", again.Len())
	}
	if evicted, _ := e.LimitMemory(0); evicted != 0 {
		t.Errorf("no limit evicted %d keys", evicted)
	}
}

// Runs random commands on the engine and on a model that is slow but obviously
// right: a slice in order of use. They must always agree.
func TestMatchesSimpleModel(t *testing.T) {
	type item struct {
		key string
		entry
	}
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 0))
	limit := room(12)
	e, log := limited(t, limit)
	var model []item
	find := func(key string) int { return slices.IndexFunc(model, func(i item) bool { return i.key == key }) }
	store := func(key string, ent entry) bool {
		if cost(key, ent) > limit {
			return false
		}
		if i := find(key); i >= 0 {
			model = slices.Delete(model, i, i+1)
		}
		total := cost(key, ent)
		for _, i := range model {
			total += cost(i.key, i.entry)
		}
		for total > limit {
			total -= cost(model[0].key, model[0].entry)
			model = model[1:]
		}
		model = append(model, item{key, ent})
		return true
	}

	for step := range 20_000 {
		key := strconv.Itoa(r.IntN(20))
		i := find(key)
		var what string
		switch r.IntN(6) {
		case 0, 1:
			value := strings.Repeat("1", r.IntN(10))
			if r.IntN(10) == 0 {
				value = strings.Repeat("1", r.IntN(int(limit)*5/4))
			}
			what = fmt.Sprintf("SET %s (%d bytes)", key, len(value))
			ok, err := e.Set(key, value, Always)
			if want := store(key, entry{value: value}); ok != want || (err == nil) != want {
				t.Fatalf("step %d, %s: %v, %v; want %v", step, what, ok, err, want)
			}
		case 2:
			what = "GET " + key
			value, ok := e.Get(key)
			if ok != (i >= 0) || (ok && value != model[i].value) {
				t.Fatalf("step %d, %s: %q, %v", step, what, value, ok)
			}
			if ok {
				store(key, model[i].entry)
			}
		case 3:
			what = "DEL " + key
			n, _ := e.Del(key)
			if (n == 1) != (i >= 0) {
				t.Fatalf("step %d, %s: %d", step, what, n)
			}
			if i >= 0 {
				model = slices.Delete(model, i, i+1)
			}
		case 4:
			what = "EXPIRE " + key
			e.Expire(key, 3_600_000)
			if i >= 0 {
				// The exact time is not compared, only that there is one.
				ent := model[i].entry
				ent.expireAt = 1
				store(key, ent)
			}
		case 5:
			what = "PERSIST " + key
			e.Persist(key)
			if i >= 0 && model[i].expireAt != 0 {
				store(key, entry{value: model[i].value})
			}
		}
		var want []string
		for _, i := range model {
			want = append(want, i.key)
			if got := e.data[i.key]; got == nil || got.value != i.value || (got.expireAt != 0) != (i.expireAt != 0) {
				t.Fatalf("step %d, %s: %q differs from the model", step, what, i.key)
			}
		}
		if got := order(t, e); !slices.Equal(got, want) {
			t.Fatalf("step %d, %s:\nkeys  %q\nmodel %q", step, what, got, want)
		}
		if e.used > limit {
			t.Fatalf("step %d, %s: used %d of %d", step, what, e.used, limit)
		}
	}
	if again := replay(t, log.records); !maps.Equal(contents(again), contents(e)) {
		t.Error("replaying the log gives different data")
	}
}

func TestConcurrentUseStaysUnderLimit(t *testing.T) {
	limit := room(50)
	e, log := limited(t, limit)
	inParallel(func(w int) {
		for i := range 300 {
			key := strconv.Itoa((w*7 + i) % 200)
			e.Set(key, strings.Repeat("v", i%100), Always)
			e.Get(key)
			e.Incr("n" + key)
			e.Expire(key, 3_600_000)
			if used := e.MemoryUsed(); used > limit {
				t.Errorf("used %d of %d", used, limit)
				return
			}
		}
	})
	order(t, e)
	if again := replay(t, log.records); !maps.Equal(contents(again), contents(e)) {
		t.Error("replaying the log gives different data")
	}
}

// The limit only protects the computer if the estimate is close to real use.
func TestMemoryEstimate(t *testing.T) {
	heap := func() int64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	for _, ttl := range []int64{0, 3_600_000} {
		for _, size := range []int{1, 100, 1000} {
			before := heap()
			e := New()
			for i := range 100_000 {
				key, value := "key:"+strconv.Itoa(i), strings.Repeat("v", size)
				if ttl == 0 {
					e.Set(key, value, Always)
				} else {
					e.SetWithTTL(key, value, Always, ttl)
				}
			}
			real := heap() - before
			if ratio := float64(real) / float64(e.MemoryUsed()); ratio < 0.8 || ratio > 1.2 {
				t.Errorf("values of %d bytes, TTL %d: real use is %.2f times the estimate", size, ttl, ratio)
			}
			runtime.KeepAlive(e)
		}
	}
}

func TestStats(t *testing.T) {
	withClock(t, func(t *testing.T) {
		e, log := limited(t, room(4)+expiryOverhead)
		log.size = 123
		e.Set("a", "v", Always)
		e.Set("b", "v", Always)
		e.Get("a")
		e.Get("a")
		e.Get("x")
		e.Exists("a", "x") // not counted
		e.SetWithTTL("t", "v", Always, 1000)
		e.SetWithTTL("u", "v", Always, 1000) // evicts b
		time.Sleep(time.Second)
		e.Get("t") // expired: also a miss
		e.Get("a") // leaves u as the least recently used
		e.Set("c", "v", Always)
		e.Set("d", "v", Always)
		e.Set("e", "v", Always) // u is expired, so it is not an eviction
		want := Stats{
			Keys: 4, MemoryUsed: room(4), MaxMemory: room(4) + expiryOverhead,
			Hits: 3, Misses: 2, Expired: 2, Evicted: 1,
			Log: aof.Stats{Size: 123},
		}
		if got := e.Stats(); got != want {
			t.Errorf("got  %+v\nwant %+v", got, want)
		}
	})
}
