package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Klinola/nivue/internal/library"
	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/state"
)

func setup(t *testing.T, files map[string]string) (*library.Library, string) {
	t.Helper()
	lib, err := library.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	for rel, body := range files {
		p := lib.Abs(rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
		sum := sha256.Sum256([]byte(body))
		lib.DB.PutAsset(state.Asset{Key: "k-" + rel, ID: media.Identity{Kind: media.JPG}, Size: int64(len(body)),
			SHA256: hex.EncodeToString(sum[:]), Path: rel})
	}
	return lib, t.TempDir()
}

func TestRunCopiesAndVerifies(t *testing.T) {
	lib, target := setup(t, map[string]string{"2026/a.JPG": "aaaa", "2026/b.NEF": "bbbbbb"})
	ctx := context.Background()

	res, err := Run(ctx, lib, target, nil)
	if err != nil || res.Copied != 2 || len(res.Backed) != 2 {
		t.Fatalf("first run %+v, %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(target, "2026", "b.NEF")); string(b) != "bbbbbb" {
		t.Fatalf("copy content %q", b)
	}

	res, _ = Run(ctx, lib, target, nil)
	if res.Copied != 0 || len(res.Backed) != 2 {
		t.Fatalf("second run copied again: %+v", res)
	}

	os.Remove(filepath.Join(target, "2026", "a.JPG"))
	res, _ = Run(ctx, lib, target, nil)
	if res.Copied != 1 {
		t.Fatalf("missing copy not restored: %+v", res)
	}
}

func TestRunRefusesCorruptSource(t *testing.T) {
	lib, target := setup(t, map[string]string{"a.JPG": "good"})
	os.WriteFile(lib.Abs("a.JPG"), []byte("evil"), 0o644) // same size, other bytes
	res, err := Run(context.Background(), lib, target, nil)
	if err != nil || res.Copied != 0 || len(res.Failed) != 1 || res.Backed["k-a.JPG"] {
		t.Fatalf("%+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(target, "a.JPG")); !os.IsNotExist(err) {
		t.Fatal("corrupt file was backed up")
	}
}

func TestRunUnavailableAndInsideLibrary(t *testing.T) {
	lib, _ := setup(t, map[string]string{"a.JPG": "x"})
	_, err := Run(context.Background(), lib, filepath.Join(t.TempDir(), "unplugged"), nil)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing target: %v", err)
	}
	inside := lib.Abs("backup")
	os.MkdirAll(inside, 0o755)
	if _, err := Run(context.Background(), lib, inside, nil); err == nil {
		t.Fatal("backup inside the library accepted")
	}
}
