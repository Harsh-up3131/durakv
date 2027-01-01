package server

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Harsh-up3131/durakv/internal/aof"
	"github.com/Harsh-up3131/durakv/internal/engine"
	"github.com/Harsh-up3131/durakv/internal/resp"
)

func TestDispatch(t *testing.T) {
	longKey := strings.Repeat("k", 64<<10+1)
	const tooLong = "-ERR key is too long (limit 65536 bytes)\r\n"
	const notInteger = "-ERR value is not an integer or out of range\r\n"
	const syntax = "-ERR syntax error\r\n"

	// Each engine starts with name=Harsh and n=5.
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"PING"}, "+PONG\r\n"},
		{[]string{"PiNg", "hi"}, "$2\r\nhi\r\n"},
		{[]string{"PING", "a", "b"}, "-ERR wrong number of arguments for 'ping' command\r\n"},
		{[]string{"ECHO", "a\r\nb"}, "$4\r\na\r\nb\r\n"},
		{[]string{"COMMAND", "DOCS"}, "*0\r\n"},
		{[]string{"DBSIZE"}, ":2\r\n"},
		{[]string{"BGREWRITEAOF"}, "+Background append only file rewriting started\r\n"},

		{[]string{"SET", "k", "v"}, "+OK\r\n"},
		{[]string{"SET", "k", "v", "nx"}, "+OK\r\n"},
		{[]string{"SET", "name", "v", "NX"}, "$-1\r\n"},
		{[]string{"SET", "k", "v", "XX"}, "$-1\r\n"},
		{[]string{"SET", "name", "v", "xx"}, "+OK\r\n"},
		{[]string{"SET", "k", "v", "NX", "XX"}, syntax},
		{[]string{"SET", "k", "v", "XX", "NX"}, syntax},
		{[]string{"SET", "k", "v", "what"}, syntax},
		{[]string{"SET", "k", "v", "EX", "5"}, "+OK\r\n"},
		{[]string{"SET", "k", "v", "nx", "px", "5"}, "+OK\r\n"},
		{[]string{"SET", "k", "v", "EX", "5", "XX"}, "$-1\r\n"},
		{[]string{"SET", "k", "v", "EX", "5", "EX", "6"}, "+OK\r\n"},
		{[]string{"SET", "k", "v", "EX", "5", "PX", "5"}, syntax},
		{[]string{"SET", "k", "v", "EX"}, syntax},
		{[]string{"SET", "k", "v", "EX", "abc", "what"}, syntax},
		{[]string{"SET", "k", "v", "EX", "abc"}, notInteger},
		{[]string{"SET", "k", "v", "EX", "0"}, "-ERR invalid expire time in 'set' command\r\n"},
		{[]string{"SET", "k", "v", "PX", "-1"}, "-ERR invalid expire time in 'set' command\r\n"},
		{[]string{"SET", "k", "v", "EX", "9223372036854775807"}, "-ERR invalid expire time in 'set' command\r\n"},
		{[]string{"SET", "k", "v", "PX", "9223372036854775807"}, "-ERR invalid expire time in 'set' command\r\n"},

		{[]string{"EXPIRE", "name", "5"}, ":1\r\n"},
		{[]string{"EXPIRE", "missing", "5"}, ":0\r\n"},
		{[]string{"EXPIRE", "name", "0"}, ":1\r\n"},
		{[]string{"EXPIRE", "name", "-9223372036854775"}, ":1\r\n"},
		{[]string{"EXPIRE", "name", "-9223372036854775808"}, "-ERR invalid expire time in 'expire' command\r\n"},
		{[]string{"EXPIRE", "name", "9223372036854775807"}, "-ERR invalid expire time in 'expire' command\r\n"},
		{[]string{"EXPIRE", "missing", "abc"}, notInteger},
		{[]string{"TTL", "name"}, ":-1\r\n"},
		{[]string{"TTL", "missing"}, ":-2\r\n"},
		{[]string{"PERSIST", "name"}, ":0\r\n"},
		{[]string{"SET", "k"}, "-ERR wrong number of arguments for 'set' command\r\n"},
		{[]string{"SET", longKey, "v"}, tooLong},
		{[]string{"SET", longKey[1:], "v"}, "+OK\r\n"},
		{[]string{"SET", "k", longKey}, "+OK\r\n"}, // a value may be longer

		{[]string{"GET", "name"}, "$5\r\nHarsh\r\n"},
		{[]string{"GET", "missing"}, "$-1\r\n"},
		{[]string{"GET"}, "-ERR wrong number of arguments for 'get' command\r\n"},
		{[]string{"DEL", "name", "missing", "n"}, ":2\r\n"},
		{[]string{"DEL", "name", longKey}, tooLong},
		{[]string{"EXISTS", "name", "name", "missing"}, ":2\r\n"},
		{[]string{"INCR", "n"}, ":6\r\n"},
		{[]string{"INCR", "name"}, notInteger},

		{[]string{"NOPE", "x"}, "-ERR unknown command 'NOPE'\r\n"},
		{[]string{""}, "-ERR unknown command ''\r\n"},
		{[]string{"X\r\n+OK"}, "-ERR unknown command 'X  +OK'\r\n"},
		{[]string{strings.Repeat("x", 500)}, "-ERR unknown command '" + strings.Repeat("x", 128) + "'\r\n"},
	}
	for _, tt := range tests {
		name := strings.Join(tt.args, " ")
		t.Run(name[:min(len(name), 40)], func(t *testing.T) {
			e := engine.New()
			e.Set("name", "Harsh", engine.Always)
			e.Set("n", "5", engine.Always)
			var sb strings.Builder
			w := resp.NewWriter(&sb)
			New(e, DefaultConfig()).dispatch(w, tt.args)
			w.Flush()
			if sb.String() != tt.want {
				t.Errorf("got %q, want %q", sb.String(), tt.want)
			}
			if strings.HasPrefix(tt.want, "-") {
				if e.Len() != 2 || e.Exists("name", "n") != 2 {
					t.Error("a failed command changed the data")
				}
			}
		})
	}
}

type brokenLog struct{}

func (brokenLog) Append(...aof.Record) error                    { return aof.ErrFailed }
func (brokenLog) Stats() aof.Stats                              { return aof.Stats{Failing: true} }
func (brokenLog) Compact(func(begin func()) []aof.Record) error { return aof.ErrFailed }

func TestFailedLogRefusesWritesButNotReads(t *testing.T) {
	const refused = "-ERR cannot save to disk, writes are refused until restart\r\n"
	e := engine.New()
	e.Set("n", "5", engine.Always)
	e.LogTo(brokenLog{})
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"SET", "n", "6"}, refused},
		{[]string{"INCR", "n"}, refused},
		{[]string{"DEL", "n"}, refused},
		{[]string{"GET", "n"}, "$1\r\n5\r\n"},
	} {
		var sb strings.Builder
		w := resp.NewWriter(&sb)
		New(e, DefaultConfig()).dispatch(w, tt.args)
		w.Flush()
		if sb.String() != tt.want {
			t.Errorf("%q: got %q, want %q", tt.args, sb.String(), tt.want)
		}
	}
}

func TestTTLIsRoundedToTheNearestSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for ms, want := range map[string]string{
			"499": ":0\r\n", "500": ":1\r\n", "1499": ":1\r\n", "1500": ":2\r\n", "9000000000000000000": ":9000000000000000\r\n",
		} {
			e := engine.New()
			var sb strings.Builder
			w := resp.NewWriter(&sb)
			New(e, DefaultConfig()).dispatch(w, []string{"SET", "k", "v", "PX", ms})
			New(e, DefaultConfig()).dispatch(w, []string{"TTL", "k"})
			New(e, DefaultConfig()).dispatch(w, []string{"PERSIST", "k"})
			w.Flush()
			if got := sb.String(); got != "+OK\r\n"+want+":1\r\n" {
				t.Errorf("PX %s: got %q, want TTL %q", ms, got, want)
			}
		}
	})
}

func TestValueOverMemoryLimit(t *testing.T) {
	e := engine.New()
	e.LimitMemory(1000)
	var sb strings.Builder
	w := resp.NewWriter(&sb)
	New(e, DefaultConfig()).dispatch(w, []string{"SET", "k", strings.Repeat("v", 1000)})
	w.Flush()
	if want := "-ERR key and value do not fit in the memory limit\r\n"; sb.String() != want {
		t.Errorf("got %q, want %q", sb.String(), want)
	}
}
