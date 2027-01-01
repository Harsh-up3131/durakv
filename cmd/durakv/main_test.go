package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// session runs the server with args, sends input, checks the reply and stops
// the server.
func session(t *testing.T, args []string, input, want string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	logs, stderr := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, append([]string{"--addr", "127.0.0.1:0"}, args...), stderr)
		stderr.Close()
	}()

	var addr string
	lines := bufio.NewScanner(logs)
	for addr == "" && lines.Scan() {
		if strings.Contains(lines.Text(), "msg=listening") {
			addr = regexp.MustCompile(`127\.0\.0\.1:\d+`).FindString(lines.Text())
		}
	}
	if addr == "" {
		t.Fatalf("server did not start: %v", <-done)
	}
	go io.Copy(io.Discard, logs)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, input)
	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); string(got) != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not stop")
	}
}

func TestDataSurvivesRestart(t *testing.T) {
	const (
		incr = "*2\r\n$4\r\nINCR\r\n$1\r\nn\r\n"
		get  = "*2\r\n$3\r\nGET\r\n$1\r\nn\r\n"
	)
	for _, fsync := range []string{"always", "everysec", "no"} {
		t.Run(fsync, func(t *testing.T) {
			args := []string{"--dir", filepath.Join(t.TempDir(), "data"), "--fsync", fsync}
			session(t, args, incr+incr, ":1\r\n:2\r\n")
			session(t, args, get+incr, "$1\r\n2\r\n:3\r\n")
			session(t, args, get, "$1\r\n3\r\n")
		})
	}
}

func TestRepairFlag(t *testing.T) {
	const set, get = "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n", "*2\r\n$3\r\nGET\r\n$1\r\nk\r\n"
	dir := t.TempDir()
	args := []string{"--dir", dir}
	session(t, args, set, "+OK\r\n")

	// Zeros are not a record that was cut off, so they need the flag.
	f, err := os.OpenFile(filepath.Join(dir, "durakv.aof"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(make([]byte, 100))
	f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := run(ctx, append([]string{"--addr", "127.0.0.1:0"}, args...), io.Discard); err == nil {
		t.Fatal("started with a damaged log")
	}
	session(t, append(args, "--repair"), get, "$1\r\nv\r\n")
	session(t, args, get, "$1\r\nv\r\n")
}

func TestRunRejectsBadStart(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	for name, args := range map[string][]string{
		"port in use":      {"--addr", busy.Addr().String()},
		"no clients":       {"--maxclients", "0"},
		"unknown flag":     {"--nope"},
		"extra argument":   {"extra"},
		"not a number":     {"--maxclients", "many"},
		"address is wrong": {"--addr", "nowhere"},
		"negative memory":  {"--maxmemory", "-1"},
		"fsync is wrong":   {"--fsync", "sometimes"},
		"missing parent":   {"--dir", "no/such/folder"},
	} {
		t.Run(name, func(t *testing.T) {
			// If run starts serving by mistake, this stops it and err is nil.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := run(ctx, append([]string{"--dir", t.TempDir()}, args...), &strings.Builder{}); err == nil {
				t.Error("run succeeded, want an error")
			}
		})
	}
}
