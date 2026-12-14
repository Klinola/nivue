package ptpip

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/Klinola/nivue/internal/ptp"
)

// Identity is how this host introduces itself to the camera. Nikon bodies
// remember the GUID and name that completed pairing, so both must be stable
// across runs.
type Identity struct {
	GUID [16]byte
	Name string
}

// Event is a PTP event received on the event connection.
type Event struct {
	Code   ptp.EventCode
	TID    uint32
	Params []uint32
}

// InitFailError is returned when the camera refuses the connection during the
// PTP/IP handshake, typically because it does not trust this identity.
type InitFailError struct{ Reason uint32 }

func (e *InitFailError) Error() string {
	return fmt.Sprintf("ptpip: camera refused connection (InitFail reason 0x%08X)", e.Reason)
}

// Options tune a connection. The zero value is usable.
type Options struct {
	// Timeout bounds the handshake and each wait for a packet during a
	// transaction. Defaults to 15s.
	Timeout time.Duration
	// Trace, when set, receives one line per packet sent or received.
	Trace io.Writer
}

// Conn is an established PTP/IP connection. Transactions are serialized.
type Conn struct {
	cmd, evt net.Conn
	opts     Options

	CameraGUID [16]byte
	CameraName string

	mu  sync.Mutex // serializes transactions on cmd
	tid uint32

	traceMu sync.Mutex
	events  chan Event
	done    chan struct{}
}

// Dial connects to a PTP/IP responder at addr ("host:port") and completes
// the command and event handshakes. It does not open a PTP session.
func Dial(ctx context.Context, addr string, id Identity, opts Options) (*Conn, error) {
	if opts.Timeout == 0 {
		opts.Timeout = 15 * time.Second
	}
	c := &Conn{opts: opts, events: make(chan Event, 64), done: make(chan struct{})}
	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	cmd, err := d.DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c.cmd = cmd
	connNum, err := c.initCommand(id)
	if err != nil {
		cmd.Close()
		return nil, err
	}

	evt, err := d.DialContext(dctx, "tcp", addr)
	if err != nil {
		cmd.Close()
		return nil, err
	}
	c.evt = evt
	if err := c.initEvent(connNum); err != nil {
		c.closeConns()
		return nil, err
	}
	go c.readEvents()
	return c, nil
}

func (c *Conn) initCommand(id Identity) (uint32, error) {
	p := append([]byte{}, id.GUID[:]...)
	p = appendCString(p, id.Name)
	p = appendU32(p, 0x00010000) // protocol version 1.0
	if err := c.send(c.cmd, "cmd", pktInitCommandRequest, p); err != nil {
		return 0, err
	}
	c.cmd.SetReadDeadline(time.Now().Add(c.opts.Timeout))
	defer c.cmd.SetReadDeadline(time.Time{})
	h, b, err := c.recvControl(c.cmd, "cmd")
	if err != nil {
		return 0, err
	}
	switch h.typ {
	case pktInitCommandAck:
		if len(b) < 20 {
			return 0, fmt.Errorf("ptpip: short InitCommandAck")
		}
		connNum := binary.LittleEndian.Uint32(b)
		copy(c.CameraGUID[:], b[4:20])
		c.CameraName, _ = readCString(b[20:])
		return connNum, nil
	case pktInitFail:
		var reason uint32
		if len(b) >= 4 {
			reason = binary.LittleEndian.Uint32(b)
		}
		return 0, &InitFailError{reason}
	}
	return 0, fmt.Errorf("ptpip: unexpected %v during command init", h.typ)
}

func (c *Conn) initEvent(connNum uint32) error {
	if err := c.send(c.evt, "evt", pktInitEventRequest, appendU32(nil, connNum)); err != nil {
		return err
	}
	c.evt.SetReadDeadline(time.Now().Add(c.opts.Timeout))
	defer c.evt.SetReadDeadline(time.Time{})
	h, b, err := c.recvControl(c.evt, "evt")
	if err != nil {
		return err
	}
	switch h.typ {
	case pktInitEventAck:
		return nil
	case pktInitFail:
		var reason uint32
		if len(b) >= 4 {
			reason = binary.LittleEndian.Uint32(b)
		}
		return &InitFailError{reason}
	}
	return fmt.Errorf("ptpip: unexpected %v during event init", h.typ)
}

// readEvents runs for the life of the connection, delivering events and
// answering keep-alive probes from the camera.
func (c *Conn) readEvents() {
	defer close(c.events)
	for {
		h, b, err := c.recvControl(c.evt, "evt")
		if err != nil {
			return
		}
		switch h.typ {
		case pktProbeRequest:
			c.send(c.evt, "evt", pktProbeResponse, nil)
		case pktEvent:
			if len(b) < 6 {
				continue
			}
			ev := Event{Code: ptp.EventCode(binary.LittleEndian.Uint16(b)), TID: binary.LittleEndian.Uint32(b[2:])}
			for p := b[6:]; len(p) >= 4; p = p[4:] {
				ev.Params = append(ev.Params, binary.LittleEndian.Uint32(p))
			}
			select {
			case c.events <- ev:
			default: // consumer is not keeping up; drop rather than stall probes
			}
		}
	}
}

// Events returns the event stream. It is closed when the connection ends.
func (c *Conn) Events() <-chan Event { return c.events }

// Response is the result of a completed transaction.
type Response struct {
	Code   ptp.RespCode
	Params []uint32
}

// Do runs one transaction; it implements ptp.Transport.
func (c *Conn) Do(op ptp.OpCode, params []uint32, w io.Writer) error {
	_, err := c.Transact(op, params, w)
	return err
}

// Transact runs one transaction. Data sent by the camera is written to w,
// which may be nil when no data phase is expected. A response code other
// than OK is returned as *ptp.Error alongside the Response.
func (c *Conn) Transact(op ptp.OpCode, params []uint32, w io.Writer) (Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Transaction IDs start at 1 and increase monotonically. This matches the
	// sequence other clients use successfully with Nikon Z bodies.
	c.tid++
	tid := c.tid

	p := appendU32(nil, 1) // data phase: none or responder-to-initiator
	p = appendU16(p, uint16(op))
	p = appendU32(p, tid)
	for _, v := range params {
		p = appendU32(p, v)
	}
	if err := c.send(c.cmd, "cmd", pktOperationRequest, p); err != nil {
		return Response{}, err
	}

	r := idleReader{c.cmd, c.opts.Timeout}
	for {
		h, err := readHeader(r)
		if err != nil {
			return Response{}, err
		}
		switch h.typ {
		case pktData, pktEndData:
			if err := c.copyData(r, h, tid, w); err != nil {
				return Response{}, err
			}
			continue
		}
		b, err := readPayload(r, h)
		if err != nil {
			return Response{}, err
		}
		c.trace("cmd", "<-", h.typ, b)
		switch h.typ {
		case pktStartData:
			continue
		case pktOperationResponse:
			if len(b) < 6 {
				return Response{}, fmt.Errorf("ptpip: short OperationResponse")
			}
			r := Response{Code: ptp.RespCode(binary.LittleEndian.Uint16(b))}
			if got := binary.LittleEndian.Uint32(b[2:]); got != tid {
				return r, fmt.Errorf("ptpip: response for transaction %d, want %d", got, tid)
			}
			for q := b[6:]; len(q) >= 4; q = q[4:] {
				r.Params = append(r.Params, binary.LittleEndian.Uint32(q))
			}
			if r.Code != ptp.RespOK {
				return r, &ptp.Error{Op: op, Code: r.Code}
			}
			return r, nil
		case pktProbeRequest:
			c.send(c.cmd, "cmd", pktProbeResponse, nil)
		default:
			return Response{}, fmt.Errorf("ptpip: unexpected %v during %v", h.typ, op)
		}
	}
}

// copyData streams the body of a Data or EndData packet into w.
func (c *Conn) copyData(r io.Reader, h header, tid uint32, w io.Writer) error {
	n := h.payloadLen() - 4
	if n < 0 {
		return fmt.Errorf("ptpip: short %v packet", h.typ)
	}
	var t [4]byte
	if _, err := io.ReadFull(r, t[:]); err != nil {
		return err
	}
	if got := binary.LittleEndian.Uint32(t[:]); got != tid {
		return fmt.Errorf("ptpip: data for transaction %d, want %d", got, tid)
	}
	c.trace("cmd", "<-", h.typ, nil, n)
	if w == nil {
		w = io.Discard
	}
	_, err := io.CopyN(w, r, n)
	return err
}

// idleReader fails a read only when the camera sends nothing for the whole
// timeout, so a large object in a single Data packet is not cut off.
type idleReader struct {
	conn    net.Conn
	timeout time.Duration
}

func (r idleReader) Read(p []byte) (int, error) {
	r.conn.SetReadDeadline(time.Now().Add(r.timeout))
	return r.conn.Read(p)
}

func (c *Conn) Close() error {
	select {
	case <-c.done:
		return nil
	default:
	}
	close(c.done)
	return c.closeConns()
}

func (c *Conn) closeConns() error {
	return errors.Join(c.cmd.Close(), c.evt.Close())
}

func (c *Conn) send(conn net.Conn, ch string, t packetType, payload []byte) error {
	c.trace(ch, "->", t, payload)
	conn.SetWriteDeadline(time.Now().Add(c.opts.Timeout))
	_, err := conn.Write(encode(t, payload))
	return err
}

func (c *Conn) recvControl(conn net.Conn, ch string) (header, []byte, error) {
	h, err := readHeader(conn)
	if err != nil {
		return h, nil, err
	}
	b, err := readPayload(conn, h)
	if err != nil {
		return h, nil, err
	}
	c.trace(ch, "<-", h.typ, b)
	return h, b, nil
}

// trace logs a packet. Payloads are truncated; for streamed data only the
// size is known, passed in size.
func (c *Conn) trace(ch, dir string, t packetType, payload []byte, size ...int64) {
	if c.opts.Trace == nil {
		return
	}
	n := int64(len(payload))
	if len(size) > 0 {
		n = size[0]
	}
	const max = 64
	shown := payload
	if len(shown) > max {
		shown = shown[:max]
	}
	c.traceMu.Lock()
	defer c.traceMu.Unlock()
	fmt.Fprintf(c.opts.Trace, "%s %s %s %-18v len=%-8d % x\n",
		time.Now().Format("15:04:05.000"), ch, dir, t, n, shown)
}
