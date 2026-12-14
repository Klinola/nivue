package media

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// tiffBuilder writes a little-endian TIFF with one IFD per call to ifd.
type tiffBuilder struct{ b []byte }

type tag struct {
	id, typ uint16
	count   uint32
	value   []byte // stored inline when <= 4 bytes, else appended
}

func ascii(id uint16, s string) tag {
	v := append([]byte(s), 0)
	return tag{id, 2, uint32(len(v)), v}
}

func long(id uint16, v uint32) tag {
	return tag{id, 4, 1, binary.LittleEndian.AppendUint32(nil, v)}
}

func undef(id uint16, v []byte) tag { return tag{id, 7, uint32(len(v)), v} }

// ifd appends an IFD at the current end and returns its offset. Large values
// are placed after it. Offsets are relative to the start of b.
func (w *tiffBuilder) ifd(tags []tag) uint32 {
	off := uint32(len(w.b))
	dataOff := off + 2 + 12*uint32(len(tags)) + 4
	var data []byte
	w.b = binary.LittleEndian.AppendUint16(w.b, uint16(len(tags)))
	for _, t := range tags {
		w.b = binary.LittleEndian.AppendUint16(w.b, t.id)
		w.b = binary.LittleEndian.AppendUint16(w.b, t.typ)
		w.b = binary.LittleEndian.AppendUint32(w.b, t.count)
		if len(t.value) <= 4 {
			var v [4]byte
			copy(v[:], t.value)
			w.b = append(w.b, v[:]...)
		} else {
			w.b = binary.LittleEndian.AppendUint32(w.b, dataOff+uint32(len(data)))
			data = append(data, t.value...)
		}
	}
	w.b = binary.LittleEndian.AppendUint32(w.b, 0)
	w.b = append(w.b, data...)
	return off
}

func newTIFFBuilder() *tiffBuilder {
	return &tiffBuilder{b: []byte{'I', 'I', 42, 0, 0, 0, 0, 0}}
}

func (w *tiffBuilder) setFirst(off uint32) { binary.LittleEndian.PutUint32(w.b[4:], off) }

// nikonNote builds a type-3 Nikon maker note with serial and shutter count.
func nikonNote(serial string, shutter uint32) []byte {
	mn := newTIFFBuilder()
	mn.setFirst(mn.ifd([]tag{ascii(0x001D, serial), long(0x00A7, shutter)}))
	return append([]byte("Nikon\x00\x02\x11\x00\x00"), mn.b...)
}

// exifTIFF returns a TIFF holding Model, an Exif IFD and a Nikon maker note.
func exifTIFF() []byte {
	w := newTIFFBuilder()
	exif := w.ifd([]tag{
		ascii(0x9003, "2026:12:14 20:09:56"),
		ascii(0x9011, "+08:00"),
		ascii(0x9291, "10"),
		ascii(0xA431, "1234567"),
		undef(0x927C, nikonNote("1234567", 444)),
	})
	w.setFirst(w.ifd([]tag{ascii(0x0110, "NIKON Z f"), long(0x8769, exif)}))
	return w.b
}

func TestIdentifyJPEG(t *testing.T) {
	tf := exifTIFF()
	app1 := append([]byte("Exif\x00\x00"), tf...)
	b := []byte{0xFF, 0xD8, 0xFF, 0xE1}
	b = binary.BigEndian.AppendUint16(b, uint16(len(app1)+2))
	b = append(b, app1...)
	b = append(b, 0xFF, 0xD9)

	id, err := Identify(b)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 14, 12, 9, 56, 100_000_000, time.UTC)
	if id.Kind != JPG || id.Model != "NIKON Z f" || id.Serial != "1234567" || id.Shutter != 444 || !id.Captured.Equal(want) {
		t.Fatalf("got %+v", id)
	}
	if k := id.Key(1000); k != "1234567-444-JPG" {
		t.Fatalf("key %s", k)
	}
}

func TestIdentifyNEFSerialFromMakerNote(t *testing.T) {
	w := newTIFFBuilder()
	exif := w.ifd([]tag{ascii(0x9003, "2026:12:14 20:09:56"), undef(0x927C, nikonNote("7654321", 9))})
	w.setFirst(w.ifd([]tag{long(0x8769, exif)}))
	id, err := Identify(w.b)
	if err != nil || id.Kind != NEF || id.Serial != "7654321" || id.Shutter != 9 {
		t.Fatalf("got %+v, %v", id, err)
	}
}

func TestIdentifyMovie(t *testing.T) {
	box := func(typ string, payload []byte) []byte {
		b := binary.BigEndian.AppendUint32(nil, uint32(8+len(payload)))
		return append(append(b, typ...), payload...)
	}
	created := time.Date(2026, 12, 7, 10, 59, 49, 0, time.UTC)
	secs := uint32(created.Sub(time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)) / time.Second)
	mvhd := binary.BigEndian.AppendUint32(make([]byte, 4), secs)
	b := append(box("ftyp", []byte("qt  \x00\x00\x00\x00")), box("moov", box("mvhd", mvhd))...)
	id, err := Identify(b)
	if err != nil || id.Kind != MOV || !id.Captured.Equal(created) {
		t.Fatalf("got %+v, %v", id, err)
	}
	if k := id.Key(5000); k != "-t1796641189-5000-MOV" {
		t.Fatalf("key %s", k)
	}

	path := filepath.Join(t.TempDir(), "a.mov")
	os.WriteFile(path, append(b, box("mdat", make([]byte, 100))...), 0o644)
	if err := Verify(path, MOV); err != nil {
		t.Fatal(err)
	}
	full, _ := os.ReadFile(path)
	os.WriteFile(path, full[:len(full)-10], 0o644)
	if err := Verify(path, MOV); err == nil {
		t.Fatal("truncated movie passed")
	}
}

func TestVerifyTIFF(t *testing.T) {
	w := newTIFFBuilder()
	first := w.ifd([]tag{long(0x0111, 0), long(0x0117, 0)}) // patched below
	w.setFirst(first)
	dataOff := uint32(len(w.b))
	w.b = append(w.b, make([]byte, 1000)...)
	// Patch StripOffsets/StripByteCounts values in place.
	binary.LittleEndian.PutUint32(w.b[first+2+8:], dataOff)
	binary.LittleEndian.PutUint32(w.b[first+2+12+8:], 1000)

	path := filepath.Join(t.TempDir(), "a.nef")
	os.WriteFile(path, w.b, 0o644)
	if err := Verify(path, NEF); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, w.b[:len(w.b)-1], 0o644)
	if err := Verify(path, NEF); err == nil {
		t.Fatal("truncated NEF passed")
	}
}

func TestVerifyJPEG(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jpg")
	os.WriteFile(path, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 2, 0xFF, 0xD9}, 0o644)
	if err := Verify(path, JPG); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 2, 0xFF}, 0o644)
	if err := Verify(path, JPG); err == nil {
		t.Fatal("truncated JPEG passed")
	}
}

func TestIdentifyTruncatedInputs(t *testing.T) {
	tf := exifTIFF()
	for n := 0; n < len(tf); n++ {
		Identify(tf[:n]) // must not panic
	}
}

func TestThumbnailFromJPEGIFD1(t *testing.T) {
	thumb := []byte{0xFF, 0xD8, 0xFF, 0xDB, 1, 2, 3, 0xFF, 0xD9}
	w := newTIFFBuilder()
	first := w.ifd([]tag{ascii(0x0110, "NIKON Z f")})
	w.setFirst(first)
	ifd1 := w.ifd([]tag{long(0x0201, 0), long(0x0202, uint32(len(thumb)))})
	binary.LittleEndian.PutUint32(w.b[first+2+12:], ifd1) // IFD0 → IFD1
	thumbOff := uint32(len(w.b))
	w.b = append(w.b, thumb...)
	binary.LittleEndian.PutUint32(w.b[ifd1+2+8:], thumbOff)

	app1 := append([]byte("Exif\x00\x00"), w.b...)
	b := []byte{0xFF, 0xD8, 0xFF, 0xE1}
	b = binary.BigEndian.AppendUint16(b, uint16(len(app1)+2))
	b = append(append(b, app1...), 0xFF, 0xD9)
	path := filepath.Join(t.TempDir(), "a.jpg")
	os.WriteFile(path, b, 0o644)

	got, err := Thumbnail(path)
	if err != nil || string(got) != string(thumb) {
		t.Fatalf("got % x, %v", got, err)
	}
	os.WriteFile(path, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 2, 0xFF, 0xD9}, 0o644)
	if _, err := Thumbnail(path); err == nil {
		t.Fatal("thumbnail from a JPEG without EXIF")
	}
}
