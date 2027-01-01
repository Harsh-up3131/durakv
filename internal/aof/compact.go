package aof

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

// compactName is the new log while it is being written. If a crash leaves it
// behind, the old log is still complete, so Open deletes it.
const compactName = logName + ".compact"

// RecordSize is the size of a record in the log besides its key and value.
const RecordSize = prefixSize + fixedSize

// fileSystem has the operations that replace the log, so tests can make them
// fail or look at the folder between them.
type fileSystem struct {
	create  func(path string) (file, error)
	rename  func(from, to string) error
	syncDir func(dir string) error
}

var realFiles = fileSystem{
	create: func(path string) (file, error) {
		return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND, 0o600)
	},
	rename:  os.Rename,
	syncDir: syncDir,
}

// Stats describes the log at one moment.
type Stats struct {
	Size        int64 // in bytes
	Compactions int64 // finished since Open
	Failing     bool  // the last change could not be saved
}

// Stats returns the current statistics.
func (l *Log) Stats() Stats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return Stats{Size: l.size, Compactions: l.compactions, Failing: l.failing || l.stopped == ErrFailed}
}

// Size returns the size of the log in bytes.
func (l *Log) Size() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.size
}

// Compact replaces the log with a shorter one that gives the same data. Append
// keeps working meanwhile, except for a short pause at the end. Only one call
// may run at a time. On error the old log stays in use.
//
// snapshot must return records for all current data. It must call begin at a
// moment when the data matches the log exactly, and take the data as it is then.
func (l *Log) Compact(snapshot func(begin func()) []Record) (err error) {
	l.mu.Lock()
	if l.stopped != nil {
		defer l.mu.Unlock()
		return l.stopped
	}
	l.done.Add(1) // makes Close wait for us
	l.mu.Unlock()
	defer l.done.Done()

	started := time.Now()
	defer func() {
		if err != nil && !errors.Is(err, errClosed) {
			l.opts.Logger.Error("compaction failed, the old log stays in use", "err", err)
		}
	}()

	// Everything after this position in the old log is newer than the snapshot.
	var copied int64
	records := snapshot(func() { copied = l.Size() })

	path := filepath.Join(l.dir, compactName)
	f, err := l.files.create(path)
	if err != nil {
		return err
	}
	replaced := false
	defer func() {
		if !replaced {
			f.Close()
			os.Remove(path)
		}
	}()
	size, err := l.writeSnapshot(f, records)
	if err != nil {
		return err
	}
	records = nil // can be a lot of memory

	// Copy the changes made meanwhile. Each round takes less time than the one
	// before, so fewer changes are left for the next. The last ones are copied
	// while Append has to wait.
	const (
		maxRounds = 10
		smallRest = 64 << 10
	)
	for range maxRounds {
		end := l.Size()
		if err := copyRange(f, l.file, copied, end); err != nil {
			return err
		}
		size += end - copied
		copied = end
		// Sync now, so there is little left to sync during the pause.
		if err := f.Sync(); err != nil {
			return err
		}
		if l.Size()-copied <= smallRest {
			break
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	paused := time.Now()
	if l.stopped != nil {
		return l.stopped
	}
	if err := copyRange(f, l.file, copied, l.size); err != nil {
		return err
	}
	size += l.size - copied
	if err := f.Sync(); err != nil {
		return err
	}
	if err := l.files.rename(path, filepath.Join(l.dir, logName)); err != nil {
		return err
	}
	// The name now belongs to the new file, so there is no way back.
	replaced = true
	before, old := l.size, l.file
	l.file, l.size, l.dirty = f, size, false
	old.Close()
	if err := l.files.syncDir(l.dir); err != nil {
		// A loss of power could bring back the old log, without any changes
		// made from now on. So there must not be any.
		return l.fail("fsync the folder after compaction", err)
	}
	l.compactions++
	l.opts.Logger.Info("log compacted", "before", before, "after", size,
		"took", time.Since(started), "paused", time.Since(paused))
	return nil
}

// writeSnapshot writes a header and records to f, and returns their size.
func (l *Log) writeSnapshot(f file, records []Record) (size int64, err error) {
	w := bufio.NewWriterSize(f, 256<<10)
	w.WriteString(header) // an error here is returned by Flush as well
	size = int64(len(header))
	var buf []byte
	for i, r := range records {
		if i%1000 == 0 {
			if err := l.checkStopped(); err != nil {
				return 0, err
			}
		}
		if buf, err = appendRecord(buf[:0], r); err != nil {
			return 0, err
		}
		if _, err := w.Write(buf); err != nil {
			return 0, err
		}
		size += int64(len(buf))
	}
	return size, w.Flush()
}

func (l *Log) checkStopped() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stopped
}

func copyRange(to io.Writer, from io.ReaderAt, start, end int64) error {
	n, err := io.Copy(to, io.NewSectionReader(from, start, end-start))
	if err == nil && n != end-start {
		err = io.ErrUnexpectedEOF
	}
	return err
}
