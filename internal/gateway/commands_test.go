package gateway

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestSplit(t *testing.T) {
	for _, tt := range []struct {
		line string
		want []string
	}{
		{"", nil},
		{"  \t\n ", nil},
		{" GET   name ", []string{"GET", "name"}},
		{`SET a "hello world" EX 5`, []string{"SET", "a", "hello world", "EX", "5"}},
		{`"a\"b\\c\nd\x"`, []string{"a\"b\\c\ndx"}},
		{`'a\n"b'`, []string{`a\n"b`}},
		{`"" ''`, []string{"", ""}},
		{`it's`, []string{"it's"}},
		{`"नमस्ते" é`, []string{"नमस्ते", "é"}},
	} {
		if got, err := split(tt.line); err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %q, %v; want %q", tt.line, got, err, tt.want)
		}
	}
	for _, line := range []string{`"`, `'a`, `"a\"`, `"a\`, `"a"b`, `'a''b'`} {
		if got, err := split(line); err != errQuotes {
			t.Errorf("%s: got %q, %v; want %v", line, got, err, errQuotes)
		}
	}
}

func TestPrepare(t *testing.T) {
	longest := strings.Repeat("k", 256)
	for _, tt := range []struct{ line, want string }{
		{"get a", "GET p:a"},
		{"TTL a", "TTL p:a"},
		{"DEL a b", "DEL p:a p:b"},
		{"EXISTS a a", "EXISTS p:a p:a"},
		{"GET " + longest, "GET p:" + longest},
		{"EXPIRE a 30", "EXPIRE p:a 30"},
		{"EXPIRE a 600", "EXPIRE p:a 600"},
		{"EXPIRE a 601", "EXPIRE p:a 600"},
		{"EXPIRE a -1", "EXPIRE p:a -1"},
		{"SET a v", "SET p:a v EX 600"},
		{"SET a v nx", "SET p:a v NX EX 600"},
		{"SET a v ex 30 xx", "SET p:a v EX 30 XX"},
		{"SET a v EX 9223372036854775807", "SET p:a v EX 600"},
		{"SET a v PX 600001", "SET p:a v PX 600000"},
		{"SET a v PX 500", "SET p:a v PX 500"},
		{"SET a v EX 1 EX 9999", "SET p:a v EX 1 EX 600"},
		{"SET EX EX", "SET p:EX EX EX 600"}, // a key and a value, not options
	} {
		got, err := prepare("p:", strings.Fields(tt.line))
		if err != nil || strings.Join(got, " ") != tt.want {
			t.Errorf("%.40s: got %q, %v; want %q", tt.line, got, err, tt.want)
		}
	}
}

func TestPrepareRefuses(t *testing.T) {
	for _, tt := range []struct{ line, want string }{
		{"", "empty"},
		{"FLUSHALL", "allows only"},
		{"INCR a", "allows only"},
		{"PERSIST a", "allows only"},
		{"INFO", "allows only"},
		{"BGREWRITEAOF", "allows only"},
		{"GET", "number of arguments"},
		{"GET a b", "number of arguments"},
		{"TTL", "number of arguments"},
		{"DEL", "number of arguments"},
		{"EXPIRE a", "number of arguments"},
		{"EXPIRE a 1 NX", "number of arguments"},
		{"SET a", "number of arguments"},
		{"DEL" + strings.Repeat(" a", 11), "too many keys"},
		{"SET a v KEEPTTL", "syntax"},
		{"SET a v EX", "syntax"},
		{"SET a v EX +5", "integer"},
		{"SET a v EX 007", "integer"},
		{"SET a v EX 9223372036854775808", "integer"},
		{"EXPIRE a x", "integer"},
		{"GET " + strings.Repeat("k", 257), "key is too long"},
		{"DEL a " + strings.Repeat("k", 257), "key is too long"},
		{"SET " + strings.Repeat("k", 257) + " v", "key is too long"},
		{"EXPIRE " + strings.Repeat("k", 257) + " 1", "key is too long"},
		{"SET a " + strings.Repeat("v", 4097), "value is too long"},
	} {
		got, err := prepare("p:", strings.Fields(tt.line))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%.40s: got %q, %v; want an error with %q", tt.line, got, err, tt.want)
		}
	}
	if _, err := prepare("p:", []string{"SET", "a", strings.Repeat("v", 4096)}); err != nil {
		t.Errorf("longest value: %v", err)
	}
}

// FuzzPrepare looks for a line that gets past the rules.
func FuzzPrepare(f *testing.F) {
	for _, line := range []string{"GET a", `SET a "b c" EX 900 NX`, "SET a b PX 1 PX 999999999", "EXPIRE a 9999", "DEL a b", "FLUSHALL", "INCR a"} {
		f.Add(line)
	}
	const prefix = "0123:"
	f.Fuzz(func(t *testing.T, line string) {
		args, err := split(line)
		if err != nil {
			return
		}
		out, err := prepare(prefix, args)
		if err != nil {
			return
		}
		keys, expires := out[1:], false
		switch out[0] {
		case "GET", "TTL", "DEL", "EXISTS":
		case "EXPIRE":
			keys = out[1:2]
			checkTTL(t, out[2], 600)
		case "SET":
			keys = out[1:2]
			if len(out[2]) > 4096 {
				t.Errorf("value of %d bytes", len(out[2]))
			}
			for i := 3; i < len(out); i++ {
				switch out[i] {
				case "NX", "XX":
				case "EX":
					i++
					checkTTL(t, out[i], 600)
					expires = true
				case "PX":
					i++
					checkTTL(t, out[i], 600_000)
					expires = true
				default:
					t.Errorf("unknown option in %q", out)
				}
			}
			if !expires {
				t.Errorf("no expiry in %q", out)
			}
		default:
			t.Errorf("command %q got through", out[0])
		}
		for _, key := range keys {
			if !strings.HasPrefix(key, prefix) || len(key) > len(prefix)+256 {
				t.Errorf("bad key %q", key)
			}
		}
	})
}

func checkTTL(t *testing.T, s string, most int64) {
	t.Helper()
	if n, err := strconv.ParseInt(s, 10, 64); err != nil || n > most {
		t.Errorf("expiry %q, want at most %d", s, most)
	}
}
