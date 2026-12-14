// Package connect finds a camera on the network and opens a session with
// it, for the command line and the app alike.
package connect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/discovery"
	"github.com/Klinola/nivue/internal/ptpip"
)

// ErrNoCamera means discovery found no camera on the network.
var ErrNoCamera = errors.New("no camera found on the network")

// ErrNotPaired means the camera refused this computer's identity.
var ErrNotPaired = errors.New("the camera does not trust this computer; pair it first")

// Browse lists cameras advertising PTP/IP, listening for wait.
func Browse(ctx context.Context, wait time.Duration) ([]discovery.Camera, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return discovery.Browse(ctx)
}

// Dialer opens sessions with one camera. It remembers the address it
// discovered so reconnects skip discovery, and forgets it when a connection
// fails, since the camera may have a new address.
type Dialer struct {
	Host  string // fixed address, host or host:port; empty means discover
	ID    ptpip.Identity
	Trace io.Writer // optional packet trace

	addr string
}

// Addr is the address of the last successful discovery or Host.
func (d *Dialer) Addr() string { return d.addr }

// Dial implements engine.Dialer.
func (d *Dialer) Dial(ctx context.Context) (camera.Camera, error) {
	if d.addr == "" {
		addr, err := d.resolve(ctx)
		if err != nil {
			return nil, err
		}
		d.addr = addr
	}
	cam, err := camera.Connect(ctx, d.addr, d.ID, ptpip.Options{Trace: d.Trace})
	if err != nil {
		if d.Host == "" {
			d.addr = ""
		}
		var fail *ptpip.InitFailError
		if errors.As(err, &fail) {
			return nil, fmt.Errorf("%w (%v)", ErrNotPaired, err)
		}
		return nil, err
	}
	return cam, nil
}

func (d *Dialer) resolve(ctx context.Context) (string, error) {
	if d.Host != "" {
		if _, _, err := net.SplitHostPort(d.Host); err != nil {
			return net.JoinHostPort(d.Host, strconv.Itoa(ptpip.DefaultPort)), nil
		}
		return d.Host, nil
	}
	cams, err := Browse(ctx, 3*time.Second)
	if err != nil {
		return "", err
	}
	for _, c := range cams {
		if a := c.Addr(); a != "" {
			return a, nil
		}
	}
	return "", ErrNoCamera
}

// Unreachable reports whether err means the camera is not on the network
// right now, as opposed to a fault worth reporting.
func Unreachable(err error) bool {
	var ne net.Error
	var oe *net.OpError
	return errors.Is(err, ErrNoCamera) || errors.As(err, &ne) || errors.As(err, &oe)
}
