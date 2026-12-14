package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Klinola/nivue/internal/config"
	"github.com/Klinola/nivue/internal/connect"
	"github.com/Klinola/nivue/internal/nikon"
	"github.com/Klinola/nivue/internal/ptp"
	"github.com/Klinola/nivue/internal/ptpip"
)

// PairState is what the pairing dialog shows.
type PairState struct {
	// Step is searching, notfound, code (waiting for the user to compare
	// codes), pairing, paired or failed.
	Step  string `json:"step"`
	Model string `json:"model"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

// pairing holds the session that is open while the user compares codes.
type pairing struct {
	mu   sync.Mutex
	conn *ptpip.Conn
}

// PairStart finds a camera on its pairing screen, connects with this
// computer's identity and returns the code the camera shows. Background
// sync is held while pairing, because another connection attempt can make
// the camera leave its pairing screen.
func (s *Service) PairStart() PairState {
	s.pair.mu.Lock()
	defer s.pair.mu.Unlock()
	if s.pair.conn != nil {
		s.pair.conn.Close()
		s.pair.conn = nil
	}
	s.worker.hold()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cams, err := connect.Browse(ctx, 4*time.Second)
	if err != nil {
		s.worker.release()
		return PairState{Step: "failed", Error: err.Error()}
	}
	addr := ""
	for _, c := range cams {
		if c.Addr() != "" && (addr == "" || c.Pairing()) {
			addr = c.Addr()
		}
	}
	if addr == "" {
		s.worker.release()
		return PairState{Step: "notfound"}
	}
	id, _, err := config.LoadIdentity()
	if err != nil {
		s.worker.release()
		return PairState{Step: "failed", Error: err.Error()}
	}
	conn, err := ptpip.Dial(ctx, addr, id, ptpip.Options{})
	if err != nil {
		s.worker.release()
		return PairState{Step: "failed", Error: err.Error()}
	}
	cl := ptp.Client{T: conn}
	dev, err := cl.GetDeviceInfo()
	if err == nil {
		err = cl.OpenSession(1)
	}
	var code string
	if err == nil {
		code, _, err = nikon.AuthCode(conn)
	}
	if err != nil {
		conn.Close()
		s.worker.release()
		var pe *ptp.Error
		if errors.As(err, &pe) {
			return PairState{Step: "failed", Model: dev.Model, Error: "Start pairing on your Nikon first."}
		}
		return PairState{Step: "failed", Error: err.Error()}
	}
	s.pair.conn = conn
	return PairState{Step: "code", Model: dev.Model, Code: code}
}

// PairConfirm completes pairing after the user saw the same code on the
// camera, then resumes background sync.
func (s *Service) PairConfirm() PairState {
	s.pair.mu.Lock()
	defer s.pair.mu.Unlock()
	conn := s.pair.conn
	s.pair.conn = nil
	if conn == nil {
		return PairState{Step: "failed", Error: "Pairing was not started."}
	}
	err := nikon.ConfirmPairing(conn)
	conn.Close()
	s.worker.release()
	if err != nil {
		return PairState{Step: "failed", Error: err.Error()}
	}
	return PairState{Step: "paired"}
}

// PairCancel abandons pairing and resumes background sync.
func (s *Service) PairCancel() {
	s.pair.mu.Lock()
	defer s.pair.mu.Unlock()
	if s.pair.conn != nil {
		s.pair.conn.Close()
		s.pair.conn = nil
	}
	s.worker.release()
}
