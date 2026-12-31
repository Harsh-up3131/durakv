package resp

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

const ping = "*1\r\n$4\r\nPING\r\n"

// readAll reads commands until an error, which it also returns.
func readAll(r io.Reader) ([][]string, error) {
	rd := NewReader(r)
	var cmds [][]string
	for {
		args, err := rd.ReadCommand()
		if err != nil {
			return cmds, err
		}
		cmds = append(cmds, args)
	}
}

func equal(a, b [][]string) bool { return slices.EqualFunc(a, b, slices.Equal) }

func TestReadCommand(t *testing.T) {
	tests := []struct {
		name, input string
		want        [][]string
	}{
		{"no input", "", nil},
		{"one argument", ping, [][]string{{"PING"}}},
		{"two arguments", "*2\r\n$3\r\nGET\r\n$4\r\nname\r\n", [][]string{{"GET", "name"}}},
		{"empty argument", "*2\r\n$3\r\nGET\r\n$0\r\n\r\n", [][]string{{"GET", ""}}},
		{"any bytes", "*1\r\n$7\r\n\r\n$1\x00\xff*\r\n", [][]string{{"\r\n$1\x00\xff*"}}},
		{"pipelined", ping + "*1\r\n$1\r\nx\r\n" + ping, [][]string{{"PING"}, {"x"}, {"PING"}}},
		{"empty commands are skipped", "*0\r\n*-1\r\n" + ping + "*0\r\n", [][]string{{"PING"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// TCP may deliver the bytes in any pieces, down to one at a time.
			for name, r := range map[string]io.Reader{
				"whole":        strings.NewReader(tt.input),
				"byte by byte": iotest.OneByteReader(strings.NewReader(tt.input)),
			} {
				got, err := readAll(r)
				if err != io.EOF || !equal(got, tt.want) {
					t.Errorf("%s: got %q, %v; want %q, EOF", name, got, err, tt.want)
				}
			}
		})
	}
}

func TestReadCommandCutShort(t *testing.T) {
	const input = "*2\r\n$3\r\nGET\r\n$4\r\nname\r\n"
	for i := 1; i < len(input); i++ {
		got, err := readAll(strings.NewReader(input[:i]))
		if err != io.ErrUnexpectedEOF || got != nil {
			t.Errorf("%q: got %q, %v; want ErrUnexpectedEOF", input[:i], got, err)
		}
	}
}

func TestReadCommandReturnsReaderError(t *testing.T) {
	broken := errors.New("broken")
	for _, sent := range []string{"", "*1\r", "*1\r\n$4\r\nPI"} {
		r := io.MultiReader(strings.NewReader(sent), iotest.ErrReader(broken))
		if _, err := NewReader(r).ReadCommand(); !errors.Is(err, broken) {
			t.Errorf("after %q: err = %v, want %v", sent, err, broken)
		}
	}
}

func TestReadCommandRejectsBadInput(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"inline command", "PING\r\n", "expected '*', got 'P'"},
		{"argument is not a bulk string", "*1\r\n:4\r\n", "expected '$', got ':'"},
		{"no count", "*\r\n", "invalid array length"},
		{"count is not a number", "*x\r\n", "invalid array length"},
		{"count with plus", "*+1\r\n", "invalid array length"},
		{"count with leading zero", "*01\r\n", "invalid array length"},
		{"negative zero", "*-0\r\n", "invalid array length"},
		{"only a minus", "*-\r\n", "invalid array length"},
		{"count overflows", "*18446744073709551617\r\n", "invalid array length"},
		{"line ends without CR", "*1\n$4\nPING\n", "invalid array length"},
		{"endless line", "*" + strings.Repeat("1", 1<<20), "invalid array length"},
		{"null argument", "*1\r\n$-1\r\n", "invalid bulk string length"},
		{"size with leading zero", "*1\r\n$04\r\nPING\r\n", "invalid bulk string length"},
		{"longer than its length", "*1\r\n$4\r\nPINGxx", "longer than its length"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readAll(strings.NewReader(tt.input))
			var perr *ProtocolError
			if !errors.As(err, &perr) || !strings.Contains(err.Error(), tt.want) || got != nil {
				t.Errorf("got %q, %v; want ProtocolError with %q", got, err, tt.want)
			}
		})
	}
}

func bulk(size int) string {
	return fmt.Sprintf("$%d\r\n%s\r\n", size, strings.Repeat("v", size))
}

func TestReadCommandLimits(t *testing.T) {
	const mib = 1 << 20
	tests := []struct {
		name, input string
		wantErr     string // empty: accepted
	}{
		{"most arguments", "*1024\r\n" + strings.Repeat(bulk(1), 1024), ""},
		{"too many arguments", "*1025\r\n", "too many arguments"},
		{"largest argument", "*1\r\n" + bulk(mib), ""},
		{"argument too large", fmt.Sprintf("*1\r\n$%d\r\n", mib+1), "argument too large"},
		{"largest command", "*2\r\n" + bulk(mib) + bulk(mib), ""},
		{"command too large", "*3\r\n" + bulk(mib) + bulk(mib) + "$1\r\n", "command too large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewReader(strings.NewReader(tt.input)).ReadCommand()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("err = %v, want nil", err)
				}
				return
			}
			var perr *ProtocolError
			if !errors.As(err, &perr) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want ProtocolError with %q", err, tt.wantErr)
			}
		})
	}
}

// Claiming a large argument without sending it must not use much memory.
func TestReadCommandDoesNotTrustClaimedSize(t *testing.T) {
	const rounds = 100
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range rounds {
		NewReader(strings.NewReader("*1024\r\n$1048576\r\n")).ReadCommand()
	}
	runtime.ReadMemStats(&after)
	if perCall := (after.TotalAlloc - before.TotalAlloc) / rounds; perCall > 128<<10 {
		t.Errorf("allocated %d bytes for a claim of 1 MiB, want at most 128 KiB", perCall)
	}
}

// Any input must give commands within the limits or an error, never a panic,
// and the result must not depend on how the bytes are split up.
func FuzzReadCommand(f *testing.F) {
	for _, s := range []string{
		"", ping, ping + ping, "*0\r\n" + ping, "*-1\r\n", "*2\r\n$3\r\nGET\r\n$0\r\n\r\n",
		"PING\r\n", "*1\r\n$-1\r\n", "*1\r\n$4\r\nPINGxx", "*999999999\r\n", "*1\r\n$1048577\r\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		whole, err := readAll(strings.NewReader(string(input)))
		for _, args := range whole {
			total := 0
			for _, a := range args {
				total += len(a)
			}
			if len(args) == 0 || len(args) > MaxArgs || total > MaxCommandSize {
				t.Fatalf("command outside limits: %d arguments, %d bytes", len(args), total)
			}
		}
		split, splitErr := readAll(iotest.OneByteReader(strings.NewReader(string(input))))
		if !equal(whole, split) || err.Error() != splitErr.Error() {
			t.Fatalf("whole: %q, %v\nsplit: %q, %v", whole, err, split, splitErr)
		}
	})
}

// A command written with Writer must be read back unchanged.
func FuzzRoundTrip(f *testing.F) {
	f.Add("SET", "name", "Harsh")
	f.Add("", "\r\n", "$1\r\n\x00\xff")
	f.Fuzz(func(t *testing.T, a, b, c string) {
		want := []string{a, b, c}
		var sb strings.Builder
		w := NewWriter(&sb)
		w.Array(len(want))
		for _, s := range want {
			w.Bulk(s)
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		got, err := readAll(strings.NewReader(sb.String()))
		if err != io.EOF || !equal(got, [][]string{want}) {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	})
}
