// Package aof defines the append-only file: the log that every change is
// written to, and that is replayed after a restart. It stores the results of
// commands and knows nothing about the commands themselves.
package aof

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

// header starts every log file: a name and a format version.
const header = "DURAKV\x01"

// Limits on one record. A length above them in a file can only be damage, so
// they must not be lower than what clients may store, or be lowered later.
const (
	MaxKeyBytes   = 64 << 10
	MaxValueBytes = 1 << 20
)

// Op is the kind of change. The numbers are stored in files, so they must not
// change.
type Op byte

const (
	OpSet    Op = 1 // store Value and ExpireAt under Key
	OpDel    Op = 2 // remove Key
	OpExpire Op = 3 // change only ExpireAt; 0 removes the expiry
)

// Record is one change.
type Record struct {
	Op       Op
	ExpireAt int64 // Unix time in milliseconds; 0 means no expiry
	Key      string
	Value    string // only for OpSet
}

// A stored record is a prefix, then a payload:
//
//	checksum 4 | payload length 4 || op 1 | expiry 8 | key length 4 | key | value
//
// Integers are little-endian. The checksum covers everything after itself.
const (
	checksumSize = 4
	prefixSize   = checksumSize + 4
	fixedSize    = 1 + 8 + 4 // the payload without key and value
	maxPayload   = fixedSize + MaxKeyBytes + MaxValueBytes
)

// CRC32C detects every error of up to 32 bits in a row, and most CPUs compute
// it in hardware.
var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// validate applies to records both before writing and after reading, so nothing
// can be written that would be rejected at the next start.
func (r Record) validate() error {
	switch {
	case r.Op != OpSet && r.Op != OpDel && r.Op != OpExpire:
		return fmt.Errorf("unknown operation %d", r.Op)
	case r.ExpireAt < 0:
		return errors.New("negative expiry time")
	case r.ExpireAt != 0 && r.Op == OpDel:
		return errors.New("delete with an expiry time")
	case r.Value != "" && r.Op != OpSet:
		return errors.New("value on a record that is not a set")
	case len(r.Key) > MaxKeyBytes:
		return fmt.Errorf("key of %d bytes is over the limit", len(r.Key))
	case len(r.Value) > MaxValueBytes:
		return fmt.Errorf("value of %d bytes is over the limit", len(r.Value))
	}
	return nil
}

// appendRecord adds the stored form of r to buf and returns the longer buffer.
// On error buf is returned unchanged.
func appendRecord(buf []byte, r Record) ([]byte, error) {
	if err := r.validate(); err != nil {
		return buf, fmt.Errorf("invalid log record: %w", err)
	}
	start := len(buf)
	buf = append(buf, 0, 0, 0, 0) // the checksum, filled in below
	buf = binary.LittleEndian.AppendUint32(buf, uint32(fixedSize+len(r.Key)+len(r.Value)))
	buf = append(buf, byte(r.Op))
	buf = binary.LittleEndian.AppendUint64(buf, uint64(r.ExpireAt))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Key)))
	buf = append(buf, r.Key...)
	buf = append(buf, r.Value...)
	sum := crc32.Checksum(buf[start+checksumSize:], castagnoli)
	binary.LittleEndian.PutUint32(buf[start:], sum)
	return buf, nil
}

// decodePayload is the reverse of the payload part of appendRecord. The payload
// must be at least fixedSize long.
func decodePayload(p []byte) (Record, error) {
	keyLen := binary.LittleEndian.Uint32(p[9:])
	rest := p[fixedSize:]
	if uint64(keyLen) > uint64(len(rest)) {
		return Record{}, errors.New("key is longer than its record")
	}
	r := Record{
		Op:       Op(p[0]),
		ExpireAt: int64(binary.LittleEndian.Uint64(p[1:])),
		Key:      string(rest[:keyLen]),
		Value:    string(rest[keyLen:]),
	}
	return r, r.validate()
}
