// Package engine holds the data and applies commands to it. It knows nothing
// about sockets or the wire protocol.
package engine

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"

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
// Every change is written to the log before it is made in memory. If the log
// returns an error, memory is not changed.
type Engine struct {
	// mu guards the fields below. It is held for the whole of each command,
	// including the log write, so the log has the changes in the order they
	// were made.
	mu   sync.Mutex
	data map[string]entry
	log  Log
}

// Log stores changes so they can be replayed. *aof.Log implements it.
type Log interface {
	Append(records ...aof.Record) error
}

// noLog is used until LogTo is called.
type noLog struct{}

func (noLog) Append(...aof.Record) error { return nil }

type entry struct {
	value string
}

// New returns an empty engine that keeps data only in memory.
func New() *Engine {
	return &Engine{data: make(map[string]entry), log: noLog{}}
}

// LogTo makes the engine write all further changes to log.
func (e *Engine) LogTo(log Log) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.log = log
}

// Replay makes a change that was read from the log, without logging it again.
func (e *Engine) Replay(r aof.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Ignoring an expiry would keep a key forever, so refuse it until the
	// engine supports expiry.
	if r.ExpireAt != 0 || r.Op == aof.OpExpire {
		return errors.New("expiry is not supported yet")
	}
	switch r.Op {
	case aof.OpSet:
		e.data[r.Key] = entry{value: r.Value}
	case aof.OpDel:
		delete(e.data, r.Key)
	default:
		return fmt.Errorf("unknown operation %d", r.Op)
	}
	return nil
}

// Set stores value under key, replacing any existing value. It returns false,
// and changes nothing, if cond is not met or there is an error.
func (e *Engine) Set(key, value string, cond Condition) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	_, exists := e.data[key]
	if (cond == IfMissing && exists) || (cond == IfExists && !exists) {
		return false, nil
	}
	if err := e.log.Append(aof.Record{Op: aof.OpSet, Key: key, Value: value}); err != nil {
		return false, err
	}
	e.data[key] = entry{value: value}
	return true, nil
}

// Get returns the value under key. ok is false if the key is missing, which is
// different from a key that holds an empty value.
func (e *Engine) Get(key string) (value string, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	ent, ok := e.data[key]
	return ent.value, ok
}

// Del removes keys and returns how many were removed. A key given twice is
// removed, and counted, once. On error no key is removed.
func (e *Engine) Del(keys ...string) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	var records []aof.Record
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if _, ok := e.data[key]; ok && !seen[key] {
			seen[key] = true
			records = append(records, aof.Record{Op: aof.OpDel, Key: key})
		}
	}
	if len(records) == 0 {
		return 0, nil
	}
	if err := e.log.Append(records...); err != nil {
		return 0, err
	}
	for _, r := range records {
		delete(e.data, r.Key)
	}
	return len(records), nil
}

// Exists returns how many of the keys exist. As in Redis, a key given twice is
// counted twice.
func (e *Engine) Exists(keys ...string) int {
	e.mu.Lock()
	defer e.mu.Unlock()

	found := 0
	for _, key := range keys {
		if _, ok := e.data[key]; ok {
			found++
		}
	}
	return found
}

// Incr adds 1 to the integer under key and returns the result. A missing key
// counts as 0. On error the value is unchanged.
func (e *Engine) Incr(key string) (int64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	ent, exists := e.data[key]
	var n int64
	if exists {
		var err error
		if n, err = parseInt(ent.value); err != nil {
			return 0, err
		}
	}
	if n == math.MaxInt64 {
		return 0, ErrOverflow
	}
	n++
	ent.value = strconv.FormatInt(n, 10)
	if err := e.log.Append(aof.Record{Op: aof.OpSet, Key: key, Value: ent.value}); err != nil {
		return 0, err
	}
	e.data[key] = ent
	return n, nil
}

// parseInt accepts only the form an integer is printed in. Like Redis, it
// rejects "+5", "007" and "-0", which strconv.ParseInt allows.
func parseInt(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != s {
		return 0, ErrNotInteger
	}
	return n, nil
}

// Len returns the number of keys.
func (e *Engine) Len() int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return len(e.data)
}
