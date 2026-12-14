package connect

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/ptp"
)

type stubCam struct {
	err    error
	closed bool
}

func (c *stubCam) Model() string                                { return "Z f" }
func (c *stubCam) Serial() string                               { return "1" }
func (c *stubCam) List() ([]camera.Entry, error)                { return nil, c.err }
func (c *stubCam) Read(uint32, uint64, uint64, io.Writer) error { return c.err }
func (c *stubCam) Status() (camera.Status, error)               { return camera.Status{}, nil }
func (c *stubCam) Close() error                                 { c.closed = true; return nil }

func TestSharedReconnectsAfterBrokenConnection(t *testing.T) {
	var made []*stubCam
	s := &Shared{Dial: func(context.Context) (camera.Camera, error) {
		c := &stubCam{}
		made = append(made, c)
		return c, nil
	}}
	ctx := context.Background()

	v, _ := s.Get(ctx)
	v.Close() // a view's Close keeps the session
	if made[0].closed || !s.Online() {
		t.Fatal("view Close closed the session")
	}

	// The camera refusing an operation keeps the session.
	made[0].err = &ptp.Error{Op: 0x9431, Code: ptp.RespAccessDenied}
	v.Read(1, 0, 1, io.Discard)
	if !s.Online() {
		t.Fatal("PTP error dropped the session")
	}

	// A broken connection drops it, and the next Get dials again.
	made[0].err = errors.New("connection reset")
	v.Read(1, 0, 1, io.Discard)
	if s.Online() || !made[0].closed {
		t.Fatal("broken session kept")
	}
	if _, err := s.Get(ctx); err != nil || len(made) != 2 {
		t.Fatalf("reconnect: %v, dials %d", err, len(made))
	}
}
