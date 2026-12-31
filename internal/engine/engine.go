// Package engine holds the data and applies commands to it. It knows nothing
// about sockets or the wire protocol.
package engine

// Engine is an in-memory key-value store.
//
// Keys and values are strings because Go strings are immutable and can hold any
// bytes: a stored value can be handed out without copying it, and no caller can
// change it afterwards.
type Engine struct {
	data map[string]entry
}

type entry struct {
	value string
}

// New returns an empty engine.
func New() *Engine {
	return &Engine{data: make(map[string]entry)}
}

// Set stores value under key, replacing any existing value.
func (e *Engine) Set(key, value string) {
	e.data[key] = entry{value: value}
}

// Get returns the value under key. ok is false if the key is missing, which is
// different from a key that holds an empty value.
func (e *Engine) Get(key string) (value string, ok bool) {
	ent, ok := e.data[key]
	return ent.value, ok
}

// Del removes keys and returns how many were removed. A key given twice is
// removed, and counted, once.
func (e *Engine) Del(keys ...string) int {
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
	found := 0
	for _, key := range keys {
		if _, ok := e.data[key]; ok {
			found++
		}
	}
	return found
}
