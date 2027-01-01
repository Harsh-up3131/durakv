package aof

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	logName  = "durakv.aof"
	lockName = "durakv.lock"

	syncInterval = time.Second // for EverySec
)

// Fsync says when written data is forced from the operating system to the disk.
type Fsync string

const (
	Always   Fsync = "always"   // before every Append returns
	EverySec Fsync = "everysec" // once a second, in the background
	Never    Fsync = "no"       // when the operating system decides
)

// ParseFsync checks a setting given by the user.
func ParseFsync(s string) (Fsync, error) {
	switch f := Fsync(s); f {
	case Always, EverySec, Never:
		return f, nil
	}
	return "", fmt.Errorf("unknown fsync setting %q (use always, everysec or no)", s)
}

// Errors from Append. Their cause is written to the program's own log.
var (
	// ErrNotSaved means the records are not in the log. Later calls may work,
	// for example once the disk has free space again.
	ErrNotSaved = errors.New("cannot save to disk, nothing was changed")

	// ErrFailed means the log can no longer be trusted. All later calls fail.
	ErrFailed = errors.New("cannot save to disk, writes are refused until restart")
)

var errClosed = errors.New("log is closed")

// file is the part of *os.File that Log uses, so tests can make it fail.
type file interface {
	io.Writer
	io.ReaderAt
	Truncate(size int64) error
	Sync() error
	Close() error
}

// Options control how a log is opened and written.
type Options struct {
	Fsync  Fsync
	Repair bool // also remove damage that a crash can't explain, and all after it
	Logger *slog.Logger
}

// Log is an open append-only file. It is safe for concurrent use.
type Log struct {
	opts  Options
	dir   string
	files fileSystem
	lock  io.Closer // keeps other processes out of the folder

	mu          sync.Mutex // guards the fields below; not held during background syncs
	file        file       // only Compact replaces it, so Compact may read it without mu
	buf         []byte
	size        int64 // end of the last complete record
	failing     bool  // the last write failed but was undone
	dirty       bool  // written since the last background sync started
	compactions int64
	stopped     error // if set, Append returns it: ErrFailed or errClosed

	stop chan struct{}  // closed to end the background sync
	done sync.WaitGroup // the background sync and a running Compact
}

// Open opens the log in dir, creating the folder and the log if needed, and
// calls replay with every record in order. It fails if replay returns an error
// or if another process is using the folder.
//
// If a crash cut off the last record, Open moves the remains to a separate file
// and continues. It fails on any other damage unless opts.Repair is set.
func Open(dir string, opts Options, replay func(Record) error) (_ *Log, err error) {
	// The parent must exist, because only the new folder's own entry is synced.
	if err := os.Mkdir(dir, 0o700); err == nil {
		if err := syncDir(filepath.Dir(filepath.Clean(dir))); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	lock, err := lockDir(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()

	if err := os.Remove(filepath.Join(dir, compactName)); err == nil {
		opts.Logger.Info("removed an unfinished compaction")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	path := filepath.Join(dir, logName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	size, err := replayFile(f, replay)
	var damage *damageError
	switch {
	case errors.Is(err, errNoHeader):
		size, err = writeHeader(f)
	case errors.As(err, &damage) && (damage.atEnd || opts.Repair):
		err = cutDamage(f, dir, damage, opts.Logger)
	case damage != nil:
		err = fmt.Errorf("%w; good data may follow, so nothing was changed (--repair removes everything from there on, after saving a copy)", err)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// After a crash the file may hold records that were never synced. Clients
	// are about to see them, so make them safe first. The folder is synced too,
	// since a crash may have come between creating the log and syncing it.
	if err := f.Sync(); err != nil {
		return nil, err
	}
	if err := syncDir(dir); err != nil {
		return nil, err
	}
	return newLog(f, size, dir, lock, opts), nil
}

func newLog(f file, size int64, dir string, lock io.Closer, opts Options) *Log {
	l := &Log{opts: opts, dir: dir, files: realFiles, file: f, size: size, lock: lock, stop: make(chan struct{})}
	if opts.Fsync == EverySec {
		l.done.Go(l.syncEverySecond)
	}
	return l
}

// Append writes records in order, in one write. When it returns nil they
// survive a crash of this process, and with Always also a loss of power.
//
// After ErrFailed they may or may not be in the log. After any other error they
// are not.
func (l *Log) Append(records ...Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped != nil {
		return l.stopped
	}
	buf := l.buf[:0]
	for _, r := range records {
		var err error
		if buf, err = appendRecord(buf, r); err != nil {
			return err // nothing was written, so the log is still good
		}
	}
	l.buf = buf
	if _, err := l.file.Write(buf); err != nil {
		return l.undoWrite(err)
	}
	l.size += int64(len(buf))
	if l.failing {
		l.failing = false
		l.opts.Logger.Info("saving to disk works again")
	}
	if l.opts.Fsync == Always {
		if err := l.file.Sync(); err != nil {
			return l.fail("fsync", err)
		}
	}
	l.dirty = true
	return nil
}

// undoWrite removes what a failed write left behind, so the next record does not
// follow half of this one. The caller holds mu.
func (l *Log) undoWrite(cause error) error {
	if err := l.file.Truncate(l.size); err != nil {
		return l.fail("undo a failed write", errors.Join(cause, err))
	}
	// Clients may retry thousands of times a second, so report only the first.
	if !l.failing {
		l.failing = true
		l.opts.Logger.Error("cannot save to disk, refusing changes until it works again", "err", cause)
	}
	return ErrNotSaved
}

// fail refuses all further writes. After a failed sync it is not safe to try
// again, because the system may already have dropped the data. The caller holds
// mu.
func (l *Log) fail(action string, err error) error {
	l.stopped = ErrFailed
	l.opts.Logger.Error("cannot save to disk, refusing writes until restart", "action", action, "err", err)
	return ErrFailed
}

// syncEverySecond runs until stop is closed. Syncing without mu lets clients
// keep writing meanwhile.
func (l *Log) syncEverySecond() {
	tick := time.NewTicker(syncInterval)
	defer tick.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-tick.C:
		}
		l.mu.Lock()
		needed := l.dirty && l.stopped == nil
		l.dirty = false // before syncing: later writes need another sync
		f := l.file
		l.mu.Unlock()
		if !needed {
			continue
		}
		if err := f.Sync(); err != nil {
			l.mu.Lock()
			// If Compact has replaced the file, the old one was perhaps closed
			// before we could sync it. That's fine: the new one has its data and
			// is synced.
			if l.file == f {
				l.fail("fsync", err)
			}
			l.mu.Unlock()
		}
	}
}

// Close syncs and closes the log, whatever the fsync setting. It returns an
// error if data may not have reached the disk.
func (l *Log) Close() error {
	l.mu.Lock()
	before := l.stopped
	l.stopped = errClosed
	l.mu.Unlock()
	if before == errClosed {
		return errClosed
	}
	close(l.stop)
	l.done.Wait()
	return errors.Join(before, l.file.Sync(), l.file.Close(), l.lock.Close())
}

// replayFile returns the end of the last good record.
func replayFile(f io.Reader, replay func(Record) error) (int64, error) {
	r, err := newReader(f)
	if err != nil {
		return 0, err
	}
	for {
		start := r.offset
		rec, err := r.next()
		if err == io.EOF {
			return r.offset, nil
		}
		if err != nil {
			return r.offset, err
		}
		if err := replay(rec); err != nil {
			return start, fmt.Errorf("record at byte %d: %w", start, err)
		}
	}
}

// writeHeader starts a log that is empty or ends inside its header.
func writeHeader(f *os.File) (size int64, err error) {
	if err := f.Truncate(0); err != nil {
		return 0, err
	}
	n, err := f.WriteString(header)
	return int64(n), err
}

// cutDamage removes everything from the damaged record on, after saving it to a
// new file in dir. If the copy can't be saved, the log is not changed.
func cutDamage(f *os.File, dir string, damage *damageError, logger *slog.Logger) (err error) {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size() - damage.offset
	saved, err := os.CreateTemp(dir, logName+".damaged-*")
	if err != nil {
		return fmt.Errorf("%w; cannot save a copy of the damaged part: %w", damage, err)
	}
	_, err = io.Copy(saved, io.NewSectionReader(f, damage.offset, size))
	// The copy must be safe on disk before the original is removed.
	if err = errors.Join(err, saved.Sync(), saved.Close(), syncDir(dir)); err != nil {
		os.Remove(saved.Name())
		return fmt.Errorf("%w; cannot save a copy of the damaged part: %w", damage, err)
	}
	if err := f.Truncate(damage.offset); err != nil {
		return err
	}
	logger.Warn("removed a damaged part of the log", "reason", damage.reason, "offset", damage.offset,
		"bytes", size, "looks_like_crash", damage.atEnd, "copy", saved.Name())
	return nil
}

// syncDir makes the creation of files in dir survive a loss of power.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// lockDir makes sure only one process uses dir. The system releases the lock
// when the process ends, even if it is killed.
func lockDir(dir string) (io.Closer, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("folder %s is in use by another DuraKV process", dir)
		}
		return nil, fmt.Errorf("lock %s: %w", dir, err)
	}
	return f, nil
}
