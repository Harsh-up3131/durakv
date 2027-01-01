package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func build(t *testing.T) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "durakv")
	if out, err := exec.Command("go", "build", "-o", program, "../durakv").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return program
}

func TestRunStartsAndStopsBoth(t *testing.T) {
	addr, db := freeAddr(t), freeAddr(t)
	args := []string{"--addr", addr, "--db", db, "--dir", filepath.Join(t.TempDir(), "data"), "--durakv", build(t), "--trusted-proxy", "172.18.0.0/16, ::/0"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- run(ctx, args, io.Discard) }()

	healthy := false
	for deadline := time.Now().Add(10 * time.Second); !healthy && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if res, err := http.Get("http://" + addr + "/health"); err == nil {
			healthy = res.StatusCode == 200
			res.Body.Close()
		}
	}
	if !healthy {
		t.Error("never healthy")
	}
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if c, err := net.Dial("tcp", db); err == nil {
		c.Close()
		t.Error("DuraKV is still running")
	}
}

func TestRunRejectsBadStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	program := build(t)
	for _, args := range [][]string{
		{"extra"},
		{"--nope"},
		{"--durakv", "/no/such/program"},
		{"--durakv", program, "--addr", "nonsense"},
		{"--trusted-proxy", "172.18.0.1"}, // not a network
	} {
		if err := run(ctx, args, io.Discard); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}
