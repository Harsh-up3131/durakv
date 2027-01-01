package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// program is the real durakv, built once for all tests.
var program string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "durakv-gateway-test")
	if err != nil {
		panic(err)
	}
	program = filepath.Join(dir, "durakv")
	out, err := exec.Command("go", "build", "-o", program, "github.com/Harsh-up3131/durakv/cmd/durakv").CombinedOutput()
	if err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func testConfig(t *testing.T) SupervisorConfig {
	return SupervisorConfig{
		Program: program, Addr: freeAddr(t), Dir: filepath.Join(t.TempDir(), "data"),
		Stderr: io.Discard, Log: slog.New(slog.DiscardHandler),
	}
}

func startSupervisor(t *testing.T, cfg SupervisorConfig) *Supervisor {
	t.Helper()
	s, err := StartSupervisor(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	return s
}

func (s *Supervisor) pid() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.child.cmd.Process.Pid
}

func waitReady(t *testing.T, s *Supervisor, oldPID int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !s.Ready() || s.pid() == oldPID; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("DuraKV did not come back")
		}
	}
}

// The whole demo: a visitor saves something, crashes the server and reads it.
func TestDataSurvivesTheCrashButton(t *testing.T) {
	t.Parallel()
	s := startSupervisor(t, testConfig(t))
	b := &browser{h: newGatewayFor(s.cfg.Addr, s), addr: "1.1.1.1"}
	b.expect(t, "SET name DuraKV", `{"type":"status","value":"OK"}`)
	before := s.pid()
	if w := b.request("POST", "/api/crash", ""); w.Code != 200 {
		t.Fatalf("crash: got %d %s", w.Code, w.Body)
	}
	if s.pid() == before || syscall.Kill(before, 0) == nil {
		t.Error("the old process is still there")
	}
	b.expect(t, "GET name", `{"type":"value","value":"DuraKV"}`)
	if w := b.request("POST", "/api/crash", ""); w.Code != 429 {
		t.Errorf("second crash: got %d, want 429", w.Code)
	}
}

func TestOneCrashPerMinute(t *testing.T) {
	t.Parallel()
	s := startSupervisor(t, testConfig(t))
	var mu sync.Mutex
	crashes := 0
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, err := s.Crash(t.Context())
			var tooSoon tooSoonError
			if err != nil && !errors.As(err, &tooSoon) {
				t.Error(err)
			}
			if err == nil {
				mu.Lock()
				crashes++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if crashes != 1 {
		t.Errorf("%d crashes at once, want 1", crashes)
	}
	s.mu.Lock()
	s.lastCrash = time.Now().Add(-crashEvery)
	s.mu.Unlock()
	if _, err := s.Crash(t.Context()); err != nil {
		t.Errorf("a minute later: %v", err)
	}
}

// The visitor closing the page must not stop the restart.
func TestCrashGoesOnWithoutTheVisitor(t *testing.T) {
	t.Parallel()
	s := startSupervisor(t, testConfig(t))
	before := s.pid()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Crash(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	waitReady(t, s, before)
}

func TestRestartsAfterUnexpectedEnd(t *testing.T) {
	t.Parallel()
	s := startSupervisor(t, testConfig(t))
	for range 2 {
		before := s.pid()
		syscall.Kill(before, syscall.SIGKILL)
		waitReady(t, s, before)
	}
	// This did not use up the visitors' crash.
	if _, err := s.Crash(t.Context()); err != nil {
		t.Error(err)
	}
}

// While it can't start, it keeps trying and reports that it is down.
func TestKeepsTryingToRestart(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Program = filepath.Join(t.TempDir(), "durakv")
	if err := os.Link(program, cfg.Program); err != nil {
		t.Skip(err)
	}
	s := startSupervisor(t, cfg)
	before := s.pid()
	hidden := cfg.Program + ".hidden"
	if err := os.Rename(cfg.Program, hidden); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := s.Crash(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want a timeout", err)
	}
	if s.Ready() {
		t.Error("ready without a process")
	}
	if err := os.Rename(hidden, cfg.Program); err != nil {
		t.Fatal(err)
	}
	waitReady(t, s, before)
}

func TestStop(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	s := startSupervisor(t, cfg)
	pid := s.pid()
	s.Stop()
	s.Stop() // harmless
	if s.Ready() || syscall.Kill(pid, 0) == nil {
		t.Error("DuraKV is still there")
	}
	if s.child.err != nil {
		t.Errorf("it did not end cleanly: %v", s.child.err)
	}
	if _, err := s.Crash(t.Context()); err != errNotReady {
		t.Errorf("crash after stop: got %v", err)
	}
}

func TestFirstStartFails(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Program = "/no/such/program"
	if _, err := StartSupervisor(t.Context(), cfg); err == nil {
		t.Error("missing program: no error")
	}
}

// Another server on the address, such as the user's own Redis, must never be
// taken for DuraKV.
func TestAddressInUse(t *testing.T) {
	t.Parallel()
	e, db := startDatabase(t)
	cfg := testConfig(t)
	cfg.Addr = db
	s, err := StartSupervisor(t.Context(), cfg)
	if err == nil {
		s.Stop()
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), "before it was ready") {
		t.Errorf("got %v", err)
	}
	if e.Len() != 0 {
		t.Error("the other server was changed")
	}
}

func TestStopWhileStarting(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Program = filepath.Join(t.TempDir(), "slow") // never answers
	if err := os.WriteFile(cfg.Program, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := StartSupervisor(ctx, cfg); err != errStopped {
		t.Errorf("got %v, want %v", err, errStopped)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}
