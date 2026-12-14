// Package ptpip implements the PTP/IP transport (CIPA DC-005): two TCP
// connections to the responder, one carrying commands and data, the other
// carrying events.
package ptpip

import (
	"encoding/binary"
	"fmt"
	"io"
	"unicode/utf16"
)

// DefaultPort is the IANA-registered PTP/IP port.
const DefaultPort = 15740

type packetType uint32

const (
	pktInitCommandRequest packetType = 1
	pktInitCommandAck     packetType = 2
	pktInitEventRequest   packetType = 3
	pktInitEventAck       packetType = 4
	pktInitFail           packetType = 5
	pktOperationRequest   packetType = 6
	pktOperationResponse  packetType = 7
	pktEvent              packetType = 8
	pktStartData          packetType = 9
	pktData               packetType = 10
	pktCancel             packetType = 11
	pktEndData            packetType = 12
	pktProbeRequest       packetType = 13
	pktProbeResponse      packetType = 14
)

func (t packetType) String() string {
	names := [...]string{"", "InitCommandRequest", "InitCommandAck", "InitEventRequest",
		"InitEventAck", "InitFail", "OperationRequest", "OperationResponse", "Event",
		"StartData", "Data", "Cancel", "EndData", "ProbeRequest", "ProbeResponse"}
	if int(t) < len(names) && t != 0 {
		return names[t]
	}
	return fmt.Sprintf("Packet(%d)", uint32(t))
}

const headerLen = 8

// maxControlPacket bounds packets that are read fully into memory. Data
// packets are streamed and not subject to it.
const maxControlPacket = 1 << 20

type header struct {
	length uint32 // includes the header itself
	typ    packetType
}

func readHeader(r io.Reader) (header, error) {
	var b [headerLen]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return header{}, err
	}
	h := header{binary.LittleEndian.Uint32(b[0:]), packetType(binary.LittleEndian.Uint32(b[4:]))}
	if h.length < headerLen {
		return h, fmt.Errorf("ptpip: bad packet length %d", h.length)
	}
	return h, nil
}

func (h header) payloadLen() int64 { return int64(h.length) - headerLen }

func readPayload(r io.Reader, h header) ([]byte, error) {
	n := h.payloadLen()
	if n > maxControlPacket {
		return nil, fmt.Errorf("ptpip: %v packet too large (%d bytes)", h.typ, n)
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

func encode(t packetType, payload []byte) []byte {
	b := make([]byte, headerLen+len(payload))
	binary.LittleEndian.PutUint32(b[0:], uint32(len(b)))
	binary.LittleEndian.PutUint32(b[4:], uint32(t))
	copy(b[headerLen:], payload)
	return b
}

func appendU16(b []byte, v uint16) []byte { return binary.LittleEndian.AppendUint16(b, v) }
func appendU32(b []byte, v uint32) []byte { return binary.LittleEndian.AppendUint32(b, v) }

// appendCString appends s as NUL-terminated UTF-16LE.
func appendCString(b []byte, s string) []byte {
	for _, u := range utf16.Encode([]rune(s)) {
		b = appendU16(b, u)
	}
	return appendU16(b, 0)
}

// readCString decodes a NUL-terminated UTF-16LE string and returns the rest.
func readCString(b []byte) (string, []byte) {
	var u []uint16
	for len(b) >= 2 {
		c := binary.LittleEndian.Uint16(b)
		b = b[2:]
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return string(utf16.Decode(u)), b
}
