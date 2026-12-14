package state

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Klinola/nivue/internal/media"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 14, 20, 9, 56, 100_000_000, time.UTC)
	a := Asset{Key: "1-444-NEF", ID: media.Identity{Kind: media.NEF, Serial: "1", Shutter: 444, Captured: when},
		Size: 10, SHA256: "ab", Path: "x/y.NEF", AddedAt: when}
	if err := db.PutAsset(a); err != nil {
		t.Fatal(err)
	}
	a.Path = "x/z.NEF" // same key replaces
	if err := db.PutAsset(a); err != nil {
		t.Fatal(err)
	}
	if err := db.PutSeen(Seen{Fingerprint: "fp", Key: a.Key, ID: a.ID}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	all, err := db.Assets()
	if err != nil || len(all) != 1 || all[a.Key].Path != "x/z.NEF" || !all[a.Key].ID.Captured.Equal(when) {
		t.Fatalf("assets %+v, %v", all, err)
	}
	s, ok, err := db.LookupSeen("fp")
	if err != nil || !ok || s.Key != a.Key || s.ID.Shutter != 444 {
		t.Fatalf("seen %+v %v %v", s, ok, err)
	}
	if _, ok, _ := db.LookupSeen("other"); ok {
		t.Fatal("unknown fingerprint found")
	}
	id, _ := db.StartRun("Z_f")
	db.FinishRun(Run{ID: id, Found: 3, Copied: 2})
	runs, _ := db.LastRuns(5)
	if len(runs) != 1 || runs[0].Copied != 2 || runs[0].Finished.IsZero() {
		t.Fatalf("runs %+v", runs)
	}
}
