package ptp

import (
	"encoding/binary"
	"testing"
	"time"
	"unicode/utf16"
)

type enc []byte

func (e enc) u16(v uint16) enc { return binary.LittleEndian.AppendUint16(e, v) }
func (e enc) u32(v uint32) enc { return binary.LittleEndian.AppendUint32(e, v) }
func (e enc) str(s string) enc {
	if s == "" {
		return append(e, 0)
	}
	u := append(utf16.Encode([]rune(s)), 0)
	e = append(e, byte(len(u)))
	for _, c := range u {
		e = e.u16(c)
	}
	return e
}

func TestParseObjectInfo(t *testing.T) {
	b := enc{}.u32(0x00010001).u16(0x3000).u16(0).u32(52_000_000).
		u16(uint16(FormatEXIFJPEG)).u32(9000).u32(160).u32(120).
		u32(6048).u32(4032).u32(0).u32(0x10).u16(0).u32(0).u32(0).
		str("DSC_0001.NEF").str("20261214T153012").str("").str("")
	o, err := ParseObjectInfo(b)
	if err != nil {
		t.Fatal(err)
	}
	if o.Filename != "DSC_0001.NEF" || o.CompressedSize != 52_000_000 || o.StorageID != 0x00010001 || o.ImagePixWidth != 6048 {
		t.Fatalf("got %+v", o)
	}
	ts, err := ParseTime(o.CaptureDate)
	if err != nil || !ts.Equal(time.Date(2026, 12, 14, 15, 30, 12, 0, time.Local)) {
		t.Fatalf("time = %v, %v", ts, err)
	}
}

func TestParseTruncated(t *testing.T) {
	if _, err := ParseObjectInfo([]byte{1, 2, 3}); err != ErrShort {
		t.Fatalf("err = %v", err)
	}
	// An array count larger than the remaining data must not allocate.
	b := enc{}.u32(0xFFFFFFF0)
	r := NewReader(b)
	if r.U32Array(); r.Err() != ErrShort {
		t.Fatal("expected ErrShort")
	}
}

func TestParseTimeZones(t *testing.T) {
	for in, want := range map[string]time.Time{
		"20261214T153012Z":     time.Date(2026, 12, 14, 15, 30, 12, 0, time.UTC),
		"20261214T153012.0Z":   time.Date(2026, 12, 14, 15, 30, 12, 0, time.UTC),
		"20261214T153012+0900": time.Date(2026, 12, 14, 6, 30, 12, 0, time.UTC),
	} {
		got, err := ParseTime(in)
		if err != nil || !got.Equal(want) {
			t.Errorf("%s: %v, %v", in, got, err)
		}
	}
}
