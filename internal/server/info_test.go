package server

import (
	"bufio"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Harsh-up3131/durakv/internal/engine"
)

// readInfo sends INFO and returns its values and section names.
func readInfo(t *testing.T, c net.Conn, args ...string) (values map[string]string, sections []string) {
	t.Helper()
	send(t, c, cmd(append([]string{"INFO"}, args...)...))
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	size, err := strconv.Atoi(strings.Trim(line, "$\r\n"))
	if err != nil {
		t.Fatalf("reply starts with %q", line)
	}
	body := make([]byte, size+2)
	if _, err := io.ReadFull(r, body); err != nil {
		t.Fatal(err)
	}
	values = map[string]string{}
	for line := range strings.Lines(strings.TrimSuffix(string(body), "\r\n")) {
		line = strings.TrimSuffix(line, "\r\n")
		if name, ok := strings.CutPrefix(line, "# "); ok {
			sections = append(sections, name)
		} else if name, value, ok := strings.Cut(line, ":"); ok {
			values[name] = value
		} else if line != "" {
			t.Errorf("unexpected line %q", line)
		}
	}
	return values, sections
}

func TestInfo(t *testing.T) {
	s := start(t, func(c *Config) { c.MaxClients = 2 })
	s.engine.LimitMemory(1 << 20)
	a, b := s.dial(t), s.dial(t)
	send(t, a, cmd("SET", "k", "v", "EX", "100")+cmd("GET", "k")+cmd("GET", "x")+cmd("NOPE"))
	expect(t, a, "+OK\r\n$1\r\nv\r\n$-1\r\n-ERR unknown command 'NOPE'\r\n")
	send(t, b, cmd("PING"))
	expect(t, b, "+PONG\r\n")
	extra := s.dial(t)
	expect(t, extra, "-ERR max number of clients reached\r\n")

	got, sections := readInfo(t, a)
	for name, want := range map[string]string{
		"connected_clients":          "2",
		"maxclients":                 "2",
		"used_memory":                strconv.FormatInt(s.engine.MemoryUsed(), 10),
		"maxmemory":                  "1048576",
		"aof_last_write_status":      "ok",
		"aof_rewrite_in_progress":    "0",
		"total_connections_received": "2",
		"rejected_connections":       "1",
		"total_commands_processed":   "6", // with unknown ones and INFO itself
		"keyspace_hits":              "1",
		"keyspace_misses":            "1",
		"db0":                        "keys=1,expires=1",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	if n, err := strconv.Atoi(got["process_memory"]); err != nil || n < 1<<20 {
		t.Errorf("process_memory = %q", got["process_memory"])
	}
	if len(sections) != 6 {
		t.Errorf("sections = %q, want 6", sections)
	}

	if got, sections := readInfo(t, a, "memory"); len(sections) != 1 || got["maxmemory"] != "1048576" || got["db0"] != "" {
		t.Errorf("INFO memory: %v in %q", got, sections)
	}
	if got, sections := readInfo(t, a, "nope"); len(got)+len(sections) != 0 {
		t.Errorf("INFO of an unknown section: %v in %q", got, sections)
	}
}

func TestInfoShowsFailedWrites(t *testing.T) {
	s := start(t, nil)
	s.engine.LogTo(brokenLog{})
	if got, _ := readInfo(t, s.dial(t)); got["aof_last_write_status"] != "err" {
		t.Errorf("aof_last_write_status = %q, want err", got["aof_last_write_status"])
	}
}

func TestCommandsPerSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(engine.New(), DefaultConfig())
		stop := make(chan struct{})
		go s.stats.measureRate(stop)
		synctest.Wait()
		for _, n := range []int64{500, 20, 0} {
			s.stats.commands.Add(n)
			time.Sleep(time.Second)
			synctest.Wait()
			if got := s.stats.perSecond.Load(); got != n {
				t.Errorf("rate = %d, want %d", got, n)
			}
		}
		close(stop)
	})
}
