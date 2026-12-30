package object

import (
	"encoding/binary"
	"unicode/utf8"
)

// The encoding is canonical: every value has exactly one encoding, and
// decoding rejects anything else. Without that, one tree or changeset could
// have two IDs. Integers are varints in their shortest form, and strings are
// UTF-8 with a length in front.

const encodingVersion = 1

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func appendID(b []byte, id ID) []byte {
	b = append(b, id.alg)
	return append(b, id.sum[:]...)
}

// decoder reads an encoding. After the first error every read returns a zero
// value, so callers check err once per loop and once at the end.
type decoder struct {
	b   []byte
	err error
}

func (d *decoder) fail(format string, args ...any) {
	if d.err == nil {
		d.err = invalidf(format, args...)
	}
	d.b = nil
}

func (d *decoder) byte() byte {
	if len(d.b) == 0 {
		d.fail("truncated")
		return 0
	}
	v := d.b[0]
	d.b = d.b[1:]
	return v
}

func (d *decoder) uvarint() uint64 {
	v, n := binary.Uvarint(d.b)
	if n <= 0 || n != len(binary.AppendUvarint(nil, v)) {
		d.fail("malformed integer")
		return 0
	}
	d.b = d.b[n:]
	return v
}

func (d *decoder) varint() int64 {
	v, n := binary.Varint(d.b)
	if n <= 0 || n != len(binary.AppendVarint(nil, v)) {
		d.fail("malformed integer")
		return 0
	}
	d.b = d.b[n:]
	return v
}

// count reads the length of a list whose items each take at least minSize
// bytes. Checking it against what is left stops a short input from claiming a
// huge list.
func (d *decoder) count(minSize int) int {
	v := d.uvarint()
	if v > uint64(len(d.b)/minSize) {
		d.fail("truncated")
		return 0
	}
	return int(v)
}

func (d *decoder) string() string {
	n := d.count(1)
	s := string(d.b[:n])
	d.b = d.b[n:]
	if !utf8.ValidString(s) {
		d.fail("text is not UTF-8")
		return ""
	}
	return s
}

func (d *decoder) id() ID {
	if len(d.b) < idSize {
		d.fail("truncated")
		return ID{}
	}
	id := ID{alg: d.b[0]}
	copy(id.sum[:], d.b[1:idSize])
	d.b = d.b[idSize:]
	if id.alg != algSHA256 {
		d.fail("unknown hash algorithm %d", id.alg)
		return ID{}
	}
	return id
}

func (d *decoder) version() {
	if v := d.byte(); d.err == nil && v != encodingVersion {
		d.fail("unknown encoding version %d", v)
	}
}

func (d *decoder) end() {
	if len(d.b) != 0 {
		d.fail("%d unexpected bytes at the end", len(d.b))
	}
}
