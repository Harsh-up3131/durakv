package resp

import (
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
)

func TestReadReply(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	w.SimpleString("OK")
	w.Error("ERR no")
	w.Integer(math.MinInt64)
	w.Bulk("a\r\nb")
	w.Bulk("")
	w.Null()
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	all := buf.String()

	r := NewReader(strings.NewReader(all))
	for _, want := range []Reply{
		{Kind: '+', Text: "OK"},
		{Kind: '-', Text: "ERR no"},
		{Kind: ':', Int: math.MinInt64},
		{Kind: '$', Text: "a\r\nb"},
		{Kind: '$'},
		{Kind: '$', Null: true},
	} {
		if got, err := r.ReadReply(); err != nil || got != want {
			t.Errorf("got %+v, %v; want %+v", got, err, want)
		}
	}
	if _, err := r.ReadReply(); err != io.EOF {
		t.Errorf("at the end: got %v, want io.EOF", err)
	}
}

func TestReadReplyInvalid(t *testing.T) {
	for _, in := range []string{"*0\r\n", "hello\r\n", ":x\r\n", ":\r\n", "+OK\n", "$-2\r\n", "$1048577\r\n", "$1\r\nabc", "+" + strings.Repeat("x", 5000) + "\r\n"} {
		if got, err := NewReader(strings.NewReader(in)).ReadReply(); err == nil {
			t.Errorf("%.20q: got %+v, want an error", in, got)
		}
	}
	for _, in := range []string{"+OK", ":1\r", "$3\r\nab", "$3\r\nabc\r"} {
		if _, err := NewReader(strings.NewReader(in)).ReadReply(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%q: got %v, want io.ErrUnexpectedEOF", in, err)
		}
	}
}
