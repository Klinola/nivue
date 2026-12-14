// Package backup keeps a second, verified copy of a library in another
// folder, such as an external drive or a network share. The copy mirrors
// the library's layout, so it is usable without nivue.
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Klinola/nivue/internal/library"
	"github.com/Klinola/nivue/internal/state"
)

// ErrUnavailable means the backup location cannot be reached right now, for
// example an unplugged drive or a sleeping NAS.
var ErrUnavailable = errors.New("backup location not available")

// Progress is reported while a pass runs.
type Progress struct {
	Total, Done      int // files needing a copy in this pass
	Bytes, BytesDone int64
	Current          string // library-relative path being copied
}

// Result summarises a pass.
type Result struct {
	Copied  int
	Failed  []Failure
	Backed  map[string]bool // asset keys with a verified copy after the pass
	Pending int             // files still without a verified copy
}

// Failure is a file that could not be backed up.
type Failure struct {
	Path string
	Err  error
}

// Error is a failure with a message for people and optional technical
// detail.
type Error struct {
	Msg    string
	Detail string
}

func (e *Error) Error() string {
	if e.Detail == "" {
		return e.Msg
	}
	return e.Msg + " (" + e.Detail + ")"
}

// Verification reports whether the failure was a failed integrity check.
func (e *Error) Verification() bool { return e.Msg == msgReadBack || e.Msg == msgSource }

const (
	msgSource   = "The library file no longer matches the original imported file."
	msgReadBack = "Backup verification failed. Check your backup storage."
)

// Run brings the backup at target up to date with the library: every file
// in the library gets a copy at the same relative path, verified by reading
// it back. Files already recorded as copied are checked to still exist,
// not re-hashed; use Verify for that.
func Run(ctx context.Context, lib *library.Library, target string, report func(Progress)) (Result, error) {
	res := Result{Backed: map[string]bool{}}
	if target == "" {
		return res, errors.New("no backup location set")
	}
	if fi, err := os.Stat(target); err != nil || !fi.IsDir() {
		return res, fmt.Errorf("%w: %s", ErrUnavailable, target)
	}
	if same, _ := sameDir(lib.Root, target); same {
		return res, errors.New("the backup location is the library itself")
	}
	assets, err := lib.DB.Assets()
	if err != nil {
		return res, err
	}
	copies, err := lib.DB.Copies(target)
	if err != nil {
		return res, err
	}

	var todo []state.Asset
	for key, a := range assets {
		if c, ok := copies[key]; ok && c.SHA256 == a.SHA256 && c.Path == a.Path {
			if fi, err := os.Stat(filepath.Join(target, filepath.FromSlash(c.Path))); err == nil && fi.Size() == a.Size {
				res.Backed[key] = true
				continue
			}
			lib.DB.DropCopy(key, target) // gone or changed on the backup
		}
		if _, err := os.Stat(lib.Abs(a.Path)); err != nil {
			continue // not in the library any more; nothing to copy from
		}
		todo = append(todo, a)
	}
	// Oldest first: those have been on the card longest.
	sort.Slice(todo, func(i, j int) bool { return todo[i].ID.Captured.Before(todo[j].ID.Captured) })

	p := Progress{Total: len(todo)}
	for _, a := range todo {
		p.Bytes += a.Size
	}
	for _, a := range todo {
		if err := ctx.Err(); err != nil {
			res.Pending = len(todo) - p.Done
			return res, err
		}
		p.Current = a.Path
		if report != nil {
			report(p)
		}
		if err := copyOne(lib, target, a); err != nil {
			if errors.Is(err, ErrUnavailable) {
				res.Pending = len(todo) - p.Done
				return res, err
			}
			res.Failed = append(res.Failed, Failure{Path: a.Path, Err: err})
		} else {
			res.Copied++
			res.Backed[a.Key] = true
		}
		p.Done++
		p.BytesDone += a.Size
	}
	p.Current = ""
	if report != nil {
		report(p)
	}
	res.Pending = len(res.Failed)
	return res, nil
}

// copyOne copies an asset into the backup through a partial file, checks
// the source against the hash recorded at import, reads the copy back to
// verify it, and records it.
func copyOne(lib *library.Library, target string, a state.Asset) error {
	dst := filepath.Join(target, filepath.FromSlash(a.Path))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		if _, serr := os.Stat(target); serr != nil {
			return fmt.Errorf("%w: %v", ErrUnavailable, serr)
		}
		return err
	}
	src, err := os.Open(lib.Abs(a.Path))
	if err != nil {
		return err
	}
	defer src.Close()

	part := dst + ".nivue-part"
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), src)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(part)
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != a.SHA256 {
		os.Remove(part)
		return &Error{Msg: msgSource, Detail: fmt.Sprintf("SHA-256: %s\nExpected SHA-256: %s", got, a.SHA256)}
	}
	sum, err := hashFile(part)
	if err != nil {
		os.Remove(part)
		return err
	}
	if sum != a.SHA256 {
		os.Remove(part)
		return &Error{Msg: msgReadBack, Detail: fmt.Sprintf("SHA-256: %s\nExpected SHA-256: %s", sum, a.SHA256)}
	}
	if fi, err := os.Stat(dst); err == nil {
		if fi.Size() == a.Size {
			if s, _ := hashFile(dst); s == a.SHA256 {
				os.Remove(part) // an identical file is already there
				return lib.DB.PutCopy(state.Copy{Key: a.Key, Target: target, Path: a.Path, SHA256: a.SHA256, Verified: time.Now()})
			}
		}
		os.Remove(part)
		return &Error{Msg: fmt.Sprintf("A different file already exists at %s.", dst)}
	}
	if err := os.Rename(part, dst); err != nil {
		os.Remove(part)
		return err
	}
	return lib.DB.PutCopy(state.Copy{Key: a.Key, Target: target, Path: a.Path, SHA256: a.SHA256, Verified: time.Now()})
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sameDir reports whether two paths name the same directory, or b lies
// inside a.
func sameDir(a, b string) (bool, error) {
	aa, err := filepath.Abs(a)
	if err != nil {
		return false, err
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(aa, bb)
	if err != nil {
		return false, nil
	}
	return rel == "." || filepath.IsLocal(rel), nil
}
