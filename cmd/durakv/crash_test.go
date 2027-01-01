package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Harsh-up3131/durakv/internal/resp"
)

var crashRounds = flag.Int("crash.rounds", 10, "how often TestCrash kills the server, for each fsync setting")

const runMainEnv = "DURAKV_TEST_RUN_MAIN"

// TestMain lets the test binary act as the real server, in a process of its own
// that can be killed. The server then has the race detector on if the test does,
// and a cached test result is never used after the server has changed.
func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestCrash kills the server with SIGKILL while clients are writing and the log is
// being compacted, restarts it
// and checks that every confirmed change is there. It can't show what happens
// when power is lost, because the operating system keeps running.
func TestCrash(t *testing.T) {
	const clients = 8
	for _, fsync := range []string{"always", "everysec", "no"} {
		t.Run(fsync, func(t *testing.T) {
			t.Parallel()
			args := []string{"--addr", "127.0.0.1:0", "--dir", t.TempDir(), "--fsync", fsync}
			cs := make([]*client, clients)
			for i := range cs {
				cs[i] = &client{id: i, data: map[string]stored{}}
			}

			compacted, unfinished := 0, 0
			p := startProcess(t, args)
			for round := range *crashRounds {
				var wg sync.WaitGroup
				for _, c := range cs {
					wg.Go(func() { c.writeUntilCrash(t, p.addr) })
				}
				wg.Go(func() { compactUntilCrash(p.addr) })
				sleepUpTo(300 * time.Millisecond)
				p.kill()
				wg.Wait()
				compacted += strings.Count(p.output(), `msg="log compacted"`)

				// Sometimes crash again while the data is being loaded.
				if round%3 == 0 {
					p := launch(t, args)
					sleepUpTo(30 * time.Millisecond)
					p.kill()
				}
				p = startProcess(t, args)
				if strings.Contains(p.output(), "unfinished compaction") {
					unfinished++
				}
				verify(t, p.addr, cs)
				if t.Failed() {
					t.Fatalf("failed after crash %d", round+1)
				}
			}

			if err := p.stop(); err != nil {
				t.Errorf("clean stop: %v\n%s", err, p.output())
			}
			verify(t, startProcess(t, args).addr, cs)

			confirmed := 0
			for _, c := range cs {
				confirmed += c.confirmed
			}
			if confirmed < *crashRounds {
				t.Errorf("only %d changes were confirmed, too few to prove anything", confirmed)
			}
			t.Logf("%d crashes, %d confirmed changes, %d compactions, %d crashes during a compaction", *crashRounds, confirmed, compacted, unfinished)
		})
	}
}

func sleepUpTo(d time.Duration) { time.Sleep(rand.N(d)) }

// client changes its own keys, one command at a time, and remembers what the
// server confirmed.
type client struct {
	id        int
	data      map[string]stored // confirmed
	confirmed int               // number of changes

	// pending is the change without a reply when the server was killed. It may
	// have been made or not; both are correct.
	pending *change
}

// stored is a value and whether it has an expiry, which is always far away.
type stored struct {
	value   string
	expires bool
}

type change struct {
	key string
	stored
	deleted bool
}

const keysPerClient = 20

func (c *client) key(i int) string { return fmt.Sprintf("client%d:%d", c.id, i) }

// next picks a random command, the change it makes and the reply it must get.
func (c *client) next() (args []string, ch change, reply string) {
	// The first keys are counters, so INCR never meets text.
	const counters = 5
	n := rand.IntN(keysPerClient)
	key := c.key(n)
	old, exists := c.data[key]
	switch rand.IntN(10) {
	case 0:
		if exists {
			return []string{"EXPIRE", key, "100000"}, change{key: key, stored: stored{old.value, true}}, ":1"
		}
	case 1:
		if exists && old.expires {
			return []string{"PERSIST", key}, change{key: key, stored: stored{old.value, false}}, ":1"
		}
	}
	switch {
	case rand.IntN(5) == 0:
		reply = ":0"
		if exists {
			reply = ":1"
		}
		return []string{"DEL", key}, change{key: key, deleted: true}, reply
	case n < counters:
		i, _ := strconv.Atoi(old.value) // 0 if missing
		value := strconv.Itoa(i + 1)
		return []string{"INCR", key}, change{key: key, stored: stored{value, old.expires}}, ":" + value
	default:
		size := rand.IntN(2000)
		if rand.IntN(20) == 0 {
			size = rand.IntN(200_000) // a longer write is more likely to be hit
		}
		// Each value is different, so an old one can't pass for a new one.
		value := strings.Repeat(strconv.FormatUint(rand.Uint64(), 36), size/10+1)
		if rand.IntN(3) == 0 {
			return []string{"SET", key, value, "EX", "100000"}, change{key: key, stored: stored{value, true}}, "+OK"
		}
		return []string{"SET", key, value}, change{key: key, stored: stored{value, false}}, "+OK"
	}
}

func (c *client) writeUntilCrash(t *testing.T, addr string) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return // already killed
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		args, ch, want := c.next()
		c.pending = &ch
		got, err := call(conn, r, args...)
		if err != nil {
			return
		}
		if got != want {
			t.Errorf("%s %s: reply %.80q, want %q", args[0], args[1], got, want)
			return
		}
		c.apply(ch)
		c.pending = nil
		c.confirmed++
	}
}

// compactUntilCrash compacts the log again and again, so that some crashes come
// in the middle of it.
func compactUntilCrash(addr string) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	for err == nil {
		sleepUpTo(40 * time.Millisecond)
		_, err = call(conn, r, "BGREWRITEAOF")
	}
}

func (c *client) apply(ch change) {
	if ch.deleted {
		delete(c.data, ch.key)
	} else {
		c.data[ch.key] = ch.stored
	}
}

// verify compares the server with what every client knows.
func verify(t *testing.T, addr string, cs []*client) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(conn)
	matches := func(c *client, key, reply, ttl string) bool {
		want, exists := c.data[key]
		if !exists {
			return reply == "$-1" && ttl == ":-2"
		}
		return reply == "$"+want.value && (ttl != ":-1") == want.expires
	}
	total := 0
	for _, c := range cs {
		for i := range keysPerClient {
			key := c.key(i)
			reply, err := call(conn, r, "GET", key)
			if err != nil {
				t.Fatal(err)
			}
			ttl, err := call(conn, r, "TTL", key)
			if err != nil {
				t.Fatal(err)
			}
			if !matches(c, key, reply, ttl) && c.pending != nil && c.pending.key == key {
				c.apply(*c.pending) // it was made after all
			}
			if !matches(c, key, reply, ttl) {
				want := c.data[key]
				t.Errorf("%s: got %.60q (%d bytes), TTL %s; want %.60q (%d bytes), expires %v", key, reply, len(reply), ttl, want.value, len(want.value), want.expires)
			}
		}
		c.pending = nil
		total += len(c.data)
	}
	if reply, err := call(conn, r, "DBSIZE"); err != nil || reply != fmt.Sprintf(":%d", total) {
		t.Errorf("DBSIZE = %q, %v; want %d keys", reply, err, total)
	}
}

// call sends a command and returns the reply: its type character and the
// contents, or "$-1" for a missing value.
func call(conn net.Conn, r *bufio.Reader, args ...string) (string, error) {
	w := resp.NewWriter(conn)
	w.Array(len(args))
	for _, a := range args {
		w.Bulk(a)
	}
	if err := w.Flush(); err != nil {
		return "", err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimSuffix(line, "\r\n")
	if line[0] != '$' || line == "$-1" {
		return line, nil
	}
	size, err := strconv.Atoi(line[1:])
	if err != nil {
		return "", err
	}
	value := make([]byte, size+2)
	if _, err := io.ReadFull(r, value); err != nil {
		return "", err
	}
	return "$" + string(value[:size]), nil
}

// process is a running server.
type process struct {
	t    *testing.T
	cmd  *exec.Cmd
	addr string

	listening chan string   // gets the address once
	drained   chan struct{} // closed when the process has closed its output
	mu        sync.Mutex
	log       strings.Builder
	once      sync.Once
	exit      error
}

var listeningLine = regexp.MustCompile(`msg=listening addr=(\S+)`)

// launch starts the server without waiting until it is ready.
func launch(t *testing.T, args []string) *process {
	t.Helper()
	p := &process{t: t, cmd: exec.Command(os.Args[0], args...), listening: make(chan string, 1), drained: make(chan struct{})}
	p.cmd.Env = append(os.Environ(), runMainEnv+"=1")
	stderr, err := p.cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.drained)
		lines := bufio.NewScanner(stderr)
		for lines.Scan() {
			p.mu.Lock()
			p.log.WriteString(lines.Text() + "\n")
			p.mu.Unlock()
			if m := listeningLine.FindStringSubmatch(lines.Text()); m != nil {
				p.listening <- m[1]
			}
		}
	}()
	t.Cleanup(p.kill)
	return p
}

func startProcess(t *testing.T, args []string) *process {
	t.Helper()
	p := launch(t, args)
	select {
	case p.addr = <-p.listening:
	case <-p.drained:
		t.Fatalf("server did not start:\n%s", p.output())
	case <-time.After(30 * time.Second):
		t.Fatalf("server is not ready after 30 seconds:\n%s", p.output())
	}
	return p
}

func (p *process) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.log.String()
}

// wait returns how the process ended, and fails the test if it had a data race
// or a panic.
func (p *process) wait() error {
	p.once.Do(func() {
		<-p.drained
		p.exit = p.cmd.Wait()
		if out := p.output(); strings.Contains(out, "DATA RACE") || strings.Contains(out, "panic:") {
			p.t.Errorf("server failed by itself:\n%s", out)
		}
	})
	return p.exit
}

func (p *process) kill() {
	p.cmd.Process.Kill() // an error means it has already ended
	p.wait()
}

func (p *process) stop() error {
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	return p.wait()
}
