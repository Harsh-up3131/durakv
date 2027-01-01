package aof

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// state is the data that records give when replayed: what matters after a
// restart, whatever the log looks like.
type state map[string]Record

func (s state) apply(records ...Record) {
	for _, r := range records {
		switch r.Op {
		case OpSet:
			s[r.Key] = r
		case OpDel:
			delete(s, r.Key)
		case OpExpire:
			if old, ok := s[r.Key]; ok {
				old.ExpireAt = r.ExpireAt
				s[r.Key] = old
			}
		}
	}
}

// snapshot returns a function for Compact.
func (s state) snapshot(begin func()) []Record {
	begin()
	var records []Record
	for _, r := range s {
		records = append(records, r)
	}
	return records
}

// mustOpen opens the log in dir and returns the data in it.
func mustOpen(t *testing.T, dir string) (*Log, state) {
	t.Helper()
	l, records, err := open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := state{}
	s.apply(records...)
	return l, s
}

func set(key, value string) Record { return Record{Op: OpSet, Key: key, Value: value} }

// fill makes a log that is much longer than its data.
func fill(t *testing.T, l *Log, s state) {
	t.Helper()
	for i := range 2000 {
		r := set(strconv.Itoa(i%20), fmt.Sprintf("%d %s", i, strings.Repeat("v", 100)))
		if i%20 == 19 {
			r = Record{Op: OpDel, Key: "3"}
		}
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
		s.apply(r)
	}
}

func expectNoTemporaryFile(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, compactName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the temporary file is still there: %v", err)
	}
}

func TestCompact(t *testing.T) {
	dir := t.TempDir()
	l, s := mustOpen(t, dir)
	fill(t, l, s)
	before := l.Size()
	for range 2 { // also from a log that was compacted
		if err := l.Compact(s.snapshot); err != nil {
			t.Fatal(err)
		}
		r := Record{Op: OpExpire, Key: "5", ExpireAt: 99}
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
		s.apply(r)
	}
	if info, err := os.Stat(filepath.Join(dir, logName)); err != nil || info.Size() != l.Size() || info.Size() > before/50 {
		t.Errorf("file has %d bytes, Size is %d, was %d; %v", info.Size(), l.Size(), before, err)
	}
	if got := l.Stats(); got.Compactions != 2 || got.Size != l.Size() {
		t.Errorf("Stats = %+v", got)
	}
	expectNoTemporaryFile(t, dir)
	l.Close()
	l, got := mustOpen(t, dir)
	l.Close()
	if !maps.Equal(got, s) {
		t.Errorf("after reopening: %v\nwant %v", got, s)
	}
}

// hookFile calls before for each write and sync, which may return an error.
type hookFile struct {
	file
	before func(op string) error
}

func (f hookFile) Write(p []byte) (int, error) {
	if err := f.before("write"); err != nil {
		return 0, err
	}
	return f.file.Write(p)
}

func (f hookFile) Sync() error {
	if err := f.before("sync"); err != nil {
		return err
	}
	return f.file.Sync()
}

// hookFiles calls before for each operation that replaces the log.
func hookFiles(before func(op string) error) fileSystem {
	return fileSystem{
		create: func(path string) (file, error) {
			if err := before("create"); err != nil {
				return nil, err
			}
			f, err := realFiles.create(path)
			return hookFile{f, before}, err
		},
		rename: func(from, to string) error {
			if err := before("rename"); err != nil {
				return err
			}
			return realFiles.rename(from, to)
		},
		syncDir: func(dir string) error {
			if err := before("sync folder"); err != nil {
				return err
			}
			return realFiles.syncDir(dir)
		},
	}
}

// Before every file operation of a compaction, this copies the folder, which is
// what a crash at that moment would leave. Each copy must give all data that had
// been confirmed by then, including changes made during the compaction.
func TestCrashAtEveryStepOfCompaction(t *testing.T) {
	type crash struct {
		step string
		dir  string
		want state
	}
	var crashes []crash
	dir := t.TempDir()
	l, s := mustOpen(t, dir)
	fill(t, l, s)

	// Clients keep changing data until the first sync. Later changes would have
	// to wait for the pause to end, and this hook runs inside it.
	n, clients := 0, true
	before := func(op string) error {
		for range 3 {
			if !clients {
				break
			}
			r := set("during"+strconv.Itoa(n%7), strconv.Itoa(n))
			if n%5 == 4 {
				r = Record{Op: OpDel, Key: strconv.Itoa(n % 20)}
			}
			if err := l.Append(r); err != nil {
				t.Error(err)
			}
			s.apply(r)
			n++
		}
		if op == "sync" {
			clients = false
		}
		to := t.TempDir()
		if err := os.CopyFS(to, os.DirFS(dir)); err != nil {
			t.Error(err)
		}
		crashes = append(crashes, crash{fmt.Sprintf("%d, before %s", len(crashes)+1, op), to, maps.Clone(s)})
		return nil
	}
	l.files = hookFiles(before)
	if err := l.Compact(s.snapshot); err != nil {
		t.Fatal(err)
	}
	before("the end")
	l.Close()

	if len(crashes) < 8 {
		t.Errorf("only %d steps", len(crashes))
	}
	for _, c := range crashes {
		l, got := mustOpen(t, c.dir)
		if !maps.Equal(got, c.want) {
			t.Errorf("crash at step %s: wrong data: %d keys, want %d", c.step, len(got), len(c.want))
		}
		expectNoTemporaryFile(t, c.dir)
		if err := l.Append(set("after", "1")); err != nil {
			t.Errorf("crash at step %s: %v", c.step, err)
		}
		l.Close()
	}
}

// If any step fails, no data may be lost, and the log must still work unless it
// is unclear which file would be there after a loss of power.
func TestCompactionFailure(t *testing.T) {
	broken := errors.New("broken")
	for step := 1; ; step++ {
		dir := t.TempDir()
		l, s := mustOpen(t, dir)
		fill(t, l, s)
		n, failed := 0, ""
		l.files = hookFiles(func(op string) error {
			if n++; n == step {
				failed = op
				return broken
			}
			return nil
		})
		err := l.Compact(s.snapshot)
		if failed == "" {
			if err != nil {
				t.Fatal(err)
			}
			l.Close()
			if step < 6 {
				t.Errorf("only %d steps", step-1)
			}
			return
		}

		r := set("after", "1")
		appendErr := l.Append(r)
		if failed == "sync folder" {
			if err != ErrFailed || appendErr != ErrFailed {
				t.Errorf("%s: Compact = %v, Append = %v, want ErrFailed", failed, err, appendErr)
			}
		} else {
			if !errors.Is(err, broken) || appendErr != nil {
				t.Errorf("%s: Compact = %v, Append = %v, want broken, nil", failed, err, appendErr)
			}
			s.apply(r)
			l.files = realFiles
			if err := l.Compact(s.snapshot); err != nil {
				t.Errorf("%s: next Compact = %v", failed, err)
			}
		}
		expectNoTemporaryFile(t, dir)
		l.Close()
		l, got := mustOpen(t, dir)
		l.Close()
		if !maps.Equal(got, s) {
			t.Errorf("%s: wrong data after the failure", failed)
		}
	}
}

// A background sync can be working on the old file when Compact closes it. That
// must not count as a disk failure, which would refuse all writes.
func TestBackgroundSyncOfReplacedFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, err := Open(t.TempDir(), Options{Fsync: EverySec, Logger: quiet}, func(Record) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		s := state{}
		compacted := false
		l.mu.Lock()
		l.file = hookFile{l.file, func(op string) error {
			if op == "sync" && !compacted {
				compacted = true
				if err := l.Compact(s.snapshot); err != nil {
					t.Error(err)
				}
				return os.ErrClosed
			}
			return nil
		}}
		l.mu.Unlock()
		s.apply(set("k", "v"))
		l.Append(set("k", "v"))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if !compacted {
			t.Fatal("no background sync")
		}
		if err := l.Append(set("k", "v")); err != nil {
			t.Errorf("Append = %v", err)
		}
	})
}

func TestCloseDuringCompaction(t *testing.T) {
	dir := t.TempDir()
	l, s := mustOpen(t, dir)
	fill(t, l, s)
	closed := make(chan error, 1)
	err := l.Compact(func(begin func()) []Record {
		records := s.snapshot(begin)
		go func() { closed <- l.Close() }()
		for l.checkStopped() == nil {
			time.Sleep(time.Millisecond)
		}
		// Close must wait for us: it also releases the folder to other processes.
		time.Sleep(50 * time.Millisecond)
		if len(closed) != 0 {
			t.Error("Close returned during a compaction")
		}
		return records
	})
	if err != errClosed {
		t.Errorf("Compact = %v, want errClosed", err)
	}
	if err := <-closed; err != nil {
		t.Errorf("Close = %v", err)
	}
	if err := l.Compact(s.snapshot); err != errClosed {
		t.Errorf("Compact after Close = %v", err)
	}
	expectNoTemporaryFile(t, dir)
	l, got := mustOpen(t, dir)
	l.Close()
	if !maps.Equal(got, s) {
		t.Error("wrong data after Close")
	}
}

func TestCompactWhileManyAppend(t *testing.T) {
	dir := t.TempDir()
	l, s := mustOpen(t, dir)
	var mu sync.Mutex // as in the engine: held for a change and its log record
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 8 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				r := set(fmt.Sprintf("%d:%d", w, i%50), strconv.Itoa(i))
				mu.Lock()
				if err := l.Append(r); err != nil {
					t.Error(err)
				}
				s.apply(r)
				mu.Unlock()
			}
		})
	}
	for range 20 {
		if err := l.Compact(func(begin func()) []Record {
			mu.Lock()
			defer mu.Unlock()
			return s.snapshot(begin)
		}); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	wg.Wait()
	l.Close()
	l, got := mustOpen(t, dir)
	l.Close()
	if !maps.Equal(got, s) {
		t.Error("wrong data")
	}
}

// A client can make a change right after the data was copied, before Compact
// does anything else. It is not in the snapshot, so it must come from the log.
func TestChangeRightAfterSnapshot(t *testing.T) {
	dir := t.TempDir()
	l, s := mustOpen(t, dir)
	fill(t, l, s)
	if err := l.Compact(func(begin func()) []Record {
		records := s.snapshot(begin)
		s.apply(set("late", "1"))
		if err := l.Append(set("late", "1")); err != nil {
			t.Error(err)
		}
		return records
	}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	l, got := mustOpen(t, dir)
	l.Close()
	if !maps.Equal(got, s) {
		t.Errorf("wrong data: late = %+v", got["late"])
	}
}
