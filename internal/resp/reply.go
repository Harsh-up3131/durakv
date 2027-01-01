package resp

import (
	"strconv"
)

// Reply is one reply from a server. Kind is its first byte: '+' for a status,
// '-' for an error, ':' for a number and '$' for a value.
type Reply struct {
	Kind byte
	Text string // for every kind except numbers
	Int  int64
	Null bool // a missing value; Kind is '$'
}

// ReadReply reads one reply. It is the client's side of ReadCommand, with the
// same limit on values. Arrays are not supported.
func (r *Reader) ReadReply() (Reply, error) {
	first, err := r.br.Peek(1)
	if err != nil {
		return Reply{}, err
	}
	kind := first[0]
	switch kind {
	case '$':
		size, err := r.readLength('$', "bulk string")
		if err != nil {
			return Reply{}, midCommand(err)
		}
		if size == -1 {
			return Reply{Kind: kind, Null: true}, nil
		}
		if size < 0 || size > MaxArgBytes {
			return Reply{}, protocolErrorf("invalid bulk string length")
		}
		text, err := r.readBulk(size)
		if err != nil {
			return Reply{}, midCommand(err)
		}
		return Reply{Kind: kind, Text: text}, nil
	case '+', '-', ':':
		line, err := r.br.ReadSlice('\n') // at most the size of the buffer
		if err != nil {
			return Reply{}, midCommand(err)
		}
		if len(line) < 3 || line[len(line)-2] != '\r' {
			return Reply{}, protocolErrorf("invalid reply")
		}
		text := string(line[1 : len(line)-2])
		if kind != ':' {
			return Reply{Kind: kind, Text: text}, nil
		}
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return Reply{}, protocolErrorf("invalid number")
		}
		return Reply{Kind: kind, Int: n}, nil
	}
	return Reply{}, protocolErrorf("unexpected reply type %q", kind)
}
