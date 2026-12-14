package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/library"
	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/media/mediatest"
	"github.com/Klinola/nivue/internal/ptp"
	"github.com/Klinola/nivue/internal/state"
)

type fakeFile struct {
	storage uint32
	data    []byte
	hint    time.Time
}

// fakeCam serves files from memory. Each offset in failAt makes the first
// read of handle failOn that crosses it deliver the bytes before it and then
// fail like a dropped connection.
type fakeCam struct {
	files   map[uint32]fakeFile
	failOn  uint32
	failAt  []uint64
	corrupt map[uint32]bool // flip a byte in every read
	reads   int
	closed  bool
}

var errDropped = errors.New("connection reset")

func (c *fakeCam) Model() string  { return "Z f" }
func (c *fakeCam) Serial() string { return "1000001" }
func (c *fakeCam) Close() error   { c.closed = true; return nil }
func (c *fakeCam) Status() (camera.Status, error) {
	return camera.Status{Battery: 80, Storages: []camera.Storage{{ID: 0x10001, Label: "Slot 1", Capacity: 32e9, Free: 20e9}}}, nil
}

func (c *fakeCam) List() ([]camera.Entry, error) {
	var out []camera.Entry
	for h, f := range c.files {
		out = append(out, camera.Entry{Storage: f.storage, Handle: h, Size: uint64(len(f.data)), Hint: f.hint})
	}
	return out, nil
}

func (c *fakeCam) Read(h uint32, off, n uint64, w io.Writer) error {
	f, ok := c.files[h]
	if !ok {
		return &ptp.Error{Op: 0x9431, Code: ptp.RespInvalidObjectHandle}
	}
	c.reads++
	end := min(off+n, uint64(len(f.data)))
	chunk := append([]byte(nil), f.data[off:end]...)
	if c.corrupt[h] && len(chunk) > 0 {
		chunk[len(chunk)-1] ^= 0xFF
	}
	if h == c.failOn && len(c.failAt) > 0 && off <= c.failAt[0] && c.failAt[0] < end {
		at := c.failAt[0]
		c.failAt = c.failAt[1:]
		w.Write(chunk[:at-off])
		return errDropped
	}
	_, err := w.Write(chunk)
	return err
}

type nopReport struct{ retries int }

func (*nopReport) Connected(string, string)             {}
func (*nopReport) CameraStatus(camera.Status)           {}
func (*nopReport) Card([]Decision)                      {}
func (*nopReport) Listed(int)                           {}
func (*nopReport) Planned([]Item, map[string]int)       {}
func (*nopReport) FileStarted(Item, int, int)           {}
func (*nopReport) FileProgress(Item, uint64)            {}
func (*nopReport) FileDone(Item, string, time.Duration) {}
func (*nopReport) FileFailed(Item, error)               {}
func (r *nopReport) Retrying(error, time.Duration)      { r.retries++ }

var zone = time.FixedZone("+08:00", 8*3600)

func shot(n int) time.Time { return time.Date(2026, 12, 14, 10, 0, n, 0, zone) }

func newEngine(t *testing.T, cam *fakeCam) (*Engine, *nopReport, *int) {
	t.Helper()
	lib, err := library.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	dials := 0
	rep := &nopReport{}
	e := &Engine{
		Lib: lib, Report: rep, Opt: Options{Chunk: 1000}, backoff: time.Millisecond,
		Dial: func(context.Context) (camera.Camera, error) {
			dials++
			cam.closed = false
			return cam, nil
		},
	}
	return e, rep, &dials
}

func run(t *testing.T, e *Engine) Result {
	t.Helper()
	res, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSyncCopiesThenSkips(t *testing.T) {
	cam := &fakeCam{files: map[uint32]fakeFile{
		0x09190001: {0x10001, mediatest.NEF("1000001", 1, shot(1), 5000), shot(1)},
		0x29190001: {0x10001, mediatest.JPEG("1000001", 1, shot(1), 3000), shot(1)},
		0x29190002: {0x10001, mediatest.JPEG("1000001", 2, shot(2), 3000), shot(2)},
	}}
	e, _, _ := newEngine(t, cam)
	res := run(t, e)
	if res.Found != 3 || res.Copied != 3 || res.Failed != 0 {
		t.Fatalf("first run %+v", res)
	}
	for _, p := range []string{
		"2026/2026-12-14/20261214-100001-0001.NEF",
		"2026/2026-12-14/20261214-100001-0001.JPG",
		"2026/2026-12-14/20261214-100002-0002.JPG",
	} {
		if _, err := os.Stat(e.Lib.Abs(p)); err != nil {
			t.Fatal(err)
		}
	}
	if !cam.closed {
		t.Error("session left open")
	}

	reads := cam.reads
	res = run(t, e)
	if res.Copied != 0 || res.Skipped[SkipPresent] != 3 {
		t.Fatalf("second run %+v", res)
	}
	if cam.reads != reads {
		t.Errorf("second run read %d times; fingerprint cache should avoid header reads", cam.reads-reads)
	}
}

func TestSyncBackupSlotAndNewCard(t *testing.T) {
	same := mediatest.JPEG("1000001", 5, shot(5), 2000)
	cam := &fakeCam{files: map[uint32]fakeFile{
		0x29190005: {0x10001, same, shot(5)},
		0x29190006: {0x20001, same, shot(5)}, // backup copy in slot 2
	}}
	e, _, _ := newEngine(t, cam)
	res := run(t, e)
	if res.Copied != 1 || res.Skipped[SkipDuplicate] != 1 {
		t.Fatalf("backup slots %+v", res)
	}

	// New card: file numbering restarted, so the same handle now holds a
	// different photo. It must be copied, not mistaken for the old one.
	cam.files = map[uint32]fakeFile{
		0x29190005: {0x10001, mediatest.JPEG("1000001", 900, shot(30), 2100), shot(30)},
	}
	res = run(t, e)
	if res.Copied != 1 {
		t.Fatalf("new card %+v", res)
	}
}

func TestSyncDeletedLocally(t *testing.T) {
	cam := &fakeCam{files: map[uint32]fakeFile{
		0x29190001: {0x10001, mediatest.JPEG("1000001", 1, shot(1), 2000), shot(1)},
	}}
	e, _, _ := newEngine(t, cam)
	run(t, e)
	if err := os.Remove(e.Lib.Abs("2026/2026-12-14/20261214-100001-0001.JPG")); err != nil {
		t.Fatal(err)
	}
	if res := run(t, e); res.Copied != 0 || res.Skipped[SkipDeleted] != 1 {
		t.Fatalf("default policy restored a deleted file: %+v", res)
	}
	e.Opt.RestoreMissing = true
	if res := run(t, e); res.Copied != 1 {
		t.Fatalf("restore policy %+v", res)
	}
}

func TestSyncResumesAfterDrop(t *testing.T) {
	data := mediatest.NEF("1000001", 7, shot(7), 10_000)
	// The first drop hits the header read, the second the download.
	cam := &fakeCam{failOn: 0x09190007, failAt: []uint64{6500, 6500}, files: map[uint32]fakeFile{
		0x09190007: {0x10001, data, shot(7)},
	}}
	e, rep, dials := newEngine(t, cam)
	e.Opt.Chunk = 4000
	res := run(t, e)
	if res.Copied != 1 || rep.retries != 2 || *dials != 3 {
		t.Fatalf("res %+v retries %d dials %d", res, rep.retries, *dials)
	}
	got, _ := os.ReadFile(e.Lib.Abs("2026/2026-12-14/20261214-100007-0007.NEF"))
	if string(got) != string(data) {
		t.Fatal("resumed file differs from camera file")
	}
	assets, _ := e.Lib.DB.Assets()
	sum := sha256.Sum256(data)
	if a := assets["1000001-7-NEF"]; a.SHA256 != hex.EncodeToString(sum[:]) || a.Size != int64(len(data)) {
		t.Fatalf("asset %+v", a)
	}
}

func TestSyncRejectsCorruptDownload(t *testing.T) {
	cam := &fakeCam{
		files:   map[uint32]fakeFile{0x29190001: {0x10001, mediatest.JPEG("1000001", 1, shot(1), 3000), shot(1)}},
		corrupt: map[uint32]bool{0x29190001: true}, // breaks the JPEG EOI marker
	}
	e, _, _ := newEngine(t, cam)
	res := run(t, e)
	if res.Copied != 0 || res.Failed != 1 {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(e.Lib.PartialPath("1000001-1-JPG")); !os.IsNotExist(err) {
		t.Error("corrupt partial file kept")
	}
}

func TestPlanKindsAndOrder(t *testing.T) {
	st := &library.Status{Present: map[string]state.Asset{}, Missing: map[string]state.Asset{}}
	items := []Item{
		{Key: "a", ID: media.Identity{Kind: media.MOV, Captured: shot(9)}},
		{Key: "b", ID: media.Identity{Kind: media.NEF, Captured: shot(1)}},
		{Key: "c", ID: media.Identity{Kind: media.NEF, Captured: shot(5)}},
	}
	jobs, skipped := Plan(items, st, Options{Kinds: map[media.Kind]bool{media.NEF: true}})
	if fmt.Sprint(keys(jobs)) != "[c b]" || skipped[SkipKind] != 1 {
		t.Fatalf("jobs %v skipped %v", keys(jobs), skipped)
	}
}

func keys(items []Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Key)
	}
	return out
}

func TestSyncInCameraDerivatives(t *testing.T) {
	// A shot and two resized copies made in camera: same shutter count and
	// capture time, different files. All three must be copied.
	cam := &fakeCam{files: map[uint32]fakeFile{
		0x29190104: {0x10001, mediatest.JPEG("1000001", 262, shot(17), 5000), shot(17)},
		0x29190105: {0x10001, mediatest.DerivedJPEG("1000001", 262, shot(17), shot(41), 2000), shot(41)},
		0x29190106: {0x10001, mediatest.DerivedJPEG("1000001", 262, shot(17), shot(58), 1500), shot(58)},
	}}
	e, _, _ := newEngine(t, cam)
	res := run(t, e)
	if res.Copied != 3 || res.Skipped[SkipDuplicate] != 0 {
		t.Fatalf("%+v", res)
	}
	for _, p := range []string{
		"2026/2026-12-14/20261214-100017-0262.JPG",
		"2026/2026-12-14/20261214-100017-0262-edit100041.JPG",
		"2026/2026-12-14/20261214-100017-0262-edit100058.JPG",
	} {
		if _, err := os.Stat(e.Lib.Abs(p)); err != nil {
			t.Error(err)
		}
	}
}

func TestDecideOnlyPicked(t *testing.T) {
	st := &library.Status{
		Present: map[string]state.Asset{"in": {Key: "in", Size: 10, Path: "a/in.NEF"}},
		Missing: map[string]state.Asset{"gone": {Key: "gone"}},
	}
	mk := func(key string, kind media.Kind) Item {
		return Item{Key: key, ID: media.Identity{Kind: kind}, Entry: camera.Entry{Size: 10}}
	}
	items := []Item{mk("in", media.NEF), mk("gone", media.JPG), mk("mov", media.MOV), mk("other", media.NEF)}
	opt := Options{Kinds: map[media.Kind]bool{media.NEF: true}, Only: map[string]bool{"gone": true, "mov": true, "in": true}}
	got := map[string]string{}
	for _, d := range Decide(items, st, opt) {
		got[d.Key] = d.Action
	}
	want := map[string]string{"in": SkipPresent, "gone": Copy, "mov": Copy, "other": SkipNotPicked}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
