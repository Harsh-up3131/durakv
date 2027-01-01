package engine

import (
	"context"
	"errors"
	"time"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// ErrCompacting means a compaction is already running.
var ErrCompacting = errors.New("log compaction is already in progress")

// Compact replaces the log with one that has only the current data. Commands
// keep working meanwhile.
func (e *Engine) Compact() error {
	if !e.compacting.CompareAndSwap(false, true) {
		return ErrCompacting
	}
	defer e.compacting.Store(false)
	return e.currentLog().Compact(e.snapshot)
}

// StartCompaction is Compact in the background. The result is only logged.
func (e *Engine) StartCompaction() error {
	if !e.compacting.CompareAndSwap(false, true) {
		return ErrCompacting
	}
	go func() {
		defer e.compacting.Store(false)
		e.currentLog().Compact(e.snapshot)
	}()
	return nil
}

func (e *Engine) currentLog() Log {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.log
}

// snapshot returns a record for every key, least recently used first, so that
// the order of use also survives a restart. It copies the entries but not their
// values, which never change in place.
func (e *Engine) snapshot(begin func()) []aof.Record {
	e.mu.Lock()
	defer e.mu.Unlock()

	begin() // no command can change the data or the log while we hold mu
	records := make([]aof.Record, 0, len(e.data))
	for n := e.usage.root.newer; n != &e.usage.root; n = n.newer {
		records = append(records, setRecord(n.key, n.entry))
	}
	return records
}

const (
	compactCheck = time.Second
	compactRetry = time.Minute // after a failure, such as a full disk
)

// CompactAutomatically compacts the log whenever it is larger than minSize and
// more than twice as large as it needs to be, until ctx ends.
func (e *Engine) CompactAutomatically(ctx context.Context, minSize int64) {
	wait := compactCheck
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = compactCheck
		if !e.shouldCompact(minSize) {
			continue
		}
		if err := e.Compact(); err != nil && !errors.Is(err, ErrCompacting) {
			wait = compactRetry
		}
	}
}

func (e *Engine) shouldCompact(minSize int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	// What the current data would take in the log: as used, but with the
	// overhead of a record instead of the overhead in memory.
	needed := e.used - int64(len(e.data))*(overhead-aof.RecordSize) - int64(len(e.expiring))*expiryOverhead
	size := e.log.Stats().Size
	return size > minSize && size > 2*needed
}
