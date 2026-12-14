// Package mediatest builds small but structurally valid camera files for
// tests: a JPEG or NEF with EXIF capture time, body serial and a Nikon maker
// note carrying the shutter count.
package mediatest

import (
	"encoding/binary"
	"time"
)

type tag struct {
	id, typ uint16
	count   uint32
	value   []byte
}

func ascii(id uint16, s string) tag {
	v := append([]byte(s), 0)
	return tag{id, 2, uint32(len(v)), v}
}

func long(id uint16, v ...uint32) tag {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, x)
	}
	return tag{id, 4, uint32(len(v)), b}
}

type builder struct{ b []byte }

func newBuilder() *builder { return &builder{b: []byte{'I', 'I', 42, 0, 0, 0, 0, 0}} }

func (w *builder) ifd(tags []tag) uint32 {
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

func (w *builder) setFirst(off uint32) { binary.LittleEndian.PutUint32(w.b[4:], off) }

func makerNote(serial string, shutter uint32) []byte {
	mn := newBuilder()
	mn.setFirst(mn.ifd([]tag{ascii(0x001D, serial), long(0x00A7, shutter)}))
	return append([]byte("Nikon\x00\x02\x11\x00\x00"), mn.b...)
}

func exifTags(serial string, shutter uint32, t time.Time) []tag {
	note := makerNote(serial, shutter)
	return []tag{
		ascii(0x9003, t.Format("2006:01:02 15:04:05")),
		ascii(0x9010, t.Format("-07:00")),
		ascii(0x9011, t.Format("-07:00")),
		ascii(0xA431, serial),
		{0x927C, 7, uint32(len(note)), note},
	}
}

// JPEG returns a JPEG of roughly size bytes, as the camera writes it when
// shooting: modification time equal to capture time.
func JPEG(serial string, shutter uint32, t time.Time, size int) []byte {
	return DerivedJPEG(serial, shutter, t, t, size)
}

// DerivedJPEG returns a JPEG the camera made from an earlier shot (resize,
// trim, RAW processing): it keeps the shot's EXIF capture time and shutter
// count but records when it was written.
func DerivedJPEG(serial string, shutter uint32, captured, written time.Time, size int) []byte {
	w := newBuilder()
	exif := w.ifd(exifTags(serial, shutter, captured))
	w.setFirst(w.ifd([]tag{ascii(0x0110, "NIKON Z f"), ascii(0x0132, written.Format("2006:01:02 15:04:05")), long(0x8769, exif)}))
	app1 := append([]byte("Exif\x00\x00"), w.b...)
	b := []byte{0xFF, 0xD8, 0xFF, 0xE1}
	b = binary.BigEndian.AppendUint16(b, uint16(len(app1)+2))
	b = append(b, app1...)
	for i := 0; len(b) < size-2; i++ {
		b = append(b, byte(i%251)) // filler; never 0xFF 0xD9 at the end
	}
	return append(b, 0xFF, 0xD9)
}

// NEF returns a TIFF-structured raw file of roughly size bytes whose single
// strip runs to the end of the file.
func NEF(serial string, shutter uint32, t time.Time, size int) []byte {
	w := newBuilder()
	exif := w.ifd(exifTags(serial, shutter, t))
	first := w.ifd([]tag{ascii(0x0110, "NIKON Z f"), long(0x8769, exif), long(0x0111, 0), long(0x0117, 0)})
	w.setFirst(first)
	start := uint32(len(w.b))
	n := max(size-len(w.b), 16)
	for i := 0; i < n; i++ {
		w.b = append(w.b, byte(i*7))
	}
	// Entries are sorted by insertion: Model, ExifIFD, StripOffsets, StripByteCounts.
	binary.LittleEndian.PutUint32(w.b[first+2+12*2+8:], start)
	binary.LittleEndian.PutUint32(w.b[first+2+12*3+8:], uint32(n))
	return w.b
}
