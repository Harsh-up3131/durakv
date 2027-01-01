package aof

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// sample has every operation, and keys and values that need care.
var sample = []Record{
	{Op: OpSet, Key: "name", Value: "Harsh"},
	{Op: OpSet, Key: "otp", Value: "1234", ExpireAt: 1767225600123},
	{Op: OpExpire, Key: "otp"},
	{Op: OpExpire, Key: "name", ExpireAt: 1767225600123},
	{Op: OpSet, Key: "", Value: ""},
	{Op: OpSet, Key: "\x00\r\n", Value: header + "\xff"},
	{Op: OpDel, Key: "name"},
}

// encode returns a log with records, and where each one ends. The first end is
// the end of the header.
func encode(t testing.TB, records ...Record) (log []byte, ends []int) {
	t.Helper()
	log = []byte(header)
	ends = []int{len(log)}
	for _, r := range records {
		var err error
		if log, err = appendRecord(log, r); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, len(log))
	}
	return log, ends
}

// readAll reads until an error. offset is the end of the last good record.
func readAll(r io.Reader) (records []Record, offset int64, err error) {
	rd, err := newReader(r)
	if err != nil {
		return nil, 0, err
	}
	for {
		rec, err := rd.next()
		if err != nil {
			return records, rd.offset, err
		}
		records = append(records, rec)
	}
}

// The expected bytes were made by a separate Python program that follows
// docs/04-storage.md. If this fails, existing logs can no longer be read, and
// the format version must change.
func TestStoredBytes(t *testing.T) {
	tests := []struct {
		record Record
		want   string
	}{
		{sample[0], "6ba672a516000000010000000000000000040000006e616d654861727368"},
		{sample[1], "31ab1c0414000000017ba8da769b010000030000006f747031323334"},
		{sample[6], "5fb2565411000000020000000000000000040000006e616d65"},
		{Record{Op: OpExpire, Key: "k", ExpireAt: 1767225600123}, "36ec9c680e000000037ba8da769b010000010000006b"},
	}
	for _, tt := range tests {
		got, err := appendRecord(nil, tt.record)
		if err != nil || hex.EncodeToString(got) != tt.want {
			t.Errorf("%+v\n got %x, %v\nwant %s", tt.record, got, err, tt.want)
		}
	}
	if header != "DURAKV\x01" {
		t.Errorf("header = %q", header)
	}
}

func TestReadBack(t *testing.T) {
	log, _ := encode(t, sample...)
	for name, r := range map[string]io.Reader{
		"whole":        bytes.NewReader(log),
		"byte by byte": iotest.OneByteReader(bytes.NewReader(log)),
	} {
		got, offset, err := readAll(r)
		if err != io.EOF || !slices.Equal(got, sample) || offset != int64(len(log)) {
			t.Errorf("%s: got %+v, offset %d, %v", name, got, offset, err)
		}
	}
}

// A crash can cut the file anywhere. Exactly the complete records must be
// read, and the rest must be recognised as a cut-off write.
func TestCutAtEveryByte(t *testing.T) {
	log, ends := encode(t, sample...)
	for cut := range len(log) + 1 {
		got, offset, err := readAll(bytes.NewReader(log[:cut]))
		if cut < len(header) {
			if err != errNoHeader {
				t.Errorf("cut at %d: err = %v, want errNoHeader", cut, err)
			}
			continue
		}
		complete := 0
		for complete+1 < len(ends) && ends[complete+1] <= cut {
			complete++
		}
		if !slices.Equal(got, sample[:complete]) || offset != int64(ends[complete]) {
			t.Errorf("cut at %d: got %d records, offset %d; want %d, %d", cut, len(got), offset, complete, ends[complete])
		}
		var damage *damageError
		switch {
		case cut == ends[complete]:
			if err != io.EOF {
				t.Errorf("cut at %d, between records: err = %v, want EOF", cut, err)
			}
		case !errors.As(err, &damage) || !damage.atEnd || damage.offset != offset:
			t.Errorf("cut at %d: err = %#v, want damage at the end", cut, err)
		}
	}
}

// Any flipped bit must be found, and the records before it still read.
func TestEveryFlippedBitIsDetected(t *testing.T) {
	log, ends := encode(t, sample...)
	for i := range len(log) * 8 {
		pos := i / 8
		bad := bytes.Clone(log)
		bad[pos] ^= 1 << (i % 8)
		got, _, err := readAll(bytes.NewReader(bad))
		if pos < len(header) {
			if err == nil || err == io.EOF || err == errNoHeader {
				t.Errorf("bit %d in header: err = %v", i, err)
			}
			continue
		}
		before := 0
		for ends[before+1] <= pos {
			before++
		}
		var damage *damageError
		if !errors.As(err, &damage) || damage.offset != int64(ends[before]) || !slices.Equal(got, sample[:before]) {
			t.Errorf("bit %d: got %d records, %v; want %d and damage at %d", i, len(got), err, before, ends[before])
		}
	}
}

// Only damage that a crash can explain may count as being at the end.
func TestDamageAtEnd(t *testing.T) {
	log, ends := encode(t, sample[:3]...)
	flip := func(pos int) []byte {
		bad := bytes.Clone(log)
		bad[pos] ^= 1
		return bad
	}
	length := func(n uint32) []byte {
		return binary.LittleEndian.AppendUint32(append(bytes.Clone(log), 0, 0, 0, 0), n)
	}
	tests := []struct {
		name  string
		log   []byte
		atEnd bool
	}{
		{"last record has a wrong checksum", flip(len(log) - 1), true},
		{"middle record has a wrong checksum", flip(ends[2] - 1), false},
		{"bad record followed by one byte", append(flip(len(log)-1), 0), false},
		{"length above the limit", length(maxPayload + 1), false},
		{"length below the minimum", length(fixedSize - 1), false},
		{"largest length, then nothing", length(maxPayload), true},
		// A power loss can leave zeros where data was not written yet.
		{"zeros", append(bytes.Clone(log), make([]byte, 100)...), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := readAll(bytes.NewReader(tt.log))
			var damage *damageError
			if !errors.As(err, &damage) || damage.atEnd != tt.atEnd {
				t.Errorf("err = %#v, want damage with atEnd %v", err, tt.atEnd)
			}
		})
	}
}

// frame adds a correct length and checksum to any payload.
func frame(payload []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(payload)))
	b = append(b, payload...)
	return append(binary.LittleEndian.AppendUint32(nil, crc32.Checksum(b, castagnoli)), b...)
}

func TestInvalidRecordWithRightChecksumIsNeverAtEnd(t *testing.T) {
	payload := func(op byte, expiry int64, keyLen uint32, rest string) []byte {
		p := binary.LittleEndian.AppendUint64([]byte{op}, uint64(expiry))
		return append(binary.LittleEndian.AppendUint32(p, keyLen), rest...)
	}
	for name, p := range map[string][]byte{
		"operation 0":       payload(0, 0, 1, "k"),
		"unknown operation": payload(4, 0, 1, "k"),
		"negative expiry":   payload(1, -1, 1, "kv"),
		"delete with time":  payload(2, 5, 1, "k"),
		"delete with value": payload(2, 0, 1, "kv"),
		"expire with value": payload(3, 5, 1, "kv"),
		"key too long":      payload(1, 0, 2, "k"),
		"huge key length":   payload(1, 0, 1<<32-1, "k"),
		"key over limit":    payload(1, 0, MaxKeyBytes+1, strings.Repeat("k", MaxKeyBytes+1)),
		"value over limit":  payload(1, 0, 0, strings.Repeat("v", MaxValueBytes+1)),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := readAll(bytes.NewReader(append([]byte(header), frame(p)...)))
			var damage *damageError
			if !errors.As(err, &damage) || damage.atEnd {
				t.Errorf("err = %#v, want damage that is not at the end", err)
			}
		})
	}
}

func TestAppendRejectsInvalidRecord(t *testing.T) {
	for _, r := range []Record{
		{Key: "k"},
		{Op: OpSet, ExpireAt: -1},
		{Op: OpDel, ExpireAt: 1},
		{Op: OpDel, Value: "v"},
		{Op: OpSet, Key: strings.Repeat("k", MaxKeyBytes+1)},
		{Op: OpSet, Value: strings.Repeat("v", MaxValueBytes+1)},
	} {
		got, err := appendRecord([]byte("before"), r)
		if err == nil || string(got) != "before" {
			t.Errorf("op %d: got %d bytes, %v; want an error and no change", r.Op, len(got), err)
		}
	}
}

func TestLargestRecord(t *testing.T) {
	want := Record{Op: OpSet, Key: strings.Repeat("k", MaxKeyBytes), Value: strings.Repeat("v", MaxValueBytes)}
	log, _ := encode(t, want)
	got, _, err := readAll(bytes.NewReader(log))
	if err != io.EOF || !slices.Equal(got, []Record{want}) {
		t.Errorf("got %d records, %v", len(got), err)
	}
}

func TestHeader(t *testing.T) {
	tests := []struct{ name, log, want string }{
		{"another file", "hello world", "not a DuraKV log"},
		{"another short file", "hi", "not a DuraKV log"},
		{"newer version", "DURAKV\x02", "version 2"},
	}
	for _, tt := range tests {
		_, _, err := readAll(strings.NewReader(tt.log))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

// A disk that fails to read is not a damaged log: nothing may be cut off.
func TestReadErrorIsNotDamage(t *testing.T) {
	broken := errors.New("broken")
	log, _ := encode(t, sample[0])
	for cut := range len(log) + 1 {
		_, _, err := readAll(io.MultiReader(bytes.NewReader(log[:cut]), iotest.ErrReader(broken)))
		if !errors.Is(err, broken) {
			t.Errorf("after %d bytes: err = %v, want %v", cut, err, broken)
		}
	}
	// The same while checking whether a bad record is the last one.
	log[len(log)-1] ^= 1
	_, _, err := readAll(io.MultiReader(bytes.NewReader(log), iotest.ErrReader(broken)))
	if !errors.Is(err, broken) {
		t.Errorf("after a bad record: err = %v, want %v", err, broken)
	}
}

// Any bytes must give records or an error, never a panic, and what is accepted
// must be exactly what we would have written. Random input almost never has a
// right checksum, so with framed set it is used as a payload instead.
func FuzzReader(f *testing.F) {
	log, _ := encode(f, sample...)
	f.Add(log[len(header):], false)
	f.Add(log[len(header)+prefixSize:len(header)+prefixSize+22], true)
	f.Add([]byte{}, true)
	f.Fuzz(func(t *testing.T, data []byte, framed bool) {
		if framed {
			data = frame(data)
		}
		in := append([]byte(header), data...)
		records, offset, err := readAll(bytes.NewReader(in))
		var damage *damageError
		if err != io.EOF && !errors.As(err, &damage) {
			t.Fatalf("unexpected error %v", err)
		}
		if out, _ := encode(t, records...); !bytes.Equal(out, in[:offset]) {
			t.Fatalf("read %x\nwrote %x", in[:offset], out)
		}
	})
}
