// Package library manages the local photo library: file names, the .nivue
// state directory, partial downloads and reconciliation between the
// database and the files on disk.
package library

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/state"
)

// DefaultPattern names files by capture date and shutter count, so names
// are unique, sort by time, and RAW + JPEG pairs share a stem.
const DefaultPattern = "{yyyy}/{yyyy}-{mm}-{dd}/{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}"

const metaDir = ".nivue"

// Library is an open library directory.
type Library struct {
	Root    string
	Pattern string
	DB      *state.DB
	unlock  func()
}

// Open opens the library at root, creating its state directory, and takes
// an exclusive lock so two nivue processes never sync into it at once.
func Open(root, pattern string) (*Library, error) {
	if pattern == "" {
		pattern = DefaultPattern
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(root, metaDir, "partial"), 0o755); err != nil {
		return nil, err
	}
	unlock, err := lock(filepath.Join(root, metaDir, "lock"))
	if err != nil {
		return nil, fmt.Errorf("library %s is in use by another nivue process: %w", root, err)
	}
	db, err := state.Open(filepath.Join(root, metaDir, "state.db"))
	if err != nil {
		unlock()
		return nil, err
	}
	return &Library{Root: root, Pattern: pattern, DB: db, unlock: unlock}, nil
}

func (l *Library) Close() error {
	err := l.DB.Close()
	l.unlock()
	return err
}

// Abs converts a library-relative slash path to an OS path.
func (l *Library) Abs(rel string) string { return filepath.Join(l.Root, filepath.FromSlash(rel)) }

// PartialPath is where the download of an asset is staged.
func (l *Library) PartialPath(key string) string {
	return filepath.Join(l.Root, metaDir, "partial", key+".part")
}

// Name renders the pattern for an identity, without collision handling.
func (l *Library) Name(id media.Identity) string {
	t := id.Captured
	if t.Location() == time.UTC {
		t = t.In(time.Local) // movie headers carry UTC; name in local time
	}
	shutter := fmt.Sprintf("%04d", id.Shutter)
	r := strings.NewReplacer(
		"{yyyy}", t.Format("2006"), "{mm}", t.Format("01"), "{dd}", t.Format("02"),
		"{HH}", t.Format("15"), "{MM}", t.Format("04"), "{SS}", t.Format("05"),
		"{shutter}", shutter, "{serial}", id.Serial, "{kind}", string(id.Kind),
	)
	name := path.Clean(r.Replace(l.Pattern))
	if id.Derived() {
		name += "-edit" + id.Modified.In(t.Location()).Format("150405")
	}
	return name + "." + string(id.Kind)
}

// FreeName returns Name, or Name with a -2, -3 ... suffix when that path is
// taken on disk or in the database by another asset.
func (l *Library) FreeName(id media.Identity, taken map[string]bool) string {
	name := l.Name(id)
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		candidate := name
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d%s", stem, i, ext)
		}
		if taken[candidate] {
			continue
		}
		if _, err := os.Lstat(l.Abs(candidate)); errors.Is(err, fs.ErrNotExist) {
			return candidate
		}
	}
}

// Status is the result of reconciling the database with the files on disk.
type Status struct {
	Present map[string]state.Asset // key → asset whose file exists with the recorded size
	Missing map[string]state.Asset // key → asset whose file is gone or changed size
	Adopted int                    // files found on disk and added to the database
	Paths   map[string]bool        // every path in use, for FreeName
}

// Reconcile compares the database with the library on disk. Files with a
// known extension that the database does not know about are adopted:
// identified from their header, hashed and recorded. This repairs a crash
// between rename and commit, and picks up files copied in by hand.
func (l *Library) Reconcile() (*Status, error) {
	assets, err := l.DB.Assets()
	if err != nil {
		return nil, err
	}
	st := &Status{Present: map[string]state.Asset{}, Missing: map[string]state.Asset{}, Paths: map[string]bool{}}
	byPath := map[string]state.Asset{}
	for _, a := range assets {
		byPath[a.Path] = a
		st.Paths[a.Path] = true
	}
	onDisk := map[string]int64{}
	err = filepath.WalkDir(l.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == metaDir && filepath.Dir(p) == l.Root {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(l.Root, p)
		rel = filepath.ToSlash(rel)
		if !knownExt(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		onDisk[rel] = info.Size()
		st.Paths[rel] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, a := range assets {
		if size, ok := onDisk[a.Path]; ok && size == a.Size {
			st.Present[a.Key] = a
		} else {
			st.Missing[a.Key] = a
		}
	}
	for rel, size := range onDisk {
		if _, ok := byPath[rel]; ok {
			continue
		}
		a, err := l.identifyFile(rel, size)
		if err != nil {
			continue // not a camera file we understand; leave it alone
		}
		if prev, ok := assets[a.Key]; ok {
			if _, present := st.Present[a.Key]; present {
				continue // a second copy of an asset we already have
			}
			delete(st.Missing, prev.Key)
		}
		if err := l.DB.PutAsset(a); err != nil {
			return nil, err
		}
		st.Present[a.Key] = a
		st.Adopted++
	}
	return st, nil
}

func knownExt(p string) bool {
	switch strings.ToUpper(path.Ext(p)) {
	case ".NEF", ".JPG", ".JPEG", ".HIF", ".HEIF", ".MOV", ".MP4":
		return true
	}
	return false
}

func (l *Library) identifyFile(rel string, size int64) (state.Asset, error) {
	f, err := os.Open(l.Abs(rel))
	if err != nil {
		return state.Asset{}, err
	}
	defer f.Close()
	head := make([]byte, media.HeaderSize)
	n, _ := io.ReadFull(f, head)
	id, err := media.Identify(head[:n])
	if err != nil {
		return state.Asset{}, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return state.Asset{}, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return state.Asset{}, err
	}
	return state.Asset{
		Key: id.Key(uint64(size)), ID: id, Size: size,
		SHA256: hex.EncodeToString(h.Sum(nil)), Path: rel, AddedAt: time.Now(),
	}, nil
}
