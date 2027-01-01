package server

import (
	"errors"
	"math"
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
	run      func(s *Server, w *resp.Writer, args []string)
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
	"expire":  {2, 2, firstKey, expire},
	"ttl":     {1, 1, firstKey, ttl},
	"persist": {1, 1, firstKey, persist},

	"bgrewriteaof": {0, 0, noKeys, bgrewriteaof},
	"info":         {0, 1, noKeys, info},
}

// dispatch runs one command and writes its reply. args[0] is the name.
func (s *Server) dispatch(w *resp.Writer, args []string) {
	s.stats.commands.Add(1)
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
	cmd.run(s, w, args)
}

func ping(_ *Server, w *resp.Writer, args []string) {
	if len(args) == 0 {
		w.SimpleString("PONG")
		return
	}
	w.Bulk(args[0])
}

func echo(_ *Server, w *resp.Writer, args []string) {
	w.Bulk(args[0])
}

// commandInfo satisfies redis-cli, which asks for command details when it
// connects.
func commandInfo(_ *Server, w *resp.Writer, _ []string) {
	w.Array(0)
}

func bgrewriteaof(s *Server, w *resp.Writer, _ []string) {
	if err := s.engine.StartCompaction(); err != nil {
		writeError(w, "", err)
		return
	}
	w.SimpleString("Background append only file rewriting started")
}

func dbsize(s *Server, w *resp.Writer, _ []string) {
	w.Integer(int64(s.engine.Len()))
}

func set(s *Server, w *resp.Writer, args []string) {
	cond := engine.Always
	var unit, amount string
	for i := 2; i < len(args); i++ {
		switch opt := strings.ToUpper(args[i]); {
		case opt == "NX" && cond != engine.IfExists:
			cond = engine.IfMissing
		case opt == "XX" && cond != engine.IfMissing:
			cond = engine.IfExists
		case (opt == "EX" || opt == "PX") && (unit == "" || unit == opt) && i+1 < len(args):
			i++
			unit, amount = opt, args[i]
		default:
			w.Error("ERR syntax error")
			return
		}
	}

	var stored bool
	var err error
	if unit == "" {
		stored, err = s.engine.Set(args[0], args[1], cond)
	} else {
		var ttl int64
		if ttl, err = parseTTL(amount, unit == "EX"); err == nil {
			stored, err = s.engine.SetWithTTL(args[0], args[1], cond, ttl)
		}
	}
	switch {
	case err != nil:
		writeError(w, "set", err)
	case !stored:
		w.Null()
	default:
		w.SimpleString("OK")
	}
}

// parseTTL returns a time in milliseconds.
func parseTTL(s string, seconds bool) (int64, error) {
	n, err := engine.ParseInt(s)
	if err != nil || !seconds {
		return n, err
	}
	if n > math.MaxInt64/1000 || n < math.MinInt64/1000 {
		return 0, engine.ErrInvalidExpiry
	}
	return n * 1000, nil
}

func writeError(w *resp.Writer, name string, err error) {
	msg := "ERR " + err.Error()
	if errors.Is(err, engine.ErrInvalidExpiry) {
		msg += " in '" + name + "' command"
	}
	w.Error(msg)
}

func writeBool(w *resp.Writer, name string, ok bool, err error) {
	switch {
	case err != nil:
		writeError(w, name, err)
	case ok:
		w.Integer(1)
	default:
		w.Integer(0)
	}
}

func expire(s *Server, w *resp.Writer, args []string) {
	ttl, err := parseTTL(args[1], true)
	if err != nil {
		writeError(w, "expire", err)
		return
	}
	ok, err := s.engine.Expire(args[0], ttl)
	writeBool(w, "expire", ok, err)
}

func persist(s *Server, w *resp.Writer, args []string) {
	ok, err := s.engine.Persist(args[0])
	writeBool(w, "persist", ok, err)
}

func ttl(s *Server, w *resp.Writer, args []string) {
	left := s.engine.TTL(args[0])
	if left >= 0 {
		// To the nearest second, as in Redis. Written so it can't overflow.
		left = left/1000 + (left%1000+500)/1000
	}
	w.Integer(left)
}

func get(s *Server, w *resp.Writer, args []string) {
	value, ok := s.engine.Get(args[0])
	if !ok {
		w.Null()
		return
	}
	w.Bulk(value)
}

func del(s *Server, w *resp.Writer, args []string) {
	n, err := s.engine.Del(args...)
	if err != nil {
		writeError(w, "", err)
		return
	}
	w.Integer(int64(n))
}

func exists(s *Server, w *resp.Writer, args []string) {
	w.Integer(int64(s.engine.Exists(args...)))
}

func incr(s *Server, w *resp.Writer, args []string) {
	n, err := s.engine.Incr(args[0])
	if err != nil {
		writeError(w, "", err)
		return
	}
	w.Integer(n)
}
