package engine

import (
	"errors"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// ErrTooLarge means a key and its value don't fit in the memory limit, even if
// every other key were evicted.
var ErrTooLarge = errors.New("key and value do not fit in the memory limit")

// Estimated memory for one key besides its own bytes and those of its value: the
// node, its places in the maps, and rounding by the allocator. Measured with up
// to 160,000 keys, it was 112 to 144 bytes, and 34 to 53 more with an expiry.
// TestMemoryEstimate compares the estimate with real use.
const (
	overhead       = 128
	expiryOverhead = 48
)

// node is an entry and its place in the order of use.
type node struct {
	key string
	entry
	newer, older *node
}

func cost(key string, ent entry) int64 {
	c := int64(len(key)) + int64(len(ent.value)) + overhead
	if ent.expireAt != 0 {
		c += expiryOverhead
	}
	return c
}

// usage lists nodes by when they were last used. It is a ring through root:
// root.older is the most recently used node, root.newer the least recently
// used. Its methods take the same time for any number of nodes.
type usage struct {
	root node
}

func (u *usage) init() {
	u.root.newer, u.root.older = &u.root, &u.root
}

// insert puts n in the list as the next older node after newer. After root, n is
// the most recently used.
func (u *usage) insert(n, newer *node) {
	n.newer, n.older = newer, newer.older
	n.newer.older, n.older.newer = n, n
}

func (u *usage) remove(n *node) {
	n.newer.older, n.older.newer = n.older, n.newer
	n.newer, n.older = nil, nil
}

func (u *usage) touch(n *node) {
	u.remove(n)
	u.insert(n, &u.root)
}

// victims returns the least recently used nodes that must go so that memory use
// can change by extra bytes. It never includes keep, and returns nil if there
// is enough room. It changes nothing.
func (e *Engine) victims(extra int64, keep *node) []*node {
	if e.maxMemory == 0 {
		return nil
	}
	var victims []*node
	tooMuch := e.used + extra - e.maxMemory
	for n := e.usage.root.newer; tooMuch > 0 && n != &e.usage.root; n = n.newer {
		if n == keep {
			continue
		}
		victims = append(victims, n)
		tooMuch -= cost(n.key, n.entry)
	}
	return victims
}

// put logs change and stores its result, ent, evicting other keys first if
// needed. It is part of a request.
func (e *Engine) put(change aof.Record, ent entry) error {
	key := change.Key
	extra := cost(key, ent)
	if e.maxMemory != 0 && extra > e.maxMemory {
		return ErrTooLarge
	}
	old := e.data[key] // nil if missing
	if old != nil {
		extra -= cost(key, old.entry)
	}
	victims := e.victims(extra, old)
	for _, r := range evictions(victims) {
		e.logChange(r)
	}
	e.evict(victims)
	e.logChange(change)
	e.store(key, ent)
	return nil
}

func (e *Engine) evict(victims []*node) {
	for _, n := range victims {
		if n.expired() {
			e.expired++
		} else {
			e.evicted++
		}
		e.remove(n.key)
	}
}

// evictions returns the log records for removing victims. Expired keys need
// none, since they are expired after a restart too.
func evictions(victims []*node) []aof.Record {
	var records []aof.Record
	for _, n := range victims {
		if !n.expired() {
			records = append(records, aof.Record{Op: aof.OpDel, Key: n.key})
		}
	}
	return records
}

// LimitMemory keeps the estimated memory for data at or below limit bytes from
// now on, by evicting the least recently used keys. 0 means no limit. Call it
// after LogTo: it returns how many keys it evicted at once, and logs them so
// they don't return after the next restart.
func (e *Engine) LimitMemory(limit int64) (evicted int, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.maxMemory = limit
	victims := e.victims(0, nil)
	const batch = 1000 // keeps each log write small
	for len(victims) > 0 {
		now := victims[:min(batch, len(victims))]
		if records := evictions(now); len(records) > 0 {
			if err := e.log.Append(records...); err != nil {
				return evicted, err
			}
		}
		e.evict(now)
		evicted += len(now)
		victims = victims[len(now):]
	}
	return evicted, nil
}

// MemoryUsed returns the estimated memory for data in bytes.
func (e *Engine) MemoryUsed() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.used
}
