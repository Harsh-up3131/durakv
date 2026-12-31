// Package engine holds the data and applies commands to it. It knows nothing
// about sockets or the wire protocol.
package engine

import (
	"errors"
	"math"
	"strconv"
	"sync"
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
type Engine struct {
	mu   sync.Mutex // guards data; held for the whole of each command
	data map[string]entry
}

type entry struct {
	value string
}

// New returns an empty engine.
func New() *Engine {
	return &Engine{data: make(map[string]entry)}
}

// Set stores value under key, replacing any existing value. It returns false,
// and changes nothing, if cond is not met.
func (e *Engine) Set(key, value string, cond Condition) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	_, exists := e.data[key]
	if (cond == IfMissing && exists) || (cond == IfExists && !exists) {
		return false
	}
	e.data[key] = entry{value: value}
	return true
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
// removed, and counted, once.
func (e *Engine) Del(keys ...string) int {
	e.mu.Lock()
	defer e.mu.Unlock()

	removed := 0
	for _, key := range keys {
		if _, ok := e.data[key]; ok {
			delete(e.data, key)
			removed++
		}
	}
	return removed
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
