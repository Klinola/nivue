package connect

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/ptp"
)

// Shared keeps one camera session open and lets several users share it,
// for example background sync and the card browser. A camera accepts one
// client at a time, and PTP transactions are serialised by the transport,
// so sharing one session is both necessary and safe.
//
// Views returned by Get ignore Close. When an operation fails because the
// connection broke, the session is dropped and the next Get reconnects.
type Shared struct {
	Dial func(ctx context.Context) (camera.Camera, error)

	mu       sync.Mutex
	cam      camera.Camera
	lastUsed time.Time
}

// idleCheck is how long a session may sit unused before Get checks that it
// still answers.
const idleCheck = 20 * time.Second

// Get returns a view of the open session, connecting first if needed.
func (s *Shared) Get(ctx context.Context) (camera.Camera, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cam != nil && time.Since(s.lastUsed) > idleCheck {
		if _, err := s.cam.Status(); err != nil {
			s.cam.Close()
			s.cam = nil
		}
	}
	if s.cam == nil {
		cam, err := s.Dial(ctx)
		if err != nil {
			return nil, err
		}
		s.cam = cam
	}
	s.lastUsed = time.Now()
	return view{s: s, cam: s.cam}, nil
}

// Online reports whether a session is open.
func (s *Shared) Online() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cam != nil
}

// Close ends the session.
func (s *Shared) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cam != nil {
		s.cam.Close()
		s.cam = nil
	}
}

// result records the outcome of an operation on cam: success keeps the
// session fresh, a broken connection drops it.
func (s *Shared) result(cam camera.Camera, err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.lastUsed = time.Now()
		return nil
	}
	var pe *ptp.Error
	if !errors.As(err, &pe) && s.cam == cam {
		s.cam.Close()
		s.cam = nil
	}
	return err
}

type view struct {
	s   *Shared
	cam camera.Camera
}

func (v view) Model() string  { return v.cam.Model() }
func (v view) Serial() string { return v.cam.Serial() }
func (v view) Close() error   { return nil }

func (v view) List() ([]camera.Entry, error) {
	e, err := v.cam.List()
	return e, v.s.result(v.cam, err)
}

func (v view) Read(h uint32, off, n uint64, w io.Writer) error {
	return v.s.result(v.cam, v.cam.Read(h, off, n, w))
}

func (v view) Status() (camera.Status, error) {
	st, err := v.cam.Status()
	return st, v.s.result(v.cam, err)
}
