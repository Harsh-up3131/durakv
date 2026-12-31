package resp

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestWriter(t *testing.T) {
	tests := []struct {
		name  string
		write func(*Writer)
		want  string
	}{
		{"simple string", func(w *Writer) { w.SimpleString("OK") }, "+OK\r\n"},
		{"error", func(w *Writer) { w.Error("ERR unknown command") }, "-ERR unknown command\r\n"},
		{"integer", func(w *Writer) { w.Integer(1) }, ":1\r\n"},
		{"smallest integer", func(w *Writer) { w.Integer(math.MinInt64) }, ":-9223372036854775808\r\n"},
		{"bulk", func(w *Writer) { w.Bulk("Harsh") }, "$5\r\nHarsh\r\n"},
		{"empty bulk is not null", func(w *Writer) { w.Bulk("") }, "$0\r\n\r\n"},
		{"bulk length is in bytes", func(w *Writer) { w.Bulk("é\r\n") }, "$4\r\né\r\n\r\n"},
		{"null", func(w *Writer) { w.Null() }, "$-1\r\n"},
		{"empty array", func(w *Writer) { w.Array(0) }, "*0\r\n"},
		{"array", func(w *Writer) { w.Array(2); w.Integer(1); w.Null() }, "*2\r\n:1\r\n$-1\r\n"},
		{"line breaks can't forge a reply", func(w *Writer) { w.Error("ERR 'x\r\n+OK'") }, "-ERR 'x  +OK'\r\n"},
		{"same for simple strings", func(w *Writer) { w.SimpleString("a\r\n:1") }, "+a  :1\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sb strings.Builder
			w := NewWriter(&sb)
			tt.write(w)
			if sb.Len() != 0 {
				t.Errorf("sent %q before Flush", sb.String())
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if sb.String() != tt.want {
				t.Errorf("got %q, want %q", sb.String(), tt.want)
			}
		})
	}
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

func TestWriterReportsFailureOnFlush(t *testing.T) {
	broken := errors.New("broken")
	w := NewWriter(failingWriter{broken})
	w.Bulk(strings.Repeat("v", 1<<16)) // larger than the buffer, so it fails here
	w.SimpleString("OK")
	if err := w.Flush(); !errors.Is(err, broken) {
		t.Errorf("Flush = %v, want %v", err, broken)
	}
}
