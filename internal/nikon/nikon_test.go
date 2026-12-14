package nikon

import (
	"encoding/binary"
	"testing"
	"time"
)

// metaEntry encodes one GetObjectsMetaData entry in the layout the Z f uses.
func metaEntry(handle uint32, t time.Time) []byte {
	b := binary.LittleEndian.AppendUint32(nil, handle)
	b = binary.LittleEndian.AppendUint32(b, 0) // flags
	b = append(b, 0, byte(t.Second()), byte(t.Minute()), byte(t.Hour()), byte(t.Day()), byte(t.Month()))
	return binary.LittleEndian.AppendUint16(b, uint16(t.Year()))
}

func TestParseObjectsMetaData(t *testing.T) {
	t1 := time.Date(2024, 3, 1, 10, 20, 30, 0, time.Local)
	t2 := time.Date(2024, 3, 2, 8, 5, 9, 0, time.Local)
	b := binary.LittleEndian.AppendUint32(nil, 100)
	b = binary.LittleEndian.AppendUint32(b, 3)
	b = append(b, metaEntry(0x09010001, t1)...)
	b = append(b, metaEntry(0x29010001, t1)...)
	b = append(b, metaEntry(0x29010002, t2)...)

	m, err := parseObjectsMetaData(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 3 || m[0].Handle != 0x09010001 || m[2].Handle != 0x29010002 {
		t.Fatalf("got %+v", m)
	}
	if !m[0].Captured.Equal(t1) || !m[2].Captured.Equal(t2) {
		t.Fatalf("captured %v, %v", m[0].Captured, m[2].Captured)
	}
	if _, err := parseObjectsMetaData(b[:30]); err == nil {
		t.Fatal("truncated input accepted")
	}
}
