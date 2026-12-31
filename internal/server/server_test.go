package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Harsh-up3131/durakv/internal/engine"
)

// patience is how long a test waits for something that should happen.
const patience = 5 * time.Second

type testServer struct {
	*Server
	addr   string
	served chan error
}

// start runs a server on a free port. change may adjust the default config.
func start(t *testing.T, change func(*Config)) *testServer {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Log = slog.New(slog.DiscardHandler)
	if change != nil {
		change(&cfg)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{New(engine.New(), cfg), l.Addr().String(), make(chan error, 1)}
	go func() { s.served <- s.Serve(l) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s.Shutdown(ctx)
	})
	return s
}

func (s *testServer) dial(t *testing.T) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(patience))
	return c
}

func (s *testServer) clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(patience); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func send(t *testing.T, c net.Conn, s string) {
	t.Helper()
	if _, err := io.WriteString(c, s); err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, c net.Conn, want string) {
	t.Helper()
	got := make([]byte, len(want))
	if n, err := io.ReadFull(c, got); err != nil || string(got) != want {
		t.Fatalf("got %q, %v; want %q", got[:n], err, want)
	}
}

func expectClosed(t *testing.T, c net.Conn) {
	t.Helper()
	if n, err := c.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("read %d bytes, %v; want EOF", n, err)
	}
}

// cmd encodes a command.
func cmd(args ...string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&sb, "$%d\r\n%s\r\n", len(a), a)
	}
	return sb.String()
}

func TestClientsShareData(t *testing.T) {
	s := start(t, nil)
	a, b := s.dial(t), s.dial(t)
	send(t, a, cmd("SET", "name", "Harsh"))
	expect(t, a, "+OK\r\n")
	send(t, b, cmd("GET", "name"))
	expect(t, b, "$5\r\nHarsh\r\n")
}

func TestPipelinedRepliesKeepOrder(t *testing.T) {
	const n = 5000
	s := start(t, nil)
	c := s.dial(t)
	var in, want strings.Builder
	for i := range n {
		in.WriteString(cmd("INCR", "n"))
		fmt.Fprintf(&want, ":%d\r\n", i+1)
	}
	go io.WriteString(c, in.String())
	expect(t, c, want.String())
}

// The client waits for the first reply before it sends the rest of the second
// command, so the reply must not wait for that command.
func TestReplyIsSentWhileNextCommandIsIncomplete(t *testing.T) {
	s := start(t, nil)
	c := s.dial(t)
	second := cmd("ECHO", "hi")
	send(t, c, cmd("PING")+second[:10])
	expect(t, c, "+PONG\r\n")
	send(t, c, second[10:])
	expect(t, c, "$2\r\nhi\r\n")
}

func TestCommandErrorKeepsConnectionOpen(t *testing.T) {
	s := start(t, nil)
	c := s.dial(t)
	send(t, c, cmd("NOPE")+cmd("PING"))
	expect(t, c, "-ERR unknown command 'NOPE'\r\n+PONG\r\n")
}

func TestProtocolErrorClosesConnection(t *testing.T) {
	s := start(t, nil)
	c := s.dial(t)
	send(t, c, cmd("PING")+"*x\r\n"+cmd("PING"))
	expect(t, c, "+PONG\r\n-ERR Protocol error: invalid array length\r\n")
	expectClosed(t, c)
}

// The client is still sending the large value when the server gives up on it.
func TestProtocolErrorArrivesDespiteUnreadInput(t *testing.T) {
	s := start(t, nil)
	c := s.dial(t)
	const size = 3 << 20
	send(t, c, fmt.Sprintf("*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$%d\r\n", size))
	send(t, c, strings.Repeat("v", size))
	expect(t, c, "-ERR Protocol error: argument too large (limit 1048576 bytes)\r\n")
	expectClosed(t, c)
}

func TestMaxClients(t *testing.T) {
	s := start(t, func(c *Config) { c.MaxClients = 2 })
	a, b := s.dial(t), s.dial(t)
	for _, c := range []net.Conn{a, b} {
		send(t, c, cmd("PING"))
		expect(t, c, "+PONG\r\n")
	}
	extra := s.dial(t)
	expect(t, extra, "-ERR max number of clients reached\r\n")
	expectClosed(t, extra)

	a.Close()
	waitFor(t, "the slot to free up", func() bool { return s.clients() == 1 })
	again := s.dial(t)
	send(t, again, cmd("PING"))
	expect(t, again, "+PONG\r\n")
}

func TestIdleClientIsDisconnected(t *testing.T) {
	s := start(t, func(c *Config) { c.IdleTimeout = 50 * time.Millisecond })
	expectClosed(t, s.dial(t))
}

// Sending a byte now and then must not keep an unfinished command alive.
func TestSlowCommandIsDisconnected(t *testing.T) {
	const idle = 200 * time.Millisecond
	s := start(t, func(c *Config) { c.IdleTimeout = idle })
	c := s.dial(t)
	send(t, c, "*1\r\n$1000\r\n")
	go func() {
		for {
			if _, err := io.WriteString(c, "x"); err != nil {
				return
			}
			time.Sleep(idle / 10)
		}
	}()
	waitFor(t, "the client to connect", func() bool { return s.clients() == 1 })
	waitFor(t, "the slow client to be disconnected", func() bool { return s.clients() == 0 })
}

// The time limit is for each command, so an active client can stay connected.
func TestActiveClientOutlivesIdleTimeout(t *testing.T) {
	const idle = 300 * time.Millisecond
	s := start(t, func(c *Config) { c.IdleTimeout = idle })
	c := s.dial(t)
	for range 8 {
		send(t, c, cmd("PING"))
		expect(t, c, "+PONG\r\n")
		time.Sleep(idle / 4)
	}
}

// stall connects a client that asks for far more data than the network buffers
// hold and never reads it, and returns once the server is stuck sending.
func stall(t *testing.T, s *testServer) {
	t.Helper()
	c := s.dial(t)
	s.engine.Set("big", strings.Repeat("v", 1<<20), engine.Always)
	send(t, c, strings.Repeat(cmd("GET", "big"), 64)+cmd("SET", "end", "1"))
	time.Sleep(100 * time.Millisecond)
	if s.clients() != 1 || s.engine.Exists("end") != 0 {
		t.Fatal("the server is not stuck sending")
	}
}

func TestClientThatNeverReadsIsDisconnected(t *testing.T) {
	s := start(t, func(c *Config) { c.WriteTimeout = 300 * time.Millisecond })
	stall(t, s)
	waitFor(t, "the client to be disconnected", func() bool { return s.clients() == 0 })
}

func TestShutdownClosesIdleClients(t *testing.T) {
	s := start(t, nil)
	c := s.dial(t)
	send(t, c, cmd("PING"))
	expect(t, c, "+PONG\r\n")

	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
	expectClosed(t, c)
	if err := <-s.served; err != nil {
		t.Errorf("Serve = %v, want nil", err)
	}
	if _, err := net.Dial("tcp", s.addr); err == nil {
		t.Error("connected after Shutdown")
	}
}

func TestShutdownForcesStuckClients(t *testing.T) {
	s := start(t, nil)
	stall(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown = %v, want DeadlineExceeded", err)
	}
	if n := s.clients(); n != 0 {
		t.Errorf("%d clients left", n)
	}
}

// Shutdown arrives while clients are busy. Every command that ran must have
// been answered: the count of replies must equal the final counter.
func TestShutdownAnswersEveryCommandThatRan(t *testing.T) {
	const clients = 20
	s := start(t, nil)
	var wg sync.WaitGroup
	replies := make([]int, clients)
	for i := range clients {
		c := s.dial(t)
		// Pipelined, so there are commands waiting when Shutdown comes. The
		// server may close first, which makes this write fail.
		go func() {
			batch := strings.Repeat(cmd("INCR", "n"), 10)
			for {
				if _, err := io.WriteString(c, batch); err != nil {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		wg.Go(func() {
			got, _ := io.ReadAll(c)
			replies[i] = bytes.Count(got, []byte("\r\n"))
		})
	}
	waitFor(t, "some commands", func() bool { return s.engine.Exists("n") == 1 })
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
	wg.Wait()
	total := 0
	for _, n := range replies {
		total += n
	}
	if n, _ := s.engine.Get("n"); n != fmt.Sprint(total) {
		t.Errorf("%s commands ran, but clients got %d replies", n, total)
	}
}

// Shutdown arrives while the server is waiting for a client that has fallen
// behind, so replies are still queued on our side and more commands are unread.
// Once the client catches up, it must get the reply to every command that ran.
func TestShutdownRepliesReachClientThatFellBehind(t *testing.T) {
	s := start(t, nil)
	s.engine.Set("big", strings.Repeat("v", 64<<10), engine.Always)
	c := s.dial(t)
	send(t, c, strings.Repeat(cmd("GET", "big")+cmd("INCR", "n"), 1000))
	// Wait until the counter stops, which means the server is stuck sending.
	last := ""
	waitFor(t, "the server to get stuck", func() bool {
		time.Sleep(50 * time.Millisecond)
		now, _ := s.engine.Get("n")
		stuck := now != "" && now == last
		last = now
		return stuck
	})
	if last == "1000" {
		t.Fatal("the server was not stuck sending")
	}

	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		done <- s.Shutdown(ctx)
	}()
	waitFor(t, "shutdown to start", s.closing.Load)
	got, err := io.ReadAll(c)
	c.Close()
	if err := <-done; err != nil {
		t.Errorf("Shutdown = %v", err)
	}
	// Only the replies to INCR contain a colon.
	replies := bytes.Count(got, []byte(":"))
	if n, _ := s.engine.Get("n"); n != fmt.Sprint(replies) || err != nil {
		t.Errorf("%s commands ran, but got %d replies, %v", n, replies, err)
	}
}
