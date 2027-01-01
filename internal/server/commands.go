package server

import (
	"strings"

	"github.com/Harsh-up3131/durakv/internal/engine"
	"github.com/Harsh-up3131/durakv/internal/resp"
)

const maxKeyBytes = 64 << 10

// noLimit as command.max allows any number of arguments.
const noLimit = -1

type keys int

const (
	noKeys   keys = iota
	firstKey      // the first argument is a key
	allKeys       // every argument is a key
)

// command describes one command. run gets the arguments without the command
// name, after their number and the key sizes are checked, and must write
// exactly one reply.
type command struct {
	min, max int
	keys     keys
	run      func(e *engine.Engine, w *resp.Writer, args []string)
}

var commands = map[string]command{
	"ping":    {0, 1, noKeys, ping},
	"echo":    {1, 1, noKeys, echo},
	"command": {0, noLimit, noKeys, commandInfo},
	"dbsize":  {0, 0, noKeys, dbsize},
	"set":     {2, noLimit, firstKey, set},
	"get":     {1, 1, firstKey, get},
	"del":     {1, noLimit, allKeys, del},
	"exists":  {1, noLimit, allKeys, exists},
	"incr":    {1, 1, firstKey, incr},
}

// dispatch runs one command and writes its reply. args[0] is the name.
func dispatch(e *engine.Engine, w *resp.Writer, args []string) {
	name, args := args[0], args[1:]
	cmd, ok := commands[strings.ToLower(name)]
	if !ok {
		w.Error("ERR unknown command '" + name[:min(len(name), 128)] + "'")
		return
	}
	if len(args) < cmd.min || (cmd.max != noLimit && len(args) > cmd.max) {
		w.Error("ERR wrong number of arguments for '" + strings.ToLower(name) + "' command")
		return
	}
	var toCheck []string
	switch cmd.keys {
	case firstKey:
		toCheck = args[:1]
	case allKeys:
		toCheck = args
	}
	for _, key := range toCheck {
		if len(key) > maxKeyBytes {
			w.Error("ERR key is too long (limit 65536 bytes)")
			return
		}
	}
	cmd.run(e, w, args)
}

func ping(_ *engine.Engine, w *resp.Writer, args []string) {
	if len(args) == 0 {
		w.SimpleString("PONG")
		return
	}
	w.Bulk(args[0])
}

func echo(_ *engine.Engine, w *resp.Writer, args []string) {
	w.Bulk(args[0])
}

// commandInfo satisfies redis-cli, which asks for command details when it
// connects.
func commandInfo(_ *engine.Engine, w *resp.Writer, _ []string) {
	w.Array(0)
}

func dbsize(e *engine.Engine, w *resp.Writer, _ []string) {
	w.Integer(int64(e.Len()))
}

func set(e *engine.Engine, w *resp.Writer, args []string) {
	cond := engine.Always
	for _, opt := range args[2:] {
		switch strings.ToUpper(opt) {
		case "NX":
			if cond == engine.IfExists {
				w.Error("ERR syntax error")
				return
			}
			cond = engine.IfMissing
		case "XX":
			if cond == engine.IfMissing {
				w.Error("ERR syntax error")
				return
			}
			cond = engine.IfExists
		case "EX", "PX":
			// Storing the value without its expiry would be worse than an error.
			w.Error("ERR expiry is not supported yet")
			return
		default:
			w.Error("ERR syntax error")
			return
		}
	}
	stored, err := e.Set(args[0], args[1], cond)
	switch {
	case err != nil:
		w.Error("ERR " + err.Error())
	case !stored:
		w.Null()
	default:
		w.SimpleString("OK")
	}
}

func get(e *engine.Engine, w *resp.Writer, args []string) {
	value, ok := e.Get(args[0])
	if !ok {
		w.Null()
		return
	}
	w.Bulk(value)
}

func del(e *engine.Engine, w *resp.Writer, args []string) {
	n, err := e.Del(args...)
	if err != nil {
		w.Error("ERR " + err.Error())
		return
	}
	w.Integer(int64(n))
}

func exists(e *engine.Engine, w *resp.Writer, args []string) {
	w.Integer(int64(e.Exists(args...)))
}

func incr(e *engine.Engine, w *resp.Writer, args []string) {
	n, err := e.Incr(args[0])
	if err != nil {
		w.Error("ERR " + err.Error())
		return
	}
	w.Integer(n)
}
