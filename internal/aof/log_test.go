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
	l, err := Open(dir, Options{Fsync: Never, Logger: quiet}, func(r Record) error {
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

// writeLog puts a log file in a new folder.
func writeLog(t *testing.T, log []byte) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, logName)
	if err := os.WriteFile(path, log, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func expectFile(t *testing.T, path string, want []byte) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Errorf("%s holds %x, %v; want %x", filepath.Base(path), got, err, want)
	}
}

// expectCopy checks the saved copies of damaged parts; want is nil for none.
func expectCopy(t *testing.T, dir string, want []byte) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, logName+".damaged-*"))
	switch {
	case want == nil && len(files) != 0:
		t.Errorf("unexpected copies %q", files)
	case want != nil && len(files) != 1:
		t.Errorf("copies = %q, want one", files)
	case want != nil:
		expectFile(t, files[0], want)
	}
}

// A crash can cut the log anywhere. It must open with every complete record,
// keep a copy of the rest, and work normally from then on.
func TestOpenAfterCutAtEveryByte(t *testing.T) {
	log, ends := encode(t, sample...)
	for cut := range len(log) + 1 {
		dir, path := writeLog(t, log[:cut])
		complete := 0
		for complete+1 < len(ends) && ends[complete+1] <= cut {
			complete++
		}
		good := log[:ends[complete]]
		var rest []byte
		if cut > len(good) {
			rest = log[len(good):cut]
		}

		l, got, err := open(dir)
		if err != nil || !slices.Equal(got, sample[:complete]) {
			t.Fatalf("cut at %d: replayed %d records, %v; want %d", cut, len(got), err, complete)
		}
		expectFile(t, path, good)
		expectCopy(t, dir, rest)

		if err := l.Append(sample[complete:]...); err != nil {
			t.Fatal(err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		expectFile(t, path, log)
	}
}

func TestDamageInTheMiddle(t *testing.T) {
	log, ends := encode(t, sample...)
	log[ends[2]-1] ^= 1 // the second record
	dir, path := writeLog(t, log)

	if _, _, err := open(dir); err == nil || !strings.Contains(err.Error(), "--repair") {
		t.Fatalf("open = %v, want an error that mentions --repair", err)
	}
	expectFile(t, path, log)
	expectCopy(t, dir, nil)

	var got []Record
	l, err := Open(dir, Options{Fsync: Never, Repair: true, Logger: quiet}, func(r Record) error {
		got = append(got, r)
		return nil
	})
	if err != nil || !slices.Equal(got, sample[:1]) {
		t.Fatalf("with Repair: replayed %+v, %v", got, err)
	}
	l.Close()
	expectFile(t, path, log[:ends[1]])
	expectCopy(t, dir, log[ends[1]:])

	l, got, err = open(dir)
	if err != nil || !slices.Equal(got, sample[:1]) {
		t.Fatalf("after repair: replayed %+v, %v", got, err)
	}
	l.Close()
}

// Repair is only for damaged records. It must not erase a file that isn't ours,
// or records that the engine doesn't accept.
func TestRepairLeavesOtherProblemsAlone(t *testing.T) {
	log, _ := encode(t, sample...)
	for name, tt := range map[string]struct {
		log    []byte
		replay func(Record) error
	}{
		"another file":  {[]byte("my shopping list"), func(Record) error { return nil }},
		"newer version": {[]byte("DURAKV\x02data"), func(Record) error { return nil }},
		"replay error":  {log, func(Record) error { return errors.New("refused") }},
	} {
		t.Run(name, func(t *testing.T) {
			dir, path := writeLog(t, tt.log)
			if _, err := Open(dir, Options{Fsync: Never, Repair: true, Logger: quiet}, tt.replay); err == nil {
				t.Error("Open succeeded")
			}
			expectFile(t, path, tt.log)
			expectCopy(t, dir, nil)
		})
	}
}

// If the copy can't be made, the damaged part must stay in the log.
func TestNothingIsRemovedWithoutACopy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only folder")
	}
	log, _ := encode(t, sample...)
	log = log[:len(log)-1]
	dir, path := writeLog(t, log)
	if err := os.WriteFile(filepath.Join(dir, lockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, _, err := open(dir); err == nil || !strings.Contains(err.Error(), "cannot save a copy") {
		t.Errorf("err = %v, want cannot save a copy", err)
	}
	expectFile(t, path, log)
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
		if _, err := Open(dir, Options{Fsync: Never, Logger: quiet}, func(Record) error { return refused }); !errors.Is(err, refused) {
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
	data              []byte
	writeErr, syncErr error
	truncateErr       error
}

func (f *fakeFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "write")
	if f.writeErr != nil {
		f.data = append(f.data, p[:len(p)/2]...) // as when the disk fills up
		return len(p) / 2, f.writeErr
	}
	f.data = append(f.data, p...)
	return len(p), nil
}

func (f *fakeFile) Truncate(size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "truncate")
	if f.truncateErr == nil {
		f.data = f.data[:size]
	}
	return f.truncateErr
}

func (f *fakeFile) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "sync")
	return f.syncErr
}

func (f *fakeFile) ReadAt([]byte, int64) (int, error) { return 0, errors.New("not used") }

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

func fakeLog(f file, fsync Fsync) *Log {
	return newLog(f, 0, "", io.NopCloser(nil), Options{Fsync: fsync, Logger: quiet})
}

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
		if !l.Stats().Failing {
			t.Error("Stats do not show the failure")
		}
		if err := l.Close(); !errors.Is(err, ErrFailed) {
			t.Errorf("Close = %v, want ErrFailed", err)
		}
	}
	t.Run("write that can't be undone", func(t *testing.T) {
		f := &fakeFile{writeErr: broken, truncateErr: broken}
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

// A full disk must not need a restart: each failed write is undone completely,
// and writing works again when there is space.
func TestFailedWriteIsUndone(t *testing.T) {
	var messages bytes.Buffer
	f := &fakeFile{}
	l := newLog(f, 0, "", io.NopCloser(nil), Options{Fsync: Never, Logger: slog.New(slog.NewTextHandler(&messages, nil))})
	if err := l.Append(sample[0]); err != nil {
		t.Fatal(err)
	}
	f.fail(errors.New("disk full"), nil)
	for range 100 {
		if err := l.Append(sample[1]); err != ErrNotSaved {
			t.Fatalf("Append = %v, want ErrNotSaved", err)
		}
	}
	if !l.Stats().Failing {
		t.Error("Stats do not show the failure")
	}
	f.fail(nil, nil)
	if err := l.Append(sample[2:]...); err != nil {
		t.Fatalf("Append with space again = %v", err)
	}
	if l.Stats().Failing {
		t.Error("Stats still show a failure")
	}
	if err := l.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	want, _ := encode(t, append([]Record{sample[0]}, sample[2:]...)...)
	if !bytes.Equal(f.data, want[len(header):]) {
		t.Errorf("log holds %x\nwant %x", f.data, want[len(header):])
	}
	if n := strings.Count(messages.String(), "\n"); n != 2 {
		t.Errorf("%d messages for 100 failures, want one failure and one recovery:\n%s", n, &messages)
	}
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
