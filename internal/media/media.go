// Package media identifies camera files from their leading bytes and checks
// downloaded files for completeness.
package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// HeaderSize is how many leading bytes Identify needs. Nikon NEF and JPEG
// files keep EXIF and the maker note well inside it.
const HeaderSize = 128 << 10

// Kind is a file type, also used as the file extension.
type Kind string

const (
	NEF     Kind = "NEF"
	JPG     Kind = "JPG"
	HIF     Kind = "HIF"
	MOV     Kind = "MOV"
	MP4     Kind = "MP4"
	Unknown Kind = ""
)

// Sniff returns the kind of a file from its first bytes.
func Sniff(b []byte) Kind {
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return JPG
	case len(b) >= 4 && (string(b[:4]) == "II*\x00" || string(b[:4]) == "MM\x00*"):
		return NEF
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		switch string(b[8:12]) {
		case "heic", "heix", "mif1", "msf1", "hevc":
			return HIF
		case "qt  ":
			return MOV
		}
		return MP4
	}
	return Unknown
}

// Identity is what a file says about the capture it belongs to.
type Identity struct {
	Kind     Kind
	Model    string
	Serial   string    // camera body serial number
	Shutter  uint32    // shutter count; 0 when unknown (movies)
	Captured time.Time // zero when unknown
	// Modified is set when the file was written later than the capture,
	// which marks a copy the camera derived from a shot (resize, trim, RAW
	// processing). Such files share the shot's shutter count and capture
	// time, so this is what tells them apart.
	Modified time.Time
}

// Derived reports whether the file is an in-camera derivative of a shot.
func (id Identity) Derived() bool { return !id.Modified.IsZero() }

// Key identifies an asset independently of file names, folders, cards and
// object handles. Photos use body serial and shutter count; movies, which
// carry no shutter count, use capture time and size.
func (id Identity) Key(size uint64) string {
	if id.Shutter != 0 && id.Serial != "" {
		k := fmt.Sprintf("%s-%d-%s", id.Serial, id.Shutter, id.Kind)
		if id.Derived() {
			k += "-e" + id.Modified.UTC().Format("20060102T150405.00")
		}
		return k
	}
	return fmt.Sprintf("%s-t%d-%d-%s", id.Serial, id.Captured.Unix(), size, id.Kind)
}

// Identify reads the identity from a file's first bytes (see HeaderSize).
// Fields that cannot be found are left zero; an error means the kind is not
// recognised at all.
func Identify(head []byte) (Identity, error) {
	id := Identity{Kind: Sniff(head)}
	switch id.Kind {
	case NEF:
		exifFromTIFF(head, 0, &id)
	case JPG:
		if base := jpegExifBase(head); base > 0 {
			exifFromTIFF(head, base, &id)
		}
	case MOV, MP4, HIF:
		id.Captured = bmffCreated(head)
	default:
		return id, errors.New("media: unrecognised file type")
	}
	return id, nil
}

// jpegExifBase returns the offset of the TIFF header inside the APP1 Exif
// segment, or -1.
func jpegExifBase(b []byte) int {
	p := 2
	for p+4 <= len(b) && b[p] == 0xFF {
		marker := b[p+1]
		if marker == 0xDA || marker == 0xD9 { // start of scan / end
			return -1
		}
		n := int(binary.BigEndian.Uint16(b[p+2:]))
		if marker == 0xE1 && p+4+6 <= len(b) && string(b[p+4:p+10]) == "Exif\x00\x00" {
			return p + 10
		}
		p += 2 + n
	}
	return -1
}

const (
	tagModel       = 0x0110
	tagDateTime    = 0x0132
	tagExifIFD     = 0x8769
	tagDateTimeOrg = 0x9003
	tagOffset      = 0x9010
	tagOffsetOrg   = 0x9011
	tagSubSec      = 0x9290
	tagSubSecOrg   = 0x9291
	tagMakerNote   = 0x927C
	tagBodySerial  = 0xA431

	nikonSerial  = 0x001D
	nikonShutter = 0x00A7
)

func exifFromTIFF(b []byte, base int, id *Identity) {
	t, first, err := newTIFF(b, base)
	if err != nil {
		return
	}
	ifd0, _, ok := t.ifd(first)
	if !ok {
		return
	}
	id.Model = t.str(ifd0, tagModel)
	exifOff, ok := t.uint(ifd0, tagExifIFD)
	if !ok {
		return
	}
	exif, _, ok := t.ifd(exifOff)
	if !ok {
		return
	}
	id.Serial = t.str(exif, tagBodySerial)
	id.Captured = exifTime(t.str(exif, tagDateTimeOrg), t.str(exif, tagSubSecOrg), t.str(exif, tagOffsetOrg))
	modified := exifTime(t.str(ifd0, tagDateTime), t.str(exif, tagSubSec), t.str(exif, tagOffset))
	if !modified.IsZero() && !id.Captured.IsZero() && !modified.Equal(id.Captured) {
		id.Modified = modified
	}
	if mn, ok := exif[tagMakerNote]; ok {
		nikonMakerNote(t.prefix(mn), id)
	}
}

// nikonMakerNote reads a type-3 Nikon maker note: "Nikon\0", a 4-byte
// version, then a TIFF header that its offsets are relative to.
func nikonMakerNote(b []byte, id *Identity) {
	if len(b) < 18 || !bytes.HasPrefix(b, []byte("Nikon\x00")) {
		return
	}
	t, first, err := newTIFF(b, 10)
	if err != nil {
		return
	}
	m, _, ok := t.ifd(first)
	if !ok {
		return
	}
	if v, ok := t.uint(m, nikonShutter); ok {
		id.Shutter = v
	}
	if id.Serial == "" {
		id.Serial = t.str(m, nikonSerial)
	}
}

// exifTime combines DateTimeOriginal, SubSecTimeOriginal and
// OffsetTimeOriginal. Without an offset the time is taken as local.
func exifTime(dt, subsec, offset string) time.Time {
	loc := time.Local
	if len(offset) == 6 && (offset[0] == '+' || offset[0] == '-') {
		h, err1 := strconv.Atoi(offset[1:3])
		m, err2 := strconv.Atoi(offset[4:6])
		if err1 == nil && err2 == nil {
			sec := h*3600 + m*60
			if offset[0] == '-' {
				sec = -sec
			}
			loc = time.FixedZone(offset, sec)
		}
	}
	t, err := time.ParseInLocation("2006:01:02 15:04:05", dt, loc)
	if err != nil {
		return time.Time{}
	}
	if subsec = strings.TrimSpace(subsec); subsec != "" {
		if f, err := strconv.ParseFloat("0."+subsec, 64); err == nil {
			t = t.Add(time.Duration(f * float64(time.Second)))
		}
	}
	return t
}

// bmffCreated returns the creation time from moov/mvhd when it lies within
// b. QuickTime times count seconds from 1904-01-01 UTC.
func bmffCreated(b []byte) time.Time {
	moov := findBox(b, "moov")
	if moov == nil {
		return time.Time{}
	}
	mvhd := findBox(moov, "mvhd")
	var secs uint64
	switch {
	case len(mvhd) >= 12 && mvhd[0] == 1:
		secs = binary.BigEndian.Uint64(mvhd[4:])
	case len(mvhd) >= 8 && mvhd[0] == 0:
		secs = uint64(binary.BigEndian.Uint32(mvhd[4:]))
	}
	if secs == 0 {
		return time.Time{}
	}
	epoch := time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	return epoch.Add(time.Duration(secs) * time.Second)
}

// findBox returns the payload of the first top-level box of the given type
// in b, truncated to what b holds.
func findBox(b []byte, typ string) []byte {
	for p := 0; p+8 <= len(b); {
		size := uint64(binary.BigEndian.Uint32(b[p:]))
		hdr := uint64(8)
		if size == 1 {
			if p+16 > len(b) {
				return nil
			}
			size = binary.BigEndian.Uint64(b[p+8:])
			hdr = 16
		} else if size == 0 {
			size = uint64(len(b) - p)
		}
		if size < hdr {
			return nil
		}
		if string(b[p+4:p+8]) == typ {
			end := min(uint64(p)+size, uint64(len(b)))
			return b[uint64(p)+hdr : end]
		}
		p += int(min(size, uint64(len(b))))
	}
	return nil
}
