// Package nikon holds Nikon vendor extensions to PTP that this project uses.
//
// The pairing sequence follows what Nikon's own computer software does in the
// camera's "Connect to computer" Wi-Fi mode, as documented by the
// zf-capture-one-helper project (docs/RESEARCH.md and
// NikonWirelessPairingService.swift) and re-implemented here from that
// description.
package nikon

import (
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Klinola/nivue/internal/ptp"
)

const (
	// OpPairingAuthStart asks the camera for the four-digit code it shows on
	// its pairing screen. The code is returned as the data phase.
	OpPairingAuthStart ptp.OpCode = 0x952B
	// OpPairingAuthSubmit tells the camera the user confirmed the code. Its
	// single parameter is the PTP OK code.
	OpPairingAuthSubmit ptp.OpCode = 0x935A
)

func init() {
	ptp.RegisterOpName(OpPairingAuthStart, "Nikon.PairingAuthStart")
	ptp.RegisterOpName(OpPairingAuthSubmit, "Nikon.PairingAuthSubmit")
}

// VendorExtensionID is the value Nikon reports in DeviceInfo.
const VendorExtensionID = 0x0000000A

// AuthCode asks the camera to start pairing and returns the code it displays.
// The session must already be open.
func AuthCode(t ptp.Transport) (string, []byte, error) {
	var b rawBuf
	if err := t.Do(OpPairingAuthStart, nil, &b); err != nil {
		return "", b, err
	}
	if len(b) < 4 {
		return "", b, fmt.Errorf("nikon: pairing returned %d bytes, want at least 4", len(b))
	}
	// Each of the last four bytes is one digit value.
	var sb strings.Builder
	for _, d := range b[len(b)-4:] {
		if d > 9 {
			return "", b, fmt.Errorf("nikon: unexpected auth code bytes % x", []byte(b))
		}
		sb.WriteByte('0' + d)
	}
	return sb.String(), b, nil
}

// ConfirmPairing completes pairing after the user matched the code.
func ConfirmPairing(t ptp.Transport) error {
	return t.Do(OpPairingAuthSubmit, []uint32{uint32(ptp.RespOK)}, nil)
}

type rawBuf []byte

func (b *rawBuf) Write(p []byte) (int, error) { *b = append(*b, p...); return len(p), nil }

// Object access operations. On the Z f in "Connect to computer" mode the
// standard GetObjectInfo, GetObject and GetPartialObject return AccessDenied,
// while these two succeed (firmware 3.01, verified 2026-12-14).
const (
	// OpGetObjectSize returns the object size as a 64-bit data phase.
	OpGetObjectSize ptp.OpCode = 0x9421
	// OpGetPartialObjectEx reads a byte range. Parameters: handle, offset
	// low, offset high, max size low, max size high.
	OpGetPartialObjectEx ptp.OpCode = 0x9431
)

func init() {
	ptp.RegisterOpName(OpGetObjectSize, "Nikon.GetObjectSize")
	ptp.RegisterOpName(OpGetPartialObjectEx, "Nikon.GetPartialObjectEx")
}

// ObjectSize returns the size of an object in bytes.
func ObjectSize(t ptp.Transport, handle uint32) (uint64, error) {
	var b rawBuf
	if err := t.Do(OpGetObjectSize, []uint32{handle}, &b); err != nil {
		return 0, err
	}
	if len(b) < 8 {
		return 0, fmt.Errorf("nikon: GetObjectSize returned %d bytes", len(b))
	}
	return binary.LittleEndian.Uint64(b), nil
}

// ReadRange streams up to n bytes of an object starting at offset to w.
func ReadRange(t ptp.Transport, handle uint32, offset, n uint64, w io.Writer) error {
	return t.Do(OpGetPartialObjectEx, []uint32{handle,
		uint32(offset), uint32(offset >> 32), uint32(n), uint32(n >> 32)}, w)
}

// ChunkSize is the default range size for ReadObject. Smaller requests keep
// a stalled transfer cheap to retry; 1 MiB is what airnef settled on for
// Nikon bodies over Wi-Fi.
const ChunkSize = 1 << 20

// ReadObject streams a whole object of the given size to w in chunks of
// the given size (0 means ChunkSize), starting at offset to resume a partial
// download. It returns the number of bytes written.
func ReadObject(t ptp.Transport, handle uint32, offset, size, chunk uint64, w io.Writer) (uint64, error) {
	if chunk == 0 {
		chunk = ChunkSize
	}
	cw := &countWriter{w: w}
	for offset+cw.n < size {
		want := min(chunk, size-offset-cw.n)
		before := cw.n
		if err := ReadRange(t, handle, offset+cw.n, want, cw); err != nil {
			return cw.n, err
		}
		if cw.n == before {
			return cw.n, fmt.Errorf("nikon: camera returned no data at offset %d", offset+cw.n)
		}
	}
	return cw.n, nil
}

type countWriter struct {
	w io.Writer
	n uint64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += uint64(n)
	return n, err
}

// OpGetObjectsMetaData lists the files on a storage with their capture
// times. Its parameter is a storage ID.
const OpGetObjectsMetaData ptp.OpCode = 0x9434

func init() { ptp.RegisterOpName(OpGetObjectsMetaData, "Nikon.GetObjectsMetaData") }

// ObjectMeta is one entry of GetObjectsMetaData.
type ObjectMeta struct {
	Handle   uint32
	Flags    uint32 // always 0 so far; meaning unknown
	Captured time.Time
}

// ObjectsMetaData returns every file on a storage with its capture time. The
// camera clock has no time zone, so times are in time.Local.
func ObjectsMetaData(t ptp.Transport, storage uint32) ([]ObjectMeta, error) {
	var b rawBuf
	if err := t.Do(OpGetObjectsMetaData, []uint32{storage}, &b); err != nil {
		return nil, err
	}
	return parseObjectsMetaData(b)
}

func parseObjectsMetaData(b []byte) ([]ObjectMeta, error) {
	const entry = 16
	if len(b) < 8 {
		return nil, fmt.Errorf("nikon: objects metadata too short (%d bytes)", len(b))
	}
	n := binary.LittleEndian.Uint32(b[4:])
	if uint64(len(b)-8) < uint64(n)*entry {
		return nil, fmt.Errorf("nikon: objects metadata has %d entries but %d bytes", n, len(b))
	}
	out := make([]ObjectMeta, n)
	for i := range out {
		e := b[8+entry*i:]
		out[i] = ObjectMeta{
			Handle: binary.LittleEndian.Uint32(e),
			Flags:  binary.LittleEndian.Uint32(e[4:]),
			Captured: time.Date(int(binary.LittleEndian.Uint16(e[14:])), time.Month(e[13]), int(e[12]),
				int(e[11]), int(e[10]), int(e[9]), 0, time.Local),
		}
	}
	return out, nil
}
