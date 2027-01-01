package server

import (
	"strings"
	"testing"

	"github.com/Harsh-up3131/durakv/internal/aof"
	"github.com/Harsh-up3131/durakv/internal/engine"
	"github.com/Harsh-up3131/durakv/internal/resp"
)

func TestDispatch(t *testing.T) {
	longKey := strings.Repeat("k", 64<<10+1)
	const tooLong = "-ERR key is too long (limit 65536 bytes)\r\n"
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

		{[]string{"SET", "k", "v"}, "+OK\r\n"},
		{[]string{"SET", "k", "v", "nx"}, "+OK\r\n"},
		{[]string{"SET", "name", "v", "NX"}, "$-1\r\n"},
		{[]string{"SET", "k", "v", "XX"}, "$-1\r\n"},
		{[]string{"SET", "name", "v", "xx"}, "+OK\r\n"},
		{[]string{"SET", "k", "v", "NX", "XX"}, syntax},
		{[]string{"SET", "k", "v", "XX", "NX"}, syntax},
		{[]string{"SET", "k", "v", "what"}, syntax},
		{[]string{"SET", "k", "v", "EX", "5"}, "-ERR expiry is not supported yet\r\n"},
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
		{[]string{"INCR", "name"}, "-ERR value is not an integer or out of range\r\n"},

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
			dispatch(e, w, tt.args)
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

func (brokenLog) Append(...aof.Record) error { return aof.ErrFailed }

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
		dispatch(e, w, tt.args)
		w.Flush()
		if sb.String() != tt.want {
			t.Errorf("%q: got %q, want %q", tt.args, sb.String(), tt.want)
		}
	}
}
