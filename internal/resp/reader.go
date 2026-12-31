// Package resp reads commands and writes replies in RESP2, the Redis protocol.
// It knows nothing about what the commands mean.
package resp

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

// Limits on one command. Lengths are checked before memory is allocated.
const (
	MaxArgs        = 1024
	MaxArgBytes    = 1 << 20 // the largest value; the smaller key limit is not checked here
	MaxCommandSize = 2 << 20 // all arguments together
)

// firstAlloc is the most memory allocated for an argument before any of its
// bytes have arrived.
const firstAlloc = 16 << 10

// ProtocolError means the input is not valid RESP or is over a limit. The
// connection must be closed, because the start of the next command is unknown.
type ProtocolError struct{ msg string }

func (e *ProtocolError) Error() string { return "Protocol error: " + e.msg }

func protocolErrorf(format string, args ...any) error {
	return &ProtocolError{fmt.Sprintf(format, args...)}
}

// Reader reads commands from a stream. It is not safe for concurrent use.
type Reader struct {
	br *bufio.Reader
}

// NewReader returns a Reader that reads from r.
func NewReader(r io.Reader) *Reader {
	return &Reader{br: bufio.NewReader(r)}
}

// ReadCommand reads the next command and returns its arguments; there is always
// at least one. It waits for more input if the command has not fully arrived,
// and leaves any following commands to be read by the next call.
//
// The error is io.EOF if the stream ends between commands,
// io.ErrUnexpectedEOF if it ends inside one, a *ProtocolError if the input is
// invalid, or the error of the underlying reader.
func (r *Reader) ReadCommand() ([]string, error) {
	n := 0
	for n <= 0 { // like Redis, skip empty commands
		if _, err := r.br.Peek(1); err != nil {
			return nil, err
		}
		var err error
		if n, err = r.readLength('*', "array"); err != nil {
			return nil, midCommand(err)
		}
	}
	if n > MaxArgs {
		return nil, protocolErrorf("too many arguments (limit %d)", MaxArgs)
	}

	var args []string // grown as arguments arrive, not from the claimed count
	total := 0
	for range n {
		size, err := r.readLength('$', "bulk string")
		if err != nil {
			return nil, midCommand(err)
		}
		if size < 0 {
			return nil, protocolErrorf("invalid bulk string length")
		}
		if size > MaxArgBytes {
			return nil, protocolErrorf("argument too large (limit %d bytes)", MaxArgBytes)
		}
		if total += size; total > MaxCommandSize {
			return nil, protocolErrorf("command too large (limit %d bytes)", MaxCommandSize)
		}
		arg, err := r.readBulk(size)
		if err != nil {
			return nil, midCommand(err)
		}
		args = append(args, arg)
	}
	return args, nil
}

// midCommand turns the end of the stream into io.ErrUnexpectedEOF.
func midCommand(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// readLength reads a line such as "*3\r\n" and returns the number.
func (r *Reader) readLength(prefix byte, kind string) (int, error) {
	first, err := r.br.Peek(1)
	if err != nil {
		return 0, err
	}
	if first[0] != prefix {
		return 0, protocolErrorf("expected %q, got %q", prefix, first[0])
	}
	// The line can't be longer than the buffer, so this never allocates.
	line, err := r.br.ReadSlice('\n')
	if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
		return 0, err
	}
	digits, ok := bytes.CutSuffix(line[1:], []byte("\r\n"))
	if !ok {
		return 0, protocolErrorf("invalid %s length", kind)
	}
	n, ok := parseLength(digits)
	if !ok {
		return 0, protocolErrorf("invalid %s length", kind)
	}
	return n, nil
}

// parseLength parses a decimal number of at most 9 digits, which fits in an int
// on every platform. Like Redis, it rejects "+1", "01" and "-0".
func parseLength(b []byte) (int, bool) {
	digits, negative := bytes.CutPrefix(b, []byte("-"))
	if len(digits) == 0 || len(digits) > 9 {
		return 0, false
	}
	if digits[0] == '0' && len(b) > 1 {
		return 0, false
	}
	n := 0
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	if negative {
		n = -n
	}
	return n, true
}

// readBulk reads size bytes and the "\r\n" after them.
func (r *Reader) readBulk(size int) (string, error) {
	// The buffer grows as data arrives, so claiming a large size costs the
	// sender as much as it costs us.
	var buf bytes.Buffer
	buf.Grow(min(size, firstAlloc))
	if _, err := io.CopyN(&buf, r.br, int64(size)); err != nil {
		return "", err
	}
	var end [2]byte
	if _, err := io.ReadFull(r.br, end[:]); err != nil {
		return "", err
	}
	if end != [2]byte{'\r', '\n'} {
		return "", protocolErrorf("bulk string is longer than its length")
	}
	return buf.String(), nil
}
