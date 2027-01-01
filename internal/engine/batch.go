package engine

import (
	"sync"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// Writing to the log is slow, above all when every write waits for the disk. So
// commands that arrive while the log is busy wait in a queue, and one of them
// then runs all of them and logs their changes in a single write.
//
// A batch changes memory before its changes are in the log, but holds Engine.mu
// until they are. Nobody can therefore see a change that is not saved, and if
// saving fails, all changes of the batch are undone.

// Limits for one batch, so that the first client in it doesn't wait too long.
const (
	maxBatch      = 1000
	maxBatchBytes = 1 << 20 // checked after each request, so one may go over
)

// request is one command that may change data.
type request struct {
	// run does the work while mu is held, using store, remove and logChange. It
	// may be called again after its changes were undone.
	run func() error
	err error

	// turn gets true if this request must lead the next batch, or false when it
	// is done.
	turn chan bool
}

type queue struct {
	mu      sync.Mutex
	waiting []*request
	led     bool // a request is leading a batch, or has been told to
}

// write runs a command that may change data, and returns when its changes are
// saved or it has failed. In both cases, nothing is half done.
func (e *Engine) write(run func() error) error {
	r := &request{run: run, turn: make(chan bool, 1)}
	q := &e.queue
	q.mu.Lock()
	q.waiting = append(q.waiting, r)
	lead := !q.led
	q.led = true
	q.mu.Unlock()
	if !lead && !<-r.turn {
		return r.err
	}

	e.mu.Lock()
	// Taken only now: more requests may have come while we waited for mu. Ours
	// is the first of them.
	batch := q.take()
	done := e.runBatch(batch)
	e.mu.Unlock()
	q.finish(batch[done:])
	for _, other := range batch[1:done] {
		other.turn <- false
	}
	return r.err
}

func (q *queue) take() []*request {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := min(len(q.waiting), maxBatch)
	batch := q.waiting[:n:n]
	q.waiting = q.waiting[n:]
	return batch
}

// finish puts requests that were not run back in front, and lets the first
// waiting request lead the next batch.
func (q *queue) finish(notRun []*request) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(notRun) > 0 {
		q.waiting = append(notRun[:len(notRun):len(notRun)], q.waiting...)
	}
	if len(q.waiting) == 0 {
		q.waiting = nil // free the array
		q.led = false
		return
	}
	q.waiting[0].turn <- true
}

// runBatch runs requests, logs their changes together, and returns how many it
// ran: at least one. The caller holds mu.
func (e *Engine) runBatch(batch []*request) (done int) {
	done, err := e.try(batch)
	if err == nil {
		return done
	}
	if done == 1 {
		batch[0].err = err
		return done
	}
	// Some requests may not need the log at all, and with a full disk a small
	// change may still fit. So give each its own result.
	for _, r := range batch[:done] {
		if _, err := e.try([]*request{r}); err != nil {
			r.err = err
		}
	}
	return done
}

// try runs requests until the batch is full, then logs their changes. If that
// fails, it undoes them and returns the error.
func (e *Engine) try(batch []*request) (done int, err error) {
	e.changes, e.changeBytes = e.changes[:0], 0
	e.undo, e.recording = e.undo[:0], true
	expired, evicted := e.expired, e.evicted
	for done < len(batch) && e.changeBytes < maxBatchBytes {
		batch[done].err = batch[done].run()
		done++
	}
	e.recording = false
	if len(e.changes) > 0 {
		err = e.log.Append(e.changes...)
	}
	if err != nil {
		e.undoAll()
		e.expired, e.evicted = expired, evicted
	}
	clear(e.changes) // don't keep the values alive
	clear(e.undo)
	return done, err
}

// logChange adds a change to the current batch.
func (e *Engine) logChange(r aof.Record) {
	e.changes = append(e.changes, r)
	e.changeBytes += len(r.Key) + len(r.Value) + aof.RecordSize
}

// step is what is needed to undo one store or remove.
type step struct {
	n      *node
	before entry
	newer  *node // its neighbour in the order of use; nil if n was added
}

func (e *Engine) undoAll() {
	// Backwards, so that each neighbour is in the list again when needed.
	for i := len(e.undo) - 1; i >= 0; i-- {
		s := e.undo[i]
		if e.data[s.n.key] == s.n {
			e.unlink(s.n)
		}
		if s.newer != nil {
			s.n.entry = s.before
			e.link(s.n, s.newer)
		}
	}
}
