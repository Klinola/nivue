// Package camera is the view of a connected camera that the sync engine
// uses: list files, read byte ranges. Body- and transport-specific details
// stay behind the Camera interface.
package camera

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Klinola/nivue/internal/nikon"
	"github.com/Klinola/nivue/internal/ptp"
	"github.com/Klinola/nivue/internal/ptpip"
)

// Entry is a file on the camera as listed, before its header is read.
type Entry struct {
	Storage uint32
	Handle  uint32
	Size    uint64
	Hint    time.Time // capture time from the listing; may be off by a second
}

// Fingerprint identifies an entry on a given body well enough to cache its
// header-derived identity. It is a cache key, not an identity: handles repeat
// across cards.
func (e Entry) Fingerprint(serial string) string {
	return fmt.Sprintf("%s/%08X/%08X/%d/%d", serial, e.Storage, e.Handle, e.Size, e.Hint.Unix())
}

// Camera is an open session with a camera.
type Camera interface {
	Model() string
	Serial() string
	// List returns every file on every storage that holds media.
	List() ([]Entry, error)
	// Read writes up to n bytes of a file starting at off to w.
	Read(handle uint32, off, n uint64, w io.Writer) error
	// Status reads battery, storage and clock. Fields the body does not
	// report are left at their zero or unknown values.
	Status() (Status, error)
	Close() error
}

// Status is what a body reports about itself.
type Status struct {
	Battery  int // percent, -1 when unknown
	Storages []Storage
	Clock    time.Time // camera clock; zero when unknown
}

// Storage is one card slot.
type Storage struct {
	ID       uint32
	Label    string
	Empty    bool // no card in this slot
	Capacity uint64
	Free     uint64
}

// ErrUnsupported is returned by Connect when the camera offers no file
// access this package knows how to use.
var ErrUnsupported = errors.New("camera: no supported way to read files from this camera")

// Connect opens a PTP/IP session and picks the file-access method the
// camera supports.
func Connect(ctx context.Context, addr string, id ptpip.Identity, opts ptpip.Options) (Camera, error) {
	conn, err := ptpip.Dial(ctx, addr, id, opts)
	if err != nil {
		return nil, err
	}
	cl := ptp.Client{T: conn}
	dev, err := cl.GetDeviceInfo()
	if err == nil {
		err = cl.OpenSession(1)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	if dev.Supports(nikon.OpGetObjectsMetaData) && dev.Supports(nikon.OpGetObjectSize) &&
		dev.Supports(nikon.OpGetPartialObjectEx) {
		return &nikonWiFi{conn: conn, cl: cl, dev: dev}, nil
	}
	cl.CloseSession()
	conn.Close()
	return nil, fmt.Errorf("%w (%s %s)", ErrUnsupported, dev.Manufacturer, dev.Model)
}

// nikonWiFi reads files through Nikon vendor operations. The Z f in
// "Connect to computer" mode denies GetObjectInfo, GetObject and
// GetPartialObject for every object, but serves the same data through
// these.
type nikonWiFi struct {
	conn *ptpip.Conn
	cl   ptp.Client
	dev  *ptp.DeviceInfo
}

func (c *nikonWiFi) Model() string { return c.dev.Model }

// Serial is the body serial as EXIF writes it; DeviceInfo pads it with
// leading zeros.
func (c *nikonWiFi) Serial() string {
	if s := strings.TrimLeft(c.dev.SerialNumber, "0"); s != "" {
		return s
	}
	return c.dev.SerialNumber
}

func (c *nikonWiFi) List() ([]Entry, error) {
	ids, err := c.cl.GetStorageIDs()
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, sid := range ids {
		if sid&0xFFFF == 0 { // no media in this slot
			continue
		}
		files, err := nikon.ObjectsMetaData(c.conn, sid)
		if err != nil {
			return nil, fmt.Errorf("storage %08X: %w", sid, err)
		}
		for _, f := range files {
			size, err := nikon.ObjectSize(c.conn, f.Handle)
			if err != nil {
				return nil, fmt.Errorf("object %08X: %w", f.Handle, err)
			}
			out = append(out, Entry{Storage: sid, Handle: f.Handle, Size: size, Hint: f.Captured})
		}
	}
	return out, nil
}

func (c *nikonWiFi) Read(handle uint32, off, n uint64, w io.Writer) error {
	return nikon.ReadRange(c.conn, handle, off, n, w)
}

func (c *nikonWiFi) Close() error {
	c.cl.CloseSession()
	return c.conn.Close()
}

func (c *nikonWiFi) Status() (Status, error) {
	st := Status{Battery: -1}
	if b, err := c.cl.GetDevicePropValue(ptp.PropBatteryLevel); err == nil && len(b) >= 1 {
		st.Battery = int(b[0])
	}
	if b, err := c.cl.GetDevicePropValue(ptp.PropDateTime); err == nil {
		if t, err := ptp.ParseTime(ptp.NewReader(b).String()); err == nil {
			st.Clock = t
		}
	}
	ids, err := c.cl.GetStorageIDs()
	if err != nil {
		return st, err
	}
	for _, id := range ids {
		s := Storage{ID: id, Label: fmt.Sprintf("Slot %d", id>>16), Empty: id&0xFFFF == 0}
		if !s.Empty {
			if si, err := c.cl.GetStorageInfo(id); err == nil {
				s.Capacity, s.Free = si.MaxCapacity, si.FreeSpaceInBytes
			}
		}
		st.Storages = append(st.Storages, s)
	}
	return st, nil
}
