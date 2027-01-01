package aof

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

// open opens the log in dir and returns the records it replayed.
func open(dir string) (*Log, []Record, error) {
	var got []Record
	l, err := Open(dir, Never, quiet, func(r Record) error {
		got = append(got, r)
		return nil
	})
	return l, got, err
}

func TestReopenReplaysEverything(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data") // Open must create it
	var want []Record
	for round := range 3 {
		l, got, err := open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("round %d: replayed %+v, want %+v", round, got, want)
		}
		if err := l.Append(sample[0]); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(sample[1:]...); err != nil {
			t.Fatal(err)
		}
		want = append(want, sample...)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenAfterCrash(t *testing.T) {
	log, _ := encode(t, sample[0])
	for cut := range len(log) {
		dir := t.TempDir()
		path := filepath.Join(dir, logName)
		if err := os.WriteFile(path, log[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		l, got, err := open(dir)
		if cut <= len(header) { // no data yet, so start an empty log
			if err != nil || len(got) != 0 {
				t.Fatalf("cut at %d: replayed %d records, %v", cut, len(got), err)
			}
			l.Append(sample[0])
			l.Close()
			if now, _ := os.ReadFile(path); !bytes.Equal(now, log) {
				t.Errorf("cut at %d: log is %x, want %x", cut, now, log)
			}
			continue
		}
		// Half a record: refuse, without touching the file.
		if err == nil {
			t.Fatalf("cut at %d: opened a damaged log", cut)
		}
		if now, _ := os.ReadFile(path); !bytes.Equal(now, log[:cut]) {
			t.Errorf("cut at %d: the damaged log was changed", cut)
		}
	}
}

func TestOpenFails(t *testing.T) {
	t.Run("another process uses the folder", func(t *testing.T) {
		dir := t.TempDir()
		first, _, err := open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := open(dir); err == nil || !strings.Contains(err.Error(), "in use") {
			t.Errorf("second open: %v, want in use", err)
		}
		first.Close()
		again, _, err := open(dir)
		if err != nil {
			t.Fatalf("after Close: %v", err)
		}
		again.Close()
	})
	t.Run("replay returns an error", func(t *testing.T) {
		dir := t.TempDir()
		l, _, _ := open(dir)
		l.Append(sample[0])
		l.Close()
		refused := errors.New("refused")
		if _, err := Open(dir, Never, quiet, func(Record) error { return refused }); !errors.Is(err, refused) {
			t.Errorf("err = %v, want %v", err, refused)
		}
		l, _, err := open(dir)
		if err != nil {
			t.Fatalf("the failed Open kept the lock: %v", err)
		}
		l.Close()
	})
	t.Run("parent folder is missing", func(t *testing.T) {
		if _, _, err := open(filepath.Join(t.TempDir(), "a", "b")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("err = %v, want ErrNotExist", err)
		}
	})
}

// fakeFile records what is done to it, and fails when told to.
type fakeFile struct {
	mu                sync.Mutex
	calls             []string
	writeErr, syncErr error
}

func (f *fakeFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "write")
	if f.writeErr != nil {
		return len(p) / 2, f.writeErr // as when the disk fills up
	}
	return len(p), nil
}

func (f *fakeFile) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "sync")
	return f.syncErr
}

func (f *fakeFile) Close() error { return nil }

func (f *fakeFile) expect(t *testing.T, when string, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.calls, want) {
		t.Errorf("%s: calls = %q, want %q", when, f.calls, want)
	}
	f.calls = nil
}

func (f *fakeFile) fail(write, sync error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeErr, f.syncErr = write, sync
}

func fakeLog(f file, fsync Fsync) *Log { return newLog(f, io.NopCloser(nil), fsync, quiet) }

func TestFsyncSettings(t *testing.T) {
	t.Run("always", func(t *testing.T) {
		f := &fakeFile{}
		l := fakeLog(f, Always)
		l.Append(sample...)
		f.expect(t, "one append", "write", "sync")
		l.Close()
		f.expect(t, "close", "sync")
	})
	t.Run("no", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeFile{}
			l := fakeLog(f, Never)
			l.Append(sample...)
			time.Sleep(time.Hour)
			f.expect(t, "an hour later", "write")
			l.Close()
			f.expect(t, "close", "sync")
		})
	})
	t.Run("everysec", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeFile{}
			l := fakeLog(f, EverySec)
			time.Sleep(500 * time.Millisecond)
			l.Append(sample[0])
			l.Append(sample[1])
			f.expect(t, "after two appends", "write", "write")
			time.Sleep(time.Second)
			f.expect(t, "a second later", "sync")
			time.Sleep(time.Minute)
			f.expect(t, "with nothing new")
			l.Append(sample[0])
			time.Sleep(time.Second)
			f.expect(t, "after another append", "write", "sync")
			l.Close()
			f.expect(t, "close", "sync")
		})
	})
}

func TestFailureStopsAllWrites(t *testing.T) {
	broken := errors.New("broken")
	check := func(t *testing.T, l *Log, f *fakeFile) {
		t.Helper()
		f.fail(nil, nil) // even if the disk recovers
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		if err := l.Append(sample[0]); err != ErrFailed {
			t.Errorf("next Append = %v, want ErrFailed", err)
		}
		f.expect(t, "after the failure")
		if err := l.Close(); !errors.Is(err, ErrFailed) {
			t.Errorf("Close = %v, want ErrFailed", err)
		}
	}
	t.Run("write", func(t *testing.T) {
		f := &fakeFile{writeErr: broken}
		l := fakeLog(f, Never)
		if err := l.Append(sample[0]); err != ErrFailed {
			t.Errorf("Append = %v, want ErrFailed", err)
		}
		check(t, l, f)
	})
	t.Run("sync with always", func(t *testing.T) {
		f := &fakeFile{syncErr: broken}
		l := fakeLog(f, Always)
		if err := l.Append(sample[0]); err != ErrFailed {
			t.Errorf("Append = %v, want ErrFailed", err)
		}
		check(t, l, f)
	})
	t.Run("sync in the background", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeFile{syncErr: broken}
			l := fakeLog(f, EverySec)
			if err := l.Append(sample[0]); err != nil {
				t.Errorf("Append = %v, want nil", err)
			}
			time.Sleep(2 * time.Second)
			check(t, l, f)
		})
	})
}

func TestInvalidRecordDoesNotStopTheLog(t *testing.T) {
	f := &fakeFile{}
	l := fakeLog(f, Never)
	defer l.Close()
	if err := l.Append(sample[0], Record{Op: 99}); err == nil {
		t.Error("an invalid record was accepted")
	}
	f.expect(t, "after an invalid record") // not even the valid one before it
	if err := l.Append(sample[0]); err != nil {
		t.Errorf("next Append = %v", err)
	}
}

func TestClose(t *testing.T) {
	broken := errors.New("broken")
	f := &fakeFile{syncErr: broken}
	l := fakeLog(f, EverySec)
	if err := l.Close(); !errors.Is(err, broken) {
		t.Errorf("Close = %v, want the sync error", err)
	}
	if err := l.Close(); err != errClosed {
		t.Errorf("second Close = %v", err)
	}
	if err := l.Append(sample[0]); err != errClosed {
		t.Errorf("Append after Close = %v", err)
	}
}

func TestConcurrentAppends(t *testing.T) {
	const workers, each = 20, 50
	dir := t.TempDir()
	l, _, err := open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range each {
				if err := l.Append(Record{Op: OpSet, Key: strconv.Itoa(w), Value: strconv.Itoa(i)}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	l.Close()
	l, got, err := open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	next := map[string]int{}
	for _, r := range got {
		if r.Value != strconv.Itoa(next[r.Key]) {
			t.Fatalf("worker %s: got %s, want %d", r.Key, r.Value, next[r.Key])
		}
		next[r.Key]++
	}
	if len(got) != workers*each {
		t.Errorf("got %d records, want %d", len(got), workers*each)
	}
}
