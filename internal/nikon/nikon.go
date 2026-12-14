// Package nikon holds Nikon vendor extensions to PTP that this project uses.
//
// The pairing sequence follows what Nikon's own computer software does in the
// camera's "Connect to computer" Wi-Fi mode, as documented by the
// zf-capture-one-helper project (docs/RESEARCH.md and
// NikonWirelessPairingService.swift) and re-implemented here from that
// description.
package nikon

import (
	"fmt"
	"strings"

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
