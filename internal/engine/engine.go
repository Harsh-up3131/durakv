// Package engine holds the data and applies commands to it. It knows nothing
// about sockets or the wire protocol.
package engine

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

var (
	// ErrNotInteger means the stored value is not a 64-bit decimal integer.
	ErrNotInteger = errors.New("value is not an integer or out of range")
	// ErrOverflow means the result would not fit in 64 bits.
	ErrOverflow = errors.New("increment or decrement would overflow")
)

// Condition limits when Set stores a value.
type Condition int

const (
	Always    Condition = iota // store in every case
	IfMissing                  // NX: only if the key is missing
	IfExists                   // XX: only if the key exists
)

// Engine is an in-memory key-value store. It is safe for concurrent use.
//
// Keys and values are strings because Go strings are immutable and can hold any
// bytes: a stored value can be handed out without copying it, and no caller can
// change it afterwards.
//
// Nobody sees a change before it is in the log. If the log returns an error, the
// data is as it was before. See batch.go.
type Engine struct {
	queue queue // commands that change data, waiting for their turn

	// mu guards the fields below. It is held for the whole of each command,
	// including the log write, so the log has the changes in the order they
	// were made.
	mu   sync.Mutex
	data map[string]*node
	log  Log

	// These follow data. Only store and remove change them, to keep them in
	// step; reads also change the order in usage.
	expiring map[string]struct{} // the keys that have an expiry
	usage    usage               // all nodes, by last use
	used     int64               // total cost of all nodes

	maxMemory int64 // limit for used; 0 means none

	hits, misses, expired, evicted int64 // see Stats

	// For the current batch.
	changes     []aof.Record
	changeBytes int
	undo        []step
	recording   bool // store and remove add to undo

	compacting atomic.Bool // not guarded by mu
}

// Log stores changes so they can be replayed. *aof.Log implements it.
type Log interface {
	Append(records ...aof.Record) error
	Stats() aof.Stats
	Compact(snapshot func(begin func()) []aof.Record) error
}

// noLog is used until LogTo is called.
type noLog struct{}

func (noLog) Append(...aof.Record) error                    { return nil }
func (noLog) Stats() aof.Stats                              { return aof.Stats{} }
func (noLog) Compact(func(begin func()) []aof.Record) error { return nil }

type entry struct {
	value    string
	expireAt int64 // Unix time in milliseconds; 0 means never
}

// New returns an empty engine that keeps data only in memory.
func New() *Engine {
	e := &Engine{data: make(map[string]*node), expiring: make(map[string]struct{}), log: noLog{}}
	e.usage.init()
	return e
}

// lookup returns the entry under key. An expired key counts as missing, and is
// removed. It does not count as a use of the key.
func (e *Engine) lookup(key string) (entry, bool) {
	n, ok := e.data[key]
	if !ok {
		return entry{}, false
	}
	if n.expired() {
		e.remove(key)
		e.expired++
		return entry{}, false
	}
	return n.entry, true
}

// store sets the entry under key and makes it the most recently used. It
// neither logs nor evicts; put does.
func (e *Engine) store(key string, ent entry) {
	n, ok := e.data[key]
	if ok {
		e.remember(step{n, n.entry, n.newer})
		e.unlink(n)
	} else {
		n = &node{key: key}
		e.remember(step{n: n})
	}
	n.entry = ent
	e.link(n, &e.usage.root)
}

func (e *Engine) remove(key string) {
	if n, ok := e.data[key]; ok {
		e.remember(step{n, n.entry, n.newer})
		e.unlink(n)
	}
}

func (e *Engine) remember(s step) {
	if e.recording {
		e.undo = append(e.undo, s)
	}
}

// link adds n to everything that follows data, next to newer in the order of
// use. unlink is the reverse.
func (e *Engine) link(n, newer *node) {
	e.data[n.key] = n
	e.usage.insert(n, newer)
	e.used += cost(n.key, n.entry)
	if n.expireAt != 0 {
		e.expiring[n.key] = struct{}{}
	}
}

func (e *Engine) unlink(n *node) {
	delete(e.data, n.key)
	e.usage.remove(n)
	e.used -= cost(n.key, n.entry)
	delete(e.expiring, n.key)
}

// LogTo makes the engine write all further changes to log.
func (e *Engine) LogTo(log Log) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.log = log
}

// Replay makes a change that was read from the log, without logging it again. It
// keeps keys that have expired: a later record may make them permanent. Call
// RemoveExpired at the end.
func (e *Engine) Replay(r aof.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	switch r.Op {
	case aof.OpSet:
		e.store(r.Key, entry{value: r.Value, expireAt: r.ExpireAt})
	case aof.OpDel:
		e.remove(r.Key)
	case aof.OpExpire:
		if n, ok := e.data[r.Key]; ok {
			ent := n.entry
			ent.expireAt = r.ExpireAt
			e.store(r.Key, ent)
		}
	default:
		return fmt.Errorf("unknown operation %d", r.Op)
	}
	return nil
}

// Set stores value under key, replacing any existing value and expiry. It
// returns false, and changes nothing, if cond is not met or there is an error.
func (e *Engine) Set(key, value string, cond Condition) (bool, error) {
	return e.set(key, entry{value: value}, cond)
}

func (e *Engine) set(key string, ent entry, cond Condition) (stored bool, err error) {
	err = e.write(func() error {
		_, exists := e.lookup(key)
		stored = cond == Always || (cond == IfExists) == exists
		if !stored {
			return nil
		}
		return e.put(setRecord(key, ent), ent)
	})
	return stored && err == nil, err
}

func setRecord(key string, ent entry) aof.Record {
	return aof.Record{Op: aof.OpSet, Key: key, Value: ent.value, ExpireAt: ent.expireAt}
}

// Get returns the value under key. ok is false if the key is missing, which is
// different from a key that holds an empty value.
func (e *Engine) Get(key string) (value string, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	ent, ok := e.lookup(key)
	if ok {
		e.hits++
		e.usage.touch(e.data[key])
	} else {
		e.misses++
	}
	return ent.value, ok
}

// Del removes keys and returns how many were removed. A key given twice is
// removed, and counted, once. On error no key is removed.
func (e *Engine) Del(keys ...string) (removed int, err error) {
	err = e.write(func() error {
		removed = 0
		for _, key := range keys {
			if _, ok := e.lookup(key); ok {
				e.logChange(aof.Record{Op: aof.OpDel, Key: key})
				e.remove(key)
				removed++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// Exists returns how many of the keys exist. As in Redis, a key given twice is
// counted twice, and this does not count as using the keys.
func (e *Engine) Exists(keys ...string) int {
	e.mu.Lock()
	defer e.mu.Unlock()

	found := 0
	for _, key := range keys {
		if _, ok := e.lookup(key); ok {
			found++
		}
	}
	return found
}

// Incr adds 1 to the integer under key and returns the result. A missing key
// counts as 0, and an existing expiry is kept. On error the value is unchanged.
func (e *Engine) Incr(key string) (n int64, err error) {
	err = e.write(func() error {
		ent, exists := e.lookup(key)
		n = 0
		if exists {
			var err error
			if n, err = ParseInt(ent.value); err != nil {
				return err
			}
		}
		if n == math.MaxInt64 {
			return ErrOverflow
		}
		n++
		ent.value = strconv.FormatInt(n, 10)
		return e.put(setRecord(key, ent), ent)
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ParseInt accepts only the form an integer is printed in. Like Redis, it
// rejects "+5", "007" and "-0", which strconv.ParseInt allows.
func ParseInt(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != s {
		return 0, ErrNotInteger
	}
	return n, nil
}

// Len returns the number of keys. As in Redis, it can include keys that have
// expired but have not been removed yet.
func (e *Engine) Len() int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return len(e.data)
}

// Stats describes the engine at one moment. Counts start at zero when the
// program starts.
type Stats struct {
	Keys, Expiring        int   // all keys, and those with an expiry
	MemoryUsed, MaxMemory int64 // estimated, in bytes
	Hits, Misses          int64 // results of Get
	Expired, Evicted      int64 // keys removed for these reasons
	Compacting            bool
	Log                   aof.Stats
}

// Stats returns the current statistics.
func (e *Engine) Stats() Stats {
	e.mu.Lock()
	defer e.mu.Unlock()

	return Stats{
		Keys: len(e.data), Expiring: len(e.expiring),
		MemoryUsed: e.used, MaxMemory: e.maxMemory,
		Hits: e.hits, Misses: e.misses,
		Expired: e.expired, Evicted: e.evicted,
		Compacting: e.compacting.Load(),
		Log:        e.log.Stats(),
	}
}
