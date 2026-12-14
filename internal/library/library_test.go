package library

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/state"
)

func open(t *testing.T) *Library {
	t.Helper()
	l, err := Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

var zone = time.FixedZone("+08:00", 8*3600)

func TestName(t *testing.T) {
	l := &Library{Pattern: DefaultPattern}
	id := media.Identity{Kind: media.NEF, Serial: "1", Shutter: 444,
		Captured: time.Date(2026, 12, 14, 20, 9, 56, 0, zone)}
	if got := l.Name(id); got != "2026/2026-12-14/20261214-200956-0444.NEF" {
		t.Fatal(got)
	}
}

func TestFreeName(t *testing.T) {
	l := open(t)
	id := media.Identity{Kind: media.JPG, Shutter: 1, Captured: time.Date(2026, 1, 2, 3, 4, 5, 0, zone)}
	name := l.Name(id)
	if got := l.FreeName(id, nil); got != name {
		t.Fatal(got)
	}
	os.MkdirAll(filepath.Dir(l.Abs(name)), 0o755)
	os.WriteFile(l.Abs(name), []byte("x"), 0o644)
	taken := map[string]bool{"2026/2026-01-02/20260102-030405-0001-2.JPG": true}
	if got := l.FreeName(id, taken); got != "2026/2026-01-02/20260102-030405-0001-3.JPG" {
		t.Fatal(got)
	}
}

func TestLock(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, ""); err == nil {
		t.Fatal("second Open succeeded while locked")
	}
	l.Close()
	l2, err := Open(dir, "")
	if err != nil {
		t.Fatalf("reopen after close: %v", err)
	}
	l2.Close()
}

func TestReconcile(t *testing.T) {
	l := open(t)
	write := func(rel string, b []byte) {
		os.MkdirAll(filepath.Dir(l.Abs(rel)), 0o755)
		if err := os.WriteFile(l.Abs(rel), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// present: recorded and on disk with the right size
	write("a/present.JPG", []byte("0123456789"))
	l.DB.PutAsset(state.Asset{Key: "k-present", ID: media.Identity{Kind: media.JPG}, Size: 10, Path: "a/present.JPG"})
	// missing: recorded, deleted from disk
	l.DB.PutAsset(state.Asset{Key: "k-missing", ID: media.Identity{Kind: media.JPG}, Size: 10, Path: "a/gone.JPG"})
	// changed: recorded with another size
	write("a/changed.JPG", []byte("short"))
	l.DB.PutAsset(state.Asset{Key: "k-changed", ID: media.Identity{Kind: media.JPG}, Size: 10, Path: "a/changed.JPG"})
	// unknown file: a JPEG without EXIF gets adopted
	write("b/new.JPG", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 2, 0xFF, 0xD9})
	// not a camera file: ignored
	write("b/notes.txt", []byte("hello"))
	// the state directory is never scanned
	write(".nivue/partial/x.JPG", []byte{0xFF, 0xD8, 0xFF})

	st, err := l.Reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Present["k-present"]; !ok {
		t.Error("present asset not present")
	}
	if _, ok := st.Missing["k-missing"]; !ok {
		t.Error("deleted asset not missing")
	}
	if _, ok := st.Missing["k-changed"]; !ok {
		t.Error("resized asset not missing")
	}
	if st.Adopted != 1 || len(st.Present) != 2 {
		t.Errorf("adopted %d, present %d", st.Adopted, len(st.Present))
	}
	// A second reconcile adopts nothing new.
	st, _ = l.Reconcile()
	if st.Adopted != 0 {
		t.Errorf("re-adopted %d", st.Adopted)
	}
}
