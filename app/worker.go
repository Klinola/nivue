package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Klinola/nivue/internal/backup"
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
	held      bool // pairing in progress; not the user's pause
	cancelRun context.CancelFunc
	shared    *connect.Shared
	sharedFor string // host the session was made for

	decisions []engine.Decision // what the last run found on the card
	byKey     map[string]engine.Decision
	readAt    time.Time
	picked    map[string]bool // files the user asked to import
	backed    map[string]bool // asset keys with a verified backup copy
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
	return w.paused || w.held
}

// hold stops background sync and closes the camera session until release,
// leaving the user's pause setting alone.
func (w *worker) hold() {
	w.mu.Lock()
	w.held = true
	if w.cancelRun != nil {
		w.cancelRun()
	}
	sh := w.shared
	w.mu.Unlock()
	if sh != nil {
		sh.Close()
	}
}

func (w *worker) release() {
	w.mu.Lock()
	w.held = false
	w.mu.Unlock()
	w.kick()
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
	if w.shared == nil || w.sharedFor != cfg.Host {
		if w.shared != nil {
			w.shared.Close()
		}
		d := &connect.Dialer{Host: cfg.Host, ID: id}
		w.shared, w.sharedFor = &connect.Shared{Dial: d.Dial}, cfg.Host
	}
	shared := w.shared
	opt := cfg.EngineOptions()
	if cfg.Manual {
		opt.Only = map[string]bool{} // copy only what was picked
	}
	for k := range w.picked {
		if opt.Only == nil {
			opt.Only = map[string]bool{}
		}
		opt.Only[k] = true
	}
	if opt.Only != nil {
		opt.Kinds = nil // a picked file is copied whatever its kind
	}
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
		st.Sync = SyncView{State: "looking"}
	})

	rep := &reporter{s: w.s, w: w, lib: lib}
	e := &engine.Engine{Lib: lib, Dial: shared.Get, Opt: opt, Report: rep}
	res, err := e.Run(runCtx)
	if err != nil && connect.Unreachable(err) {
		shared.Close()
	}
	if err == nil {
		w.mu.Lock()
		for k := range w.picked {
			if d, ok := w.byKey[k]; ok && d.Action != engine.Copy {
				delete(w.picked, k) // handled: copied in this run or already there
			}
		}
		w.mu.Unlock()
	}

	if cfg.Backup != "" && !w.isPaused() && ctx.Err() == nil {
		w.runBackup(runCtx, lib, cfg.Backup)
	} else if cfg.Backup == "" {
		w.s.update(true, func(st *Status) { st.Backup = BackupView{State: "off"} })
	}
	w.updateCardSafety(cfg.Backup != "")

	libView, runs = libraryView(lib)
	w.mu.Lock()
	paused, held := w.paused, w.held
	w.mu.Unlock()
	w.s.update(true, func(st *Status) {
		st.Library, st.Runs = libView, runs
		st.Sync.Current, st.Sync.Rate = nil, 0
		switch {
		case held:
			st.Sync.State, st.Sync.Message = "pairing", "Pairing…"
		case paused:
			st.Sync.State, st.Sync.Message = "paused", ""
		case err != nil && connect.Unreachable(err):
			st.Camera.Online = false
			st.Sync.State, st.Sync.Message = "waiting", ""
		case errors.Is(err, connect.ErrNotPaired):
			st.Camera.Online = false
			st.Sync.State, st.Sync.Message = "pairing", "Nikon pairing required."
		case err != nil:
			st.Sync.State, st.Sync.Message = "error", err.Error()
		default:
			st.Camera.LastSeen = time.Now().Format(time.RFC3339)
			st.Sync.State, st.Sync.Message = "idle", ""
			if res.Failed > 0 {
				st.Sync.State = "partial"
				st.Sync.Message = "Some files could not be copied. Failed transfers will be retried during the next sync."
			}
		}
	})
}

// pick queues files for import and starts a run.
func (w *worker) pick(keys []string) {
	w.mu.Lock()
	if w.picked == nil {
		w.picked = map[string]bool{}
	}
	for _, k := range keys {
		w.picked[k] = true
	}
	w.paused = false
	w.mu.Unlock()
	w.s.notifyCard()
	w.kick()
}

func (w *worker) sharedSession() *connect.Shared {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.shared
}

func (w *worker) decision(key string) (engine.Decision, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	d, ok := w.byKey[key]
	return d, ok
}

func (w *worker) cardList() CardList {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.decisions == nil {
		return CardList{}
	}
	return cardList(w.decisions, w.picked, w.readAt)
}

func (w *worker) setDecisions(all []engine.Decision) {
	w.mu.Lock()
	w.decisions = all
	w.byKey = make(map[string]engine.Decision, len(all))
	for _, d := range all {
		w.byKey[d.Key] = d
	}
	w.readAt = time.Now()
	w.mu.Unlock()
	w.s.notifyCard()
}

// reporter turns engine progress into status updates.
type reporter struct {
	s   *Service
	w   *worker
	lib *library.Library

	fileStart  time.Time
	doneBefore uint64 // bytes of files finished in this run
	sizes      map[string]uint64
}

func (r *reporter) Connected(model, serial string) {
	r.s.update(true, func(st *Status) {
		st.Camera.Online, st.Camera.Model, st.Camera.Serial = true, model, serial
		st.Camera.LastSeen = time.Now().Format(time.RFC3339)
		st.Sync.State, st.Sync.Message = "scanning", ""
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

func (r *reporter) Card(all []engine.Decision) { r.w.setDecisions(all) }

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
	r.w.markCopied(it.Key, path)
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
		kind := "transfer"
		if errors.Is(err, engine.ErrVerify) {
			kind = "verification"
		}
		st.Sync.Problems = append(st.Sync.Problems, FileView{Name: r.name(it), Size: it.Entry.Size, Error: err.Error(), Kind: kind})
	})
}

func (r *reporter) Retrying(err error, wait time.Duration) {
	r.s.update(true, func(st *Status) {
		st.Sync.State = "reconnecting"
		st.Sync.Message = fmt.Sprintf("Connection interrupted. Retrying in %d s.", int(wait.Seconds()))
	})
}

// markCopied records that a file reached the library during a run.
func (w *worker) markCopied(key, path string) {
	w.mu.Lock()
	for i := range w.decisions {
		if w.decisions[i].Key == key {
			w.decisions[i].Action, w.decisions[i].Path = engine.SkipPresent, path
			w.byKey[key] = w.decisions[i]
		}
	}
	delete(w.picked, key)
	w.mu.Unlock()
	w.s.notifyCard()
}

// runBackup brings the second copy up to date and reports progress.
func (w *worker) runBackup(ctx context.Context, lib *library.Library, target string) {
	w.s.update(true, func(st *Status) {
		st.Backup.Target, st.Backup.Message, st.Backup.Failed = target, "", nil
	})
	res, err := backup.Run(ctx, lib, target, func(p backup.Progress) {
		w.s.update(p.Current == "", func(st *Status) {
			st.Backup.State = "copying"
			st.Backup.ToCopy, st.Backup.Done = p.Total, p.Done
			st.Backup.Bytes, st.Backup.BytesDone = p.Bytes, p.BytesDone
			st.Backup.Current = p.Current
		})
	})
	assets, _ := lib.DB.Assets()
	w.mu.Lock()
	w.backed = res.Backed
	w.mu.Unlock()
	w.s.update(true, func(st *Status) {
		b := &st.Backup
		b.Current = ""
		b.Backed, b.Total = len(res.Backed), len(assets)
		b.Failed = nil
		for _, f := range res.Failed {
			fv := FileView{Name: f.Path, Error: f.Err.Error(), Kind: "transfer"}
			var be *backup.Error
			if errors.As(f.Err, &be) {
				fv.Error, fv.Detail = be.Msg, be.Detail
				if be.Verification() {
					fv.Kind = "verification"
				}
			}
			b.Failed = append(b.Failed, fv)
		}
		switch {
		case errors.Is(err, backup.ErrUnavailable):
			b.State, b.Message = "unavailable", "Backup location unavailable. Reconnect your external drive or network storage to resume backup."
		case errors.Is(err, context.Canceled):
			b.State = "waiting"
		case err != nil:
			b.State, b.Message = "problem", err.Error()
		case len(res.Failed) > 0:
			b.State, b.Message = "problem", "Some files could not be backed up."
		default:
			b.State, b.Last = "ok", time.Now().Format(time.RFC3339)
		}
	})
}

// updateCardSafety decides whether the card can be formatted: every file on
// it must be in the library and in the backup, or deliberately deleted.
func (w *worker) updateCardSafety(backupOn bool) {
	w.mu.Lock()
	backed := 0
	safe := backupOn && len(w.decisions) > 0
	for _, d := range w.decisions {
		switch d.Action {
		case engine.SkipPresent, engine.SkipDuplicate:
			if w.backed[d.Key] {
				backed++
			} else {
				safe = false
			}
		case engine.SkipDeleted:
		default:
			safe = false
		}
	}
	w.mu.Unlock()
	w.s.update(true, func(st *Status) {
		st.Card.Backed, st.Card.Safe = backed, safe
	})
}
