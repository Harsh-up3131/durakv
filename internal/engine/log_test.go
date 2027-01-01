package engine

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// memoryLog keeps records in memory. Like the real log, it is only called while
// the engine holds its lock, so it needs none.
type memoryLog struct {
	records  []aof.Record
	err      error
	onAppend func()

	size int64 // what Size returns
}

func (l *memoryLog) Append(records ...aof.Record) error {
	if l.onAppend != nil {
		l.onAppend()
	}
	if l.err != nil {
		return l.err
	}
	l.records = append(l.records, records...)
	return nil
}

func (l *memoryLog) Stats() aof.Stats { return aof.Stats{Size: l.size} }

func (l *memoryLog) Compact(snapshot func(begin func()) []aof.Record) error {
	if l.err != nil {
		return l.err
	}
	l.records = snapshot(func() {})
	return nil
}

func set(key, value string) aof.Record { return aof.Record{Op: aof.OpSet, Key: key, Value: value} }
func del(key string) aof.Record        { return aof.Record{Op: aof.OpDel, Key: key} }

// Each command starts with a=1 and b=text.
var logTests = []struct {
	name string
	run  func(*Engine) error
	want []aof.Record
}{
	{"set", func(e *Engine) error { _, err := e.Set("k", "v", Always); return err }, []aof.Record{set("k", "v")}},
	{"incr stores the result", func(e *Engine) error { _, err := e.Incr("a"); return err }, []aof.Record{set("a", "2")}},
	{"del", func(e *Engine) error { _, err := e.Del("a", "x", "b", "a"); return err }, []aof.Record{del("a"), del("b")}},

	{"set with unmet condition", func(e *Engine) error { _, err := e.Set("a", "v", IfMissing); return err }, nil},
	{"del of a missing key", func(e *Engine) error { _, err := e.Del("x"); return err }, nil},
	{"incr of text", func(e *Engine) error { e.Incr("b"); return nil }, nil},
	{"reads", func(e *Engine) error { e.Get("a"); e.Exists("a"); e.Len(); return nil }, nil},
}

func startLogged(log Log) *Engine {
	e := New()
	e.Set("a", "1", Always)
	e.Set("b", "text", Always)
	e.LogTo(log)
	return e
}

func TestWhatIsLogged(t *testing.T) {
	for _, tt := range logTests {
		t.Run(tt.name, func(t *testing.T) {
			log := &memoryLog{}
			if err := tt.run(startLogged(log)); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(log.records, tt.want) {
				t.Errorf("logged %+v, want %+v", log.records, tt.want)
			}
		})
	}
}

// Nobody may see a change before it is in the log, and if that fails nothing may
// change.
func TestChangesAreSeenOnlyAfterLog(t *testing.T) {
	full := errors.New("disk full")
	for _, tt := range logTests {
		if tt.want == nil {
			continue
		}
		t.Run(tt.name, func(t *testing.T) {
			log := &memoryLog{err: full}
			e := startLogged(log)
			before := contents(e)
			if err := tt.run(e); !errors.Is(err, full) {
				t.Errorf("err = %v, want %v", err, full)
			}
			if !maps.Equal(contents(e), before) {
				t.Errorf("data = %v after a failed log write, want %v", contents(e), before)
			}
			log.err = nil
			log.onAppend = func() {
				if e.mu.TryLock() {
					t.Error("other commands can run while the log is written")
					e.mu.Unlock()
				}
			}
			if err := tt.run(e); err != nil {
				t.Error(err)
			}
		})
	}
}

// Whatever order concurrent commands run in, the log must have the same order,
// so replaying it gives the same data.
func TestReplayAfterConcurrentChangesGivesSameData(t *testing.T) {
	log := &memoryLog{}
	e := New()
	e.LogTo(log)
	inParallel(func(w int) {
		for i := range 200 {
			key := strconv.Itoa(i % 5)
			switch (w + i) % 7 {
			case 4:
				e.SetWithTTL(key, "0", Always, 3_600_000)
			case 5:
				e.Expire(key, 3_600_000)
			case 6:
				e.Persist(key)
			case 0:
				e.Set(key, strconv.Itoa(w*1000+i), Always)
			case 1:
				e.Del(key)
			case 2:
				e.Set(key, "0", IfMissing)
			default:
				e.Incr(key)
			}
		}
	})
	again := New()
	for _, r := range log.records {
		if err := again.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
	if !maps.Equal(contents(again), contents(e)) {
		t.Errorf("replayed %v, want %v", contents(again), contents(e))
	}
}

func TestReplayRefusesUnknownOperation(t *testing.T) {
	if err := New().Replay(aof.Record{Op: 99, Key: "k"}); err == nil {
		t.Error("Replay succeeded")
	}
}
