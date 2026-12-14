package ptp

import (
	"errors"
	"io"
)

// Transport runs PTP transactions. Data sent by the responder is written to
// w. PTP/IP implements it today; USB could later.
type Transport interface {
	Do(op OpCode, params []uint32, w io.Writer) error
}

// Client wraps a Transport with typed, read-only PTP operations.
type Client struct{ T Transport }

func (c Client) bytes(op OpCode, params ...uint32) ([]byte, error) {
	var b buffer
	err := c.T.Do(op, params, &b)
	return b, err
}

type buffer []byte

func (b *buffer) Write(p []byte) (int, error) { *b = append(*b, p...); return len(p), nil }

func (c Client) GetDeviceInfo() (*DeviceInfo, error) {
	b, err := c.bytes(OpGetDeviceInfo)
	if err != nil {
		return nil, err
	}
	return ParseDeviceInfo(b)
}

// OpenSession opens session id. An already open session is not an error.
func (c Client) OpenSession(id uint32) error {
	err := c.T.Do(OpOpenSession, []uint32{id}, nil)
	var pe *Error
	if errors.As(err, &pe) && pe.Code == RespSessionAlreadyOpen {
		return nil
	}
	return err
}

func (c Client) CloseSession() error { return c.T.Do(OpCloseSession, nil, nil) }

func (c Client) GetStorageIDs() ([]uint32, error) {
	b, err := c.bytes(OpGetStorageIDs)
	if err != nil {
		return nil, err
	}
	r := NewReader(b)
	ids := r.U32Array()
	return ids, r.Err()
}

func (c Client) GetStorageInfo(id uint32) (*StorageInfo, error) {
	b, err := c.bytes(OpGetStorageInfo, id)
	if err != nil {
		return nil, err
	}
	return ParseStorageInfo(b)
}

// AllFormats and RootAndBelow are the GetObjectHandles wildcards.
const (
	AllStorages  uint32 = 0xFFFFFFFF
	AllFormats   uint32 = 0
	RootAndBelow uint32 = 0
)

// GetObjectHandles lists every object on a storage, folders included.
func (c Client) GetObjectHandles(storage uint32) ([]uint32, error) {
	b, err := c.bytes(OpGetObjectHandles, storage, AllFormats, RootAndBelow)
	if err != nil {
		return nil, err
	}
	r := NewReader(b)
	h := r.U32Array()
	return h, r.Err()
}

func (c Client) GetObjectInfo(handle uint32) (*ObjectInfo, error) {
	b, err := c.bytes(OpGetObjectInfo, handle)
	if err != nil {
		return nil, err
	}
	return ParseObjectInfo(b)
}

// GetObject streams a whole object to w.
func (c Client) GetObject(handle uint32, w io.Writer) error {
	return c.T.Do(OpGetObject, []uint32{handle}, w)
}

// GetPartialObject streams up to size bytes starting at offset to w.
func (c Client) GetPartialObject(handle, offset, size uint32, w io.Writer) error {
	return c.T.Do(OpGetPartialObject, []uint32{handle, offset, size}, w)
}

// GetDevicePropValue returns the raw value of a device property.
func (c Client) GetDevicePropValue(prop uint16) ([]byte, error) {
	return c.bytes(OpGetDevicePropValue, uint32(prop))
}

// Standard device properties nivue reads.
const (
	PropBatteryLevel uint16 = 0x5001
	PropDateTime     uint16 = 0x5011
)
