package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRunServesUntilStopped(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	logs, stderr := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"--addr", "127.0.0.1:0"}, stderr) }()

	line, err := bufio.NewReader(logs).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, logs)
	addr := regexp.MustCompile(`127\.0\.0\.1:\d+`).FindString(line)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial from log line %q: %v", line, err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "*1\r\n$4\r\nPING\r\n")
	if got, err := bufio.NewReader(c).ReadString('\n'); got != "+PONG\r\n" {
		t.Fatalf("got %q, %v", got, err)
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("run did not stop")
	}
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
	} {
		t.Run(name, func(t *testing.T) {
			// If run starts serving by mistake, this stops it and err is nil.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := run(ctx, args, &strings.Builder{}); err == nil {
				t.Error("run succeeded, want an error")
			}
		})
	}
}
