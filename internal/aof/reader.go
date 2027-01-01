package aof

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
)

// errNoHeader means the file ends inside the header, or is empty. This is what
// a crash while creating the log leaves behind, so it holds no data.
var errNoHeader = errors.New("log has no complete header")

// damageError reports a record that can't be trusted.
type damageError struct {
	offset int64 // where the damaged record starts
	reason string

	// atEnd is true if the damage looks like a write cut off by a crash: the
	// record is incomplete, or has a wrong checksum and nothing after it. Such
	// a tail can be removed. Any other damage may be hiding good records.
	atEnd bool
}

func (e *damageError) Error() string {
	return fmt.Sprintf("log is damaged at byte %d: %s", e.offset, e.reason)
}

// reader reads the records of a log in order.
type reader struct {
	br     *bufio.Reader
	offset int64 // end of the last good record
	buf    []byte
}

// newReader checks the header. The error is errNoHeader if the file ends too
// early, or another error if this is not a log that we can read.
func newReader(r io.Reader) (*reader, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	got := make([]byte, len(header))
	n, err := io.ReadFull(br, got)
	switch {
	case err == io.EOF || err == io.ErrUnexpectedEOF:
		if strings.HasPrefix(header, string(got[:n])) {
			return nil, errNoHeader
		}
		return nil, errors.New("not a DuraKV log")
	case err != nil:
		return nil, err
	}
	name, version := len(header)-1, got[len(header)-1]
	if string(got[:name]) != header[:name] {
		return nil, errors.New("not a DuraKV log")
	}
	if version != header[name] {
		return nil, fmt.Errorf("log has format version %d, but this program reads version %d", version, header[name])
	}
	return &reader{br: br, offset: int64(len(header))}, nil
}

// next returns the next record. The error is io.EOF after the last record, a
// *damageError if the record is damaged, or the error of the underlying reader.
// After an error, offset is the end of the last good record, and next must not
// be called again.
func (r *reader) next() (Record, error) {
	var prefix [prefixSize]byte
	if _, err := io.ReadFull(r.br, prefix[:]); err != nil {
		if err == io.ErrUnexpectedEOF {
			return Record{}, r.damage("incomplete record", true)
		}
		return Record{}, err // io.EOF here means a clean end
	}
	sum := binary.LittleEndian.Uint32(prefix[:])
	size := binary.LittleEndian.Uint32(prefix[checksumSize:])
	// Checked before the size is used to allocate memory or skip ahead.
	if size < fixedSize || size > maxPayload {
		return Record{}, r.damage(fmt.Sprintf("impossible record length %d", size), false)
	}

	if int(size) > cap(r.buf) {
		r.buf = make([]byte, size)
	}
	payload := r.buf[:size]
	if _, err := io.ReadFull(r.br, payload); err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return Record{}, r.damage("incomplete record", true)
		}
		return Record{}, err
	}
	got := crc32.Update(crc32.Checksum(prefix[checksumSize:], castagnoli), castagnoli, payload)
	if got != sum {
		_, err := r.br.Peek(1)
		if err != nil && err != io.EOF {
			return Record{}, err
		}
		return Record{}, r.damage("wrong checksum", err == io.EOF)
	}
	rec, err := decodePayload(payload)
	if err != nil {
		// The checksum is right, so this was written in full: by a bug or by
		// another version, not by a crash. It must not be removed silently.
		return Record{}, r.damage(err.Error(), false)
	}
	r.offset += int64(prefixSize) + int64(size)
	return rec, nil
}

func (r *reader) damage(reason string, atEnd bool) error {
	return &damageError{offset: r.offset, reason: reason, atEnd: atEnd}
}
