package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/config"
	"github.com/Klinola/nivue/internal/connect"
	"github.com/Klinola/nivue/internal/engine"
	"github.com/Klinola/nivue/internal/library"
)

// worker runs sync in the background: whenever the camera is reachable it
// copies what is new, then waits for the next check.
type worker struct {
	s       *Service
	trigger chan struct{}

	mu        sync.Mutex
	paused    bool
	cancelRun context.CancelFunc
	dialer    *connect.Dialer
	dialerFor string // host the dialer was made for
}

func newWorker(s *Service) *worker {
	return &worker{s: s, trigger: make(chan struct{}, 1)}
}

func (w *worker) kick() {
	select {
	case w.trigger <- struct{}{}:
	default:
	}
}

func (w *worker) pause() {
	w.mu.Lock()
	w.paused = true
	if w.cancelRun != nil {
		w.cancelRun()
	}
	w.mu.Unlock()
	w.s.update(true, func(st *Status) {
		st.Sync.State = "paused"
		st.Sync.Current = nil
		st.Sync.Rate = 0
	})
}

func (w *worker) resume() {
	w.mu.Lock()
	w.paused = false
	w.mu.Unlock()
	w.kick()
}

func (w *worker) isPaused() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.paused
}

func (w *worker) loop(ctx context.Context) {
	for {
		if !w.isPaused() {
			w.runOnce(ctx)
		}
		next := interval(w.s.config())
		if !w.isPaused() {
			w.s.update(true, func(st *Status) { st.Sync.NextCheck = time.Now().Add(next).Format(time.RFC3339) })
		}
		select {
		case <-ctx.Done():
			return
		case <-w.trigger:
		case <-time.After(next):
		}
	}
}

func (w *worker) runOnce(ctx context.Context) {
	cfg := w.s.config()
	if cfg.Library == "" {
		w.s.update(true, func(st *Status) {
			st.Sync.State, st.Sync.Message = "setup", "Choose a library folder in Settings."
		})
		return
	}
	lib, err := library.Open(cfg.Library, cfg.Name)
	if err != nil {
		w.s.update(true, func(st *Status) { st.Sync.State, st.Sync.Message = "error", err.Error() })
		return
	}
	defer lib.Close()
	id, _, err := config.LoadIdentity()
	if err != nil {
		w.s.update(true, func(st *Status) { st.Sync.State, st.Sync.Message = "error", err.Error() })
		return
	}

	w.mu.Lock()
	if w.dialer == nil || w.dialerFor != cfg.Host {
		w.dialer, w.dialerFor = &connect.Dialer{Host: cfg.Host, ID: id}, cfg.Host
	}
	d := w.dialer
	runCtx, cancel := context.WithCancel(ctx)
	w.cancelRun = cancel
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.cancelRun = nil
		w.mu.Unlock()
		cancel()
	}()

	libView, runs := libraryView(lib)
	w.s.update(true, func(st *Status) {
		st.Library, st.Runs = libView, runs
		st.Sync = SyncView{State: "checking", Message: "Looking for the camera"}
	})

	rep := &reporter{s: w.s, lib: lib}
	e := &engine.Engine{Lib: lib, Dial: d.Dial, Opt: cfg.EngineOptions(), Report: rep}
	res, err := e.Run(runCtx)

	libView, runs = libraryView(lib)
	paused := w.isPaused()
	w.s.update(true, func(st *Status) {
		st.Library, st.Runs = libView, runs
		st.Sync.Current, st.Sync.Rate = nil, 0
		switch {
		case paused:
			st.Sync.State, st.Sync.Message = "paused", ""
		case err != nil && connect.Unreachable(err):
			st.Camera.Online = false
			st.Sync.State, st.Sync.Message = "waiting", "Waiting for the camera"
		case errors.Is(err, connect.ErrNotPaired):
			st.Camera.Online = false
			st.Sync.State, st.Sync.Message = "error", "The camera does not trust this computer. Pair it with: nivue pair"
		case err != nil:
			st.Sync.State, st.Sync.Message = "error", err.Error()
		default:
			st.Camera.LastSeen = time.Now().Format(time.RFC3339)
			st.Sync.State = "idle"
			st.Sync.Message = ""
			if res.Failed > 0 {
				st.Sync.Message = "Some files could not be copied; they are retried at the next check."
			}
		}
	})
}

// reporter turns engine progress into status updates.
type reporter struct {
	s   *Service
	lib *library.Library

	fileStart  time.Time
	doneBefore uint64 // bytes of files finished in this run
	sizes      map[string]uint64
}

func (r *reporter) Connected(model, serial string) {
	r.s.update(true, func(st *Status) {
		st.Camera.Online, st.Camera.Model, st.Camera.Serial = true, model, serial
		st.Camera.LastSeen = time.Now().Format(time.RFC3339)
		st.Sync.State, st.Sync.Message = "checking", "Reading the card"
	})
}

func (r *reporter) CameraStatus(cs camera.Status) {
	r.s.update(true, func(st *Status) {
		st.Camera.Battery = cs.Battery
		st.Camera.Slots = nil
		for _, sl := range cs.Storages {
			st.Camera.Slots = append(st.Camera.Slots, SlotView{Label: sl.Label, Empty: sl.Empty, Capacity: sl.Capacity, Free: sl.Free})
		}
		st.Camera.Clock = stamp(cs.Clock)
	})
}

func (r *reporter) Listed(n int) {
	r.s.update(true, func(st *Status) { st.Sync.Found = n })
}

func (r *reporter) Planned(jobs []engine.Item, skipped map[string]int) {
	var total uint64
	queue := make([]FileView, 0, len(jobs))
	for _, j := range jobs {
		total += j.Entry.Size
		queue = append(queue, FileView{Name: r.name(j), Size: j.Entry.Size})
	}
	r.s.update(true, func(st *Status) {
		st.Sync.ToCopy, st.Sync.BytesTotal = len(jobs), total
		st.Sync.Queue = queue
		st.Card = CardView{
			OnCard:   st.Sync.Found,
			Handled:  skipped[engine.SkipPresent] + skipped[engine.SkipDuplicate] + skipped[engine.SkipDeleted],
			Excluded: skipped[engine.SkipKind],
		}
		if len(jobs) > 0 {
			st.Sync.State = "syncing"
		}
	})
}

func (r *reporter) name(it engine.Item) string { return r.lib.Name(it.ID) }

func (r *reporter) FileStarted(it engine.Item, i, n int) {
	r.fileStart = time.Now()
	r.s.update(true, func(st *Status) {
		st.Sync.State, st.Sync.Message = "syncing", ""
		st.Sync.Current = &FileView{Name: r.name(it), Size: it.Entry.Size}
		if len(st.Sync.Queue) > 0 {
			st.Sync.Queue = st.Sync.Queue[1:]
		}
	})
}

func (r *reporter) FileProgress(it engine.Item, done uint64) {
	el := time.Since(r.fileStart).Seconds()
	r.s.update(false, func(st *Status) {
		if st.Sync.Current != nil {
			st.Sync.Current.Done = done
		}
		st.Sync.BytesDone = r.doneBefore + done
		if el > 0.5 {
			st.Sync.Rate = float64(done) / el
		}
	})
}

func (r *reporter) FileDone(it engine.Item, path string, _ time.Duration) {
	r.doneBefore += it.Entry.Size
	r.s.update(true, func(st *Status) {
		st.Sync.Done++
		st.Sync.BytesDone = r.doneBefore
		st.Sync.Current = nil
		st.Card.Handled++
		st.Library.Files++
		st.Library.Bytes += int64(it.Entry.Size)
	})
}

func (r *reporter) FileFailed(it engine.Item, err error) {
	r.doneBefore += it.Entry.Size
	r.s.update(true, func(st *Status) {
		st.Sync.Failed++
		st.Sync.Current = nil
		st.Sync.Problems = append(st.Sync.Problems, FileView{Name: r.name(it), Size: it.Entry.Size, Error: err.Error()})
	})
}

func (r *reporter) Retrying(err error, wait time.Duration) {
	r.s.update(true, func(st *Status) {
		st.Sync.Message = "Connection problem, retrying in " + wait.String()
	})
}
