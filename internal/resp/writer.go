package resp

import (
	"bufio"
	"io"
	"strconv"
	"strings"
)

// Writer writes replies to a stream. Replies are buffered until Flush, so the
// replies to several pipelined commands can be sent together. It is not safe
// for concurrent use.
//
// The write methods return nothing: after a failed write the rest do nothing,
// and Flush returns the error.
type Writer struct {
	bw *bufio.Writer
}

// NewWriter returns a Writer that writes to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{bw: bufio.NewWriter(w)}
}

// oneLine replaces line breaks, which would end a one-line reply early and let
// text from a client pass as a separate reply.
var oneLine = strings.NewReplacer("\r", " ", "\n", " ")

// SimpleString writes a short status such as "OK". Use Bulk for stored data.
func (w *Writer) SimpleString(s string) {
	w.line('+', oneLine.Replace(s))
}

// Error writes an error. By convention msg starts with a code, such as "ERR".
func (w *Writer) Error(msg string) {
	w.line('-', oneLine.Replace(msg))
}

// Integer writes a number.
func (w *Writer) Integer(n int64) {
	w.line(':', strconv.FormatInt(n, 10))
}

// Bulk writes a string that may hold any bytes.
func (w *Writer) Bulk(s string) {
	w.line('$', strconv.Itoa(len(s)))
	w.bw.WriteString(s)
	w.bw.WriteString("\r\n")
}

// Null writes the reply for a missing value.
func (w *Writer) Null() {
	w.line('$', "-1")
}

// Array starts an array of n replies. The caller writes the n replies next.
func (w *Writer) Array(n int) {
	w.line('*', strconv.Itoa(n))
}

// Flush sends everything written so far. It returns the first error from any
// write since the Writer was created.
func (w *Writer) Flush() error {
	return w.bw.Flush()
}

func (w *Writer) line(prefix byte, s string) {
	w.bw.WriteByte(prefix)
	w.bw.WriteString(s)
	w.bw.WriteString("\r\n")
}
