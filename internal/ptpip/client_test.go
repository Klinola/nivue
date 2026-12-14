package ptpip

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Klinola/nivue/internal/ptp"
)

// fakeCamera is a minimal PTP/IP responder. It answers a fixed set of
// operations and can split data phases across several packets, the way
// real cameras do for large objects.
type fakeCamera struct {
	t        *testing.T
	ln       net.Listener
	refuse   bool          // send InitFail instead of InitCommandAck
	chunk    int           // max bytes per Data packet; 0 sends one EndData
	object   []byte        // returned by GetObject
	probeCmd bool          // send a ProbeRequest on the command channel mid-transaction
	evt      chan net.Conn // accepted event connection
}

func newFakeCamera(t *testing.T) *fakeCamera {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeCamera{t: t, ln: ln, evt: make(chan net.Conn, 1)}
	t.Cleanup(func() { ln.Close() })
	go f.serve()
	return f
}

func (f *fakeCamera) addr() string { return f.ln.Addr().String() }

func (f *fakeCamera) serve() {
	cmd, err := f.ln.Accept()
	if err != nil {
		return
	}
	defer cmd.Close()
	h, b, err := readRaw(cmd)
	if err != nil || h.typ != pktInitCommandRequest {
		return
	}
	if name, _ := readCString(b[16:]); name != "tester" {
		f.t.Errorf("friendly name = %q", name)
	}
	if f.refuse {
		cmd.Write(encode(pktInitFail, appendU32(nil, 1)))
		return
	}
	ack := appendU32(nil, 7)
	ack = append(ack, bytes.Repeat([]byte{0xAB}, 16)...)
	ack = appendCString(ack, "Z_f")
	ack = appendU32(ack, 0x00010000)
	cmd.Write(encode(pktInitCommandAck, ack))

	evt, err := f.ln.Accept()
	if err != nil {
		return
	}
	h, b, err = readRaw(evt)
	if err != nil || h.typ != pktInitEventRequest || binary.LittleEndian.Uint32(b) != 7 {
		f.t.Errorf("bad InitEventRequest %v % x", h.typ, b)
		return
	}
	evt.Write(encode(pktInitEventAck, nil))
	f.evt <- evt

	for {
		h, b, err := readRaw(cmd)
		if err != nil {
			return
		}
		if h.typ == pktProbeResponse {
			continue
		}
		if h.typ != pktOperationRequest {
			f.t.Errorf("unexpected %v", h.typ)
			return
		}
		op := ptp.OpCode(binary.LittleEndian.Uint16(b[4:]))
		tid := binary.LittleEndian.Uint32(b[6:])
		switch op {
		case ptp.OpOpenSession:
			f.respond(cmd, tid, ptp.RespOK)
		case ptp.OpGetObject:
			if f.probeCmd {
				cmd.Write(encode(pktProbeRequest, nil))
			}
			f.data(cmd, tid, f.object)
			f.respond(cmd, tid, ptp.RespOK)
		case ptp.OpGetStorageIDs:
			f.respond(cmd, tid, ptp.RespAccessDenied)
		default:
			f.respond(cmd, tid, ptp.RespOperationNotSupported)
		}
	}
}

func (f *fakeCamera) data(w io.Writer, tid uint32, d []byte) {
	start := appendU32(nil, tid)
	start = binary.LittleEndian.AppendUint64(start, uint64(len(d)))
	w.Write(encode(pktStartData, start))
	for f.chunk > 0 && len(d) > f.chunk {
		w.Write(encode(pktData, append(appendU32(nil, tid), d[:f.chunk]...)))
		d = d[f.chunk:]
	}
	w.Write(encode(pktEndData, append(appendU32(nil, tid), d...)))
}

func (f *fakeCamera) respond(w io.Writer, tid uint32, code ptp.RespCode) {
	p := appendU16(nil, uint16(code))
	w.Write(encode(pktOperationResponse, appendU32(p, tid)))
}

func readRaw(r io.Reader) (header, []byte, error) {
	h, err := readHeader(r)
	if err != nil {
		return h, nil, err
	}
	b, err := readPayload(r, h)
	return h, b, err
}

var testID = Identity{GUID: [16]byte{1, 2, 3}, Name: "tester"}

func dial(t *testing.T, f *fakeCamera) *Conn {
	t.Helper()
	var trace strings.Builder
	c, err := Dial(context.Background(), f.addr(), testID, Options{Timeout: 2 * time.Second, Trace: &trace})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestHandshake(t *testing.T) {
	f := newFakeCamera(t)
	c := dial(t, f)
	if c.CameraName != "Z_f" || c.CameraGUID[0] != 0xAB {
		t.Fatalf("camera identity = %q % x", c.CameraName, c.CameraGUID)
	}
	if err := (ptp.Client{T: c}).OpenSession(1); err != nil {
		t.Fatal(err)
	}
}

func TestInitFail(t *testing.T) {
	f := newFakeCamera(t)
	f.refuse = true
	_, err := Dial(context.Background(), f.addr(), testID, Options{Timeout: 2 * time.Second})
	var fail *InitFailError
	if !errors.As(err, &fail) {
		t.Fatalf("err = %v, want InitFailError", err)
	}
}

func TestStreamedObject(t *testing.T) {
	for _, chunk := range []int{0, 1000} {
		f := newFakeCamera(t)
		f.chunk = chunk
		f.probeCmd = true
		f.object = make([]byte, 300_000)
		for i := range f.object {
			f.object[i] = byte(i * 7)
		}
		c := dial(t, f)
		var got bytes.Buffer
		if err := (ptp.Client{T: c}).GetObject(42, &got); err != nil {
			t.Fatalf("chunk %d: %v", chunk, err)
		}
		if !bytes.Equal(got.Bytes(), f.object) {
			t.Fatalf("chunk %d: object mismatch (%d bytes)", chunk, got.Len())
		}
	}
}

func TestErrorResponse(t *testing.T) {
	c := dial(t, newFakeCamera(t))
	_, err := ptp.Client{T: c}.GetStorageIDs()
	var pe *ptp.Error
	if !errors.As(err, &pe) || pe.Code != ptp.RespAccessDenied {
		t.Fatalf("err = %v, want AccessDenied", err)
	}
}

func TestEventsAndProbe(t *testing.T) {
	f := newFakeCamera(t)
	c := dial(t, f)
	evt := <-f.evt
	evt.Write(encode(pktProbeRequest, nil))
	h, _, err := readRaw(evt)
	if err != nil || h.typ != pktProbeResponse {
		t.Fatalf("probe reply = %v, %v", h.typ, err)
	}
	p := appendU16(nil, 0x4002)
	p = appendU32(p, 0)
	p = appendU32(p, 0x1234)
	evt.Write(encode(pktEvent, p))
	select {
	case ev := <-c.Events():
		if ev.Code != 0x4002 || len(ev.Params) != 1 || ev.Params[0] != 0x1234 {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
}
