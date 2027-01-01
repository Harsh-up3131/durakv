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

// ErrFailed is returned by Append once the log can no longer be trusted. The
// cause is written to the program's own log when it happens.
var ErrFailed = errors.New("cannot save to disk, writes are refused until restart")

var errClosed = errors.New("log is closed")

// file is the part of *os.File that Log uses, so tests can make it fail.
type file interface {
	io.Writer
	Sync() error
	Close() error
}

// Log is an open append-only file. It is safe for concurrent use.
type Log struct {
	fsync  Fsync
	logger *slog.Logger
	file   file
	lock   io.Closer // keeps other processes out of the folder

	mu      sync.Mutex // guards the fields below; not held during background syncs
	buf     []byte
	dirty   bool  // written since the last background sync started
	stopped error // if set, Append returns it: ErrFailed or errClosed

	stop chan struct{}  // closed to end the background sync
	done sync.WaitGroup // the background sync
}

// Open opens the log in dir, creating the folder and the log if needed, and
// calls replay with every record in order. It fails if the log is damaged, if
// replay returns an error, or if another process is using the folder.
func Open(dir string, fsync Fsync, logger *slog.Logger, replay func(Record) error) (_ *Log, err error) {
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
	err = replayFile(f, replay)
	if errors.Is(err, errNoHeader) {
		err = writeHeader(f)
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
	return newLog(f, lock, fsync, logger), nil
}

func newLog(f file, lock io.Closer, fsync Fsync, logger *slog.Logger) *Log {
	l := &Log{fsync: fsync, logger: logger, file: f, lock: lock, stop: make(chan struct{})}
	if fsync == EverySec {
		l.done.Go(l.syncEverySecond)
	}
	return l
}

// Append writes records in order, in one write. When it returns nil they
// survive a crash of this process, and with Always also a loss of power.
//
// After an error they may or may not be in the log. If writing or syncing
// failed, every later Append fails as well: the file may end in half a record,
// and a failed sync may have lost earlier data.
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
		return l.fail("write", err)
	}
	if l.fsync == Always {
		if err := l.file.Sync(); err != nil {
			return l.fail("fsync", err)
		}
	}
	l.dirty = true
	return nil
}

// fail refuses all further writes. The caller holds mu.
func (l *Log) fail(action string, err error) error {
	l.stopped = ErrFailed
	l.logger.Error("cannot save to disk, refusing writes until restart", "action", action, "err", err)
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
		l.mu.Unlock()
		if !needed {
			continue
		}
		if err := l.file.Sync(); err != nil {
			l.mu.Lock()
			l.fail("fsync", err)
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

func replayFile(f io.Reader, replay func(Record) error) error {
	r, err := newReader(f)
	if err != nil {
		return err
	}
	for {
		start := r.offset
		rec, err := r.next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := replay(rec); err != nil {
			return fmt.Errorf("record at byte %d: %w", start, err)
		}
	}
}

// writeHeader starts a log that is empty or ends inside its header.
func writeHeader(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteString(header)
	return err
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
