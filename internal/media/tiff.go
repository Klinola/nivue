package media

import (
	"encoding/binary"
	"errors"
	"strings"
)

// tiff reads TIFF structures from a byte slice that may be a truncated
// prefix of the file. Offsets are relative to base, the start of the TIFF
// header inside b.
type tiff struct {
	b    []byte
	base int
	bo   binary.ByteOrder
}

var errNotTIFF = errors.New("media: not a TIFF structure")

func newTIFF(b []byte, base int) (*tiff, uint32, error) {
	if base < 0 || len(b) < base+8 {
		return nil, 0, errNotTIFF
	}
	var bo binary.ByteOrder
	switch string(b[base : base+2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return nil, 0, errNotTIFF
	}
	if bo.Uint16(b[base+2:]) != 42 {
		return nil, 0, errNotTIFF
	}
	return &tiff{b: b, base: base, bo: bo}, bo.Uint32(b[base+4:]), nil
}

type entry struct {
	tag, typ uint16
	count    uint32
	raw      [4]byte // value or offset field
}

var typeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 6: 1, 7: 1, 8: 2, 9: 4, 10: 8, 11: 4, 12: 8, 13: 4}

// ifd returns the entries of the IFD at off and the offset of the next IFD.
// ok is false when the IFD lies outside the available bytes.
func (t *tiff) ifd(off uint32) (map[uint16]entry, uint32, bool) {
	p := t.base + int(off)
	if off == 0 || p+2 > len(t.b) {
		return nil, 0, false
	}
	n := int(t.bo.Uint16(t.b[p:]))
	if p+2+12*n+4 > len(t.b) {
		return nil, 0, false
	}
	m := make(map[uint16]entry, n)
	for i := 0; i < n; i++ {
		e := t.b[p+2+12*i:]
		var en entry
		en.tag = t.bo.Uint16(e)
		en.typ = t.bo.Uint16(e[2:])
		en.count = t.bo.Uint32(e[4:])
		copy(en.raw[:], e[8:12])
		m[en.tag] = en
	}
	return m, t.bo.Uint32(t.b[p+2+12*n:]), true
}

// data returns the bytes of an entry's value, or nil if out of range.
func (t *tiff) data(e entry) []byte {
	sz, ok := typeSize[e.typ]
	if !ok {
		return nil
	}
	n := uint64(sz) * uint64(e.count)
	if n <= 4 {
		return e.raw[:n]
	}
	off := uint64(t.base) + uint64(t.bo.Uint32(e.raw[:]))
	if off+n > uint64(len(t.b)) {
		return nil
	}
	return t.b[off : off+n]
}

func (t *tiff) str(m map[uint16]entry, tag uint16) string {
	e, ok := m[tag]
	if !ok || e.typ != 2 {
		return ""
	}
	s := string(t.data(e))
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// uints returns SHORT or LONG values of a tag.
func (t *tiff) uints(m map[uint16]entry, tag uint16) []uint32 {
	e, ok := m[tag]
	if !ok {
		return nil
	}
	d := t.data(e)
	if d == nil {
		return nil
	}
	var out []uint32
	switch e.typ {
	case 3:
		for i := 0; i+2 <= len(d); i += 2 {
			out = append(out, uint32(t.bo.Uint16(d[i:])))
		}
	case 4, 13:
		for i := 0; i+4 <= len(d); i += 4 {
			out = append(out, t.bo.Uint32(d[i:]))
		}
	}
	return out
}

func (t *tiff) uint(m map[uint16]entry, tag uint16) (uint32, bool) {
	v := t.uints(m, tag)
	if len(v) == 0 {
		return 0, false
	}
	return v[0], true
}

// prefix is like data but returns whatever part of the value is available,
// for large values such as maker notes whose start is all that is needed.
func (t *tiff) prefix(e entry) []byte {
	sz, ok := typeSize[e.typ]
	if !ok {
		return nil
	}
	n := uint64(sz) * uint64(e.count)
	if n <= 4 {
		return e.raw[:n]
	}
	off := uint64(t.base) + uint64(t.bo.Uint32(e.raw[:]))
	if off >= uint64(len(t.b)) {
		return nil
	}
	return t.b[off:min(off+n, uint64(len(t.b)))]
}
