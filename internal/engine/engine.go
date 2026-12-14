package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/library"
	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/ptp"
	"github.com/Klinola/nivue/internal/state"
)

// Reporter receives progress. Implementations must be quick; they run on
// the sync goroutine.
type Reporter interface {
	Connected(model, serial string)
	CameraStatus(camera.Status)
	Listed(files int)
	// Card reports what the run decided for every file on the camera.
	Card(decisions []Decision)
	Planned(jobs []Item, skipped map[string]int)
	FileStarted(it Item, index, total int)
	FileProgress(it Item, done uint64)
	FileDone(it Item, path string, elapsed time.Duration)
	FileFailed(it Item, err error)
	Retrying(err error, wait time.Duration)
}

// Dialer opens a session with the camera. It is called again after a
// connection error.
type Dialer func(ctx context.Context) (camera.Camera, error)

// Engine syncs one camera into one library.
type Engine struct {
	Lib    *library.Library
	Dial   Dialer
	Opt    Options
	Report Reporter

	cam     camera.Camera
	backoff time.Duration // first retry delay; tests shorten it
}

// Result summarises a run.
type Result struct {
	Found, Copied, Failed int
	Skipped               map[string]int
}

const (
	maxAttempts = 3
	maxBackoff  = time.Minute
)

// Run performs one sync: reconcile the library, list the camera, plan and
// copy. The camera session is closed before Run returns.
func (e *Engine) Run(ctx context.Context) (res Result, err error) {
	defer e.disconnect()

	st, err := e.Lib.Reconcile()
	if err != nil {
		return res, fmt.Errorf("library: %w", err)
	}
	if err := e.connect(ctx); err != nil {
		return res, err
	}
	runID, err := e.Lib.DB.StartRun(e.cam.Model() + " " + e.cam.Serial())
	if err != nil {
		return res, err
	}
	defer func() {
		note := ""
		if err != nil {
			note = err.Error()
		}
		e.Lib.DB.FinishRun(state.Run{ID: runID, Found: res.Found, Copied: res.Copied, Failed: res.Failed, Note: note})
	}()

	items, err := e.snapshot(ctx)
	if err != nil {
		return res, err
	}
	res.Found = len(items)
	jobs, skipped, all := plan(items, st, e.Opt)
	res.Skipped = skipped
	e.Report.Card(all)
	e.Report.Planned(jobs, skipped)
	if e.Opt.DryRun {
		return res, nil
	}

	for i, it := range jobs {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		e.Report.FileStarted(it, i+1, len(jobs))
		start := time.Now()
		var path string
		err := e.withRetry(ctx, func() (err error) {
			path, err = e.copy(it, st)
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.Failed++
			e.Report.FileFailed(it, err)
			continue
		}
		res.Copied++
		e.Report.FileDone(it, path, time.Since(start))
	}
	return res, nil
}

func (e *Engine) connect(ctx context.Context) error {
	if e.cam != nil {
		return nil
	}
	cam, err := e.Dial(ctx)
	if err != nil {
		return err
	}
	e.cam = cam
	e.Report.Connected(cam.Model(), cam.Serial())
	if st, err := cam.Status(); err == nil {
		e.Report.CameraStatus(st)
	}
	return nil
}

func (e *Engine) disconnect() {
	if e.cam != nil {
		e.cam.Close()
		e.cam = nil
	}
}

// identityVersion prefixes cached fingerprints. Bump it whenever
// media.Identity or its Key changes, so stale cached identities are re-read.
const identityVersion = "2:"

// snapshot lists the camera and resolves each file's identity, from the
// fingerprint cache or by reading its header.
func (e *Engine) snapshot(ctx context.Context) ([]Item, error) {
	entries, err := e.cam.List()
	if err != nil {
		return nil, err
	}
	e.Report.Listed(len(entries))
	serial := e.cam.Serial() // the session may be replaced below; the body is not
	items := make([]Item, 0, len(entries))
	for _, en := range entries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fp := identityVersion + en.Fingerprint(serial)
		seen, ok, err := e.Lib.DB.LookupSeen(fp)
		if err != nil {
			return nil, err
		}
		if ok {
			items = append(items, Item{Entry: en, ID: seen.ID, Key: seen.Key})
			continue
		}
		var head bytes.Buffer
		err = e.withRetry(ctx, func() error {
			head.Reset()
			return e.cam.Read(en.Handle, 0, min(en.Size, media.HeaderSize), &head)
		})
		if err != nil {
			return nil, fmt.Errorf("reading header of %08X: %w", en.Handle, err)
		}
		id, err := media.Identify(head.Bytes())
		if err != nil {
			continue // not a media file we handle
		}
		if id.Serial == "" {
			id.Serial = serial // movies carry no serial in their header
		}
		if id.Captured.IsZero() {
			id.Captured = en.Hint
		}
		key := id.Key(en.Size)
		if err := e.Lib.DB.PutSeen(state.Seen{Fingerprint: fp, Key: key, ID: id}); err != nil {
			return nil, err
		}
		items = append(items, Item{Entry: en, ID: id, Key: key})
	}
	return items, nil
}

// withRetry runs op, reconnecting with backoff after transport errors.
// Errors from the camera refusing an operation are returned at once.
func (e *Engine) withRetry(ctx context.Context, op func() error) error {
	backoff := e.backoff
	if backoff == 0 {
		backoff = time.Second
	}
	var err error
	for attempt := 1; ; attempt++ {
		if err = e.connect(ctx); err == nil {
			if err = op(); err == nil || !isTransport(err) {
				return err
			}
			e.disconnect()
		}
		if attempt == maxAttempts || ctx.Err() != nil {
			return err
		}
		e.Report.Retrying(err, backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// isTransport reports whether err came from the connection rather than
// from the camera refusing an operation.
func isTransport(err error) bool {
	var pe *ptp.Error
	return !errors.As(err, &pe) && !errors.Is(err, ErrVerify)
}

// ErrVerify marks a download that arrived but failed its checks.
var ErrVerify = errors.New("verification failed")

// copy downloads a file into its partial path, verifies it and moves it
// into the library. A partial file from an earlier attempt is resumed.
func (e *Engine) copy(it Item, st *library.Status) (string, error) {
	part := e.Lib.PartialPath(it.Key)
	h := sha256.New()
	offset, err := resumeOffset(part, it.Entry.Size, h)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", err
	}
	w := &progressWriter{w: io.MultiWriter(f, h), it: it, done: offset, r: e.Report}
	chunk := e.Opt.Chunk
	if chunk == 0 {
		chunk = DefaultChunk
	}
	for w.done < it.Entry.Size {
		before := w.done
		err = e.cam.Read(it.Entry.Handle, w.done, min(chunk, it.Entry.Size-w.done), w)
		if err == nil && w.done == before {
			err = fmt.Errorf("camera returned no data at offset %d", w.done)
		}
		if err != nil {
			f.Close()
			return "", err
		}
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}

	if err := e.verify(part, it); err != nil {
		os.Remove(part) // start over next time rather than resume bad data
		return "", fmt.Errorf("%w: %v", ErrVerify, err)
	}

	rel := e.Lib.FreeName(it.ID, st.Paths)
	dst := e.Lib.Abs(rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(part, dst); err != nil {
		return "", err
	}
	st.Paths[rel] = true
	a := state.Asset{Key: it.Key, ID: it.ID, Size: int64(it.Entry.Size),
		SHA256: hex.EncodeToString(h.Sum(nil)), Path: rel, AddedAt: time.Now()}
	if err := e.Lib.DB.PutAsset(a); err != nil {
		return rel, err // the next Reconcile adopts the file
	}
	st.Present[it.Key] = a
	return rel, nil
}

// resumeOffset returns how much of a partial file can be kept, feeding the
// kept bytes into h. A partial file larger than the object is discarded.
func resumeOffset(part string, size uint64, h hash.Hash) (uint64, error) {
	f, err := os.Open(part)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if uint64(st.Size()) > size {
		f.Close()
		return 0, os.Truncate(part, 0)
	}
	n, err := io.Copy(h, f)
	return uint64(n), err
}

// verify checks a completed download: exact size, intact structure, and
// the same identity as planned.
func (e *Engine) verify(path string, it Item) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if uint64(fi.Size()) != it.Entry.Size {
		return fmt.Errorf("size %d, camera reported %d", fi.Size(), it.Entry.Size)
	}
	if err := media.Verify(path, it.ID.Kind); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, media.HeaderSize)
	n, _ := io.ReadFull(f, head)
	id, err := media.Identify(head[:n])
	if err != nil {
		return err
	}
	if id.Serial == "" {
		id.Serial = it.ID.Serial
	}
	if id.Captured.IsZero() {
		id.Captured = it.ID.Captured
	}
	if k := id.Key(it.Entry.Size); k != it.Key {
		return fmt.Errorf("identity %s, expected %s", k, it.Key)
	}
	return nil
}

type progressWriter struct {
	w    io.Writer
	it   Item
	done uint64
	r    Reporter
	last time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += uint64(n)
	if now := time.Now(); now.Sub(p.last) > 200*time.Millisecond || p.done == p.it.Entry.Size {
		p.last = now
		p.r.FileProgress(p.it, p.done)
	}
	return n, err
}
