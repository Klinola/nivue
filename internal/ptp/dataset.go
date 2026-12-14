package ptp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
)

// ErrShort is returned when a dataset ends before all fields were read.
var ErrShort = errors.New("ptp: dataset truncated")

// Reader decodes little-endian PTP datasets. The first error sticks; check
// Err once after reading all fields.
type Reader struct {
	b   []byte
	err error
}

func NewReader(b []byte) *Reader { return &Reader{b: b} }

func (r *Reader) Err() error { return r.err }

func (r *Reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if len(r.b) < n {
		r.err = ErrShort
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *Reader) U8() uint8 {
	if v := r.take(1); v != nil {
		return v[0]
	}
	return 0
}

func (r *Reader) U16() uint16 {
	if v := r.take(2); v != nil {
		return binary.LittleEndian.Uint16(v)
	}
	return 0
}

func (r *Reader) U32() uint32 {
	if v := r.take(4); v != nil {
		return binary.LittleEndian.Uint32(v)
	}
	return 0
}

func (r *Reader) U64() uint64 {
	if v := r.take(8); v != nil {
		return binary.LittleEndian.Uint64(v)
	}
	return 0
}

// String reads a PTP string: a uint8 count of UTF-16 code units (including
// the terminating NUL), followed by the code units.
func (r *Reader) String() string {
	n := int(r.U8())
	if n == 0 {
		return ""
	}
	raw := r.take(2 * n)
	if raw == nil {
		return ""
	}
	u := make([]uint16, n)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return strings.TrimRight(string(utf16.Decode(u)), "\x00")
}

func (r *Reader) U16Array() []uint16 {
	n := r.U32()
	if r.err != nil || uint64(n)*2 > uint64(len(r.b)) {
		r.err = ErrShort
		return nil
	}
	a := make([]uint16, n)
	for i := range a {
		a[i] = r.U16()
	}
	return a
}

func (r *Reader) U32Array() []uint32 {
	n := r.U32()
	if r.err != nil || uint64(n)*4 > uint64(len(r.b)) {
		r.err = ErrShort
		return nil
	}
	a := make([]uint32, n)
	for i := range a {
		a[i] = r.U32()
	}
	return a
}

// DeviceInfo is the GetDeviceInfo dataset.
type DeviceInfo struct {
	StandardVersion     uint16
	VendorExtensionID   uint32
	VendorExtensionVer  uint16
	VendorExtensionDesc string
	FunctionalMode      uint16
	Operations          []uint16
	Events              []uint16
	DeviceProps         []uint16
	CaptureFormats      []uint16
	ImageFormats        []uint16
	Manufacturer        string
	Model               string
	DeviceVersion       string
	SerialNumber        string
}

func (d *DeviceInfo) Supports(op OpCode) bool {
	for _, o := range d.Operations {
		if OpCode(o) == op {
			return true
		}
	}
	return false
}

func ParseDeviceInfo(b []byte) (*DeviceInfo, error) {
	r := NewReader(b)
	d := &DeviceInfo{
		StandardVersion:     r.U16(),
		VendorExtensionID:   r.U32(),
		VendorExtensionVer:  r.U16(),
		VendorExtensionDesc: r.String(),
		FunctionalMode:      r.U16(),
		Operations:          r.U16Array(),
		Events:              r.U16Array(),
		DeviceProps:         r.U16Array(),
		CaptureFormats:      r.U16Array(),
		ImageFormats:        r.U16Array(),
		Manufacturer:        r.String(),
		Model:               r.String(),
		DeviceVersion:       r.String(),
		SerialNumber:        r.String(),
	}
	return d, r.Err()
}

// StorageInfo is the GetStorageInfo dataset.
type StorageInfo struct {
	StorageType        uint16
	FilesystemType     uint16
	AccessCapability   uint16
	MaxCapacity        uint64
	FreeSpaceInBytes   uint64
	FreeSpaceInImages  uint32
	StorageDescription string
	VolumeLabel        string
}

func ParseStorageInfo(b []byte) (*StorageInfo, error) {
	r := NewReader(b)
	s := &StorageInfo{
		StorageType:        r.U16(),
		FilesystemType:     r.U16(),
		AccessCapability:   r.U16(),
		MaxCapacity:        r.U64(),
		FreeSpaceInBytes:   r.U64(),
		FreeSpaceInImages:  r.U32(),
		StorageDescription: r.String(),
		VolumeLabel:        r.String(),
	}
	return s, r.Err()
}

// ObjectInfo is the GetObjectInfo dataset.
type ObjectInfo struct {
	StorageID           uint32
	Format              ObjectFormat
	ProtectionStatus    uint16
	CompressedSize      uint32 // 0xFFFFFFFF when the object is 4 GiB or larger
	ThumbFormat         ObjectFormat
	ThumbCompressedSize uint32
	ThumbPixWidth       uint32
	ThumbPixHeight      uint32
	ImagePixWidth       uint32
	ImagePixHeight      uint32
	ImageBitDepth       uint32
	ParentObject        uint32
	AssociationType     uint16
	AssociationDesc     uint32
	SequenceNumber      uint32
	Filename            string
	CaptureDate         string // raw PTP datetime string, see ParseTime
	ModificationDate    string
	Keywords            string
}

func ParseObjectInfo(b []byte) (*ObjectInfo, error) {
	r := NewReader(b)
	o := &ObjectInfo{
		StorageID:           r.U32(),
		Format:              ObjectFormat(r.U16()),
		ProtectionStatus:    r.U16(),
		CompressedSize:      r.U32(),
		ThumbFormat:         ObjectFormat(r.U16()),
		ThumbCompressedSize: r.U32(),
		ThumbPixWidth:       r.U32(),
		ThumbPixHeight:      r.U32(),
		ImagePixWidth:       r.U32(),
		ImagePixHeight:      r.U32(),
		ImageBitDepth:       r.U32(),
		ParentObject:        r.U32(),
		AssociationType:     r.U16(),
		AssociationDesc:     r.U32(),
		SequenceNumber:      r.U32(),
		Filename:            r.String(),
		CaptureDate:         r.String(),
		ModificationDate:    r.String(),
		Keywords:            r.String(),
	}
	return o, r.Err()
}

// ParseTime parses a PTP datetime ("YYYYMMDDThhmmss[.s][Z|±hhmm]"). Cameras
// usually omit the zone; such values are returned in time.Local because that
// is how the camera clock is normally set.
func ParseTime(s string) (time.Time, error) {
	if len(s) < 15 {
		return time.Time{}, fmt.Errorf("ptp: bad datetime %q", s)
	}
	base, rest := s[:15], s[15:]
	if i := strings.IndexByte(rest, '.'); i == 0 {
		j := 1
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		rest = rest[j:]
	}
	switch {
	case rest == "":
		return time.ParseInLocation("20060102T150405", base, time.Local)
	case rest == "Z":
		return time.ParseInLocation("20060102T150405", base, time.UTC)
	default:
		return time.Parse("20060102T150405-0700", base+rest)
	}
}
