package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Klinola/nivue/internal/engine"
	"github.com/Klinola/nivue/internal/media"
)

// shootGap splits the card into shoots: a longer pause between two captures
// starts a new one.
const shootGap = 90 * time.Minute

// CardShoot is a run of captures without a long pause.
type CardShoot struct {
	ID    string     `json:"id"`
	Start string     `json:"start"` // RFC 3339
	End   string     `json:"end"`
	Shots []CardShot `json:"shots"`
	New   int        `json:"new"`
}

// CardShot is one capture: a RAW + JPEG pair, a single file, a movie, or an
// in-camera derivative.
type CardShot struct {
	ID      string   `json:"id"`
	Time    string   `json:"time"` // RFC 3339
	Kinds   string   `json:"kinds"`
	Keys    []string `json:"keys"`
	Size    uint64   `json:"size"`
	Shutter uint32   `json:"shutter"`
	Derived bool     `json:"derived"`
	// State is new, library, deleted (removed from the library before),
	// excluded (kind not copied) or picked (queued for import).
	State string `json:"state"`
	Thumb string `json:"thumb"` // key to ask /cardthumb for
}

// CardList is what the card browser shows.
type CardList struct {
	Ready  bool        `json:"ready"` // false until the camera has been read once
	Read   string      `json:"read"`  // when the card was last read
	Shoots []CardShoot `json:"shoots"`
}

// cardList groups the engine's decisions into shoots and shots.
func cardList(decisions []engine.Decision, picked map[string]bool, read time.Time) CardList {
	type acc struct {
		shot CardShot
		at   time.Time
		kind []string
		ds   []engine.Decision
	}
	shots := map[string]*acc{}
	var order []string
	for _, d := range decisions {
		id := d.Key
		if d.ID.Shutter != 0 {
			id = fmt.Sprintf("%s-%d-%d", d.ID.Serial, d.ID.Shutter, d.ID.Modified.UnixNano())
		}
		a := shots[id]
		if a == nil {
			a = &acc{shot: CardShot{ID: id, Shutter: d.ID.Shutter, Derived: d.ID.Derived()}, at: d.Captured()}
			shots[id] = a
			order = append(order, id)
		}
		a.shot.Keys = append(a.shot.Keys, d.Key)
		a.shot.Size += d.Entry.Size
		a.kind = append(a.kind, string(d.ID.Kind))
		st := stateOf(d.Action)
		if picked[d.Key] && d.Action != engine.SkipPresent {
			st = "picked"
		}
		a.shot.State = mergeState(a.shot.State, st)
		a.ds = append(a.ds, d)
	}
	list := make([]*acc, 0, len(order))
	for _, id := range order {
		a := shots[id]
		sort.Sort(sort.Reverse(sort.StringSlice(a.kind))) // NEF before JPG
		a.shot.Kinds = strings.Join(a.kind, "+")
		a.shot.Time = a.at.Format(time.RFC3339)
		a.shot.Thumb = thumbSource(a.ds)
		list = append(list, a)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].at.After(list[j].at) })

	out := CardList{Ready: true, Read: read.Format(time.RFC3339)}
	var cur *CardShoot
	var last time.Time
	for _, a := range list {
		if cur == nil || last.Sub(a.at) > shootGap {
			out.Shoots = append(out.Shoots, CardShoot{ID: a.at.Format("20060102-1504"), End: a.at.Format(time.RFC3339)})
			cur = &out.Shoots[len(out.Shoots)-1]
		}
		cur.Shots = append(cur.Shots, a.shot)
		cur.Start = a.at.Format(time.RFC3339)
		if a.shot.State == "new" {
			cur.New++
		}
		last = a.at
	}
	return out
}

// thumbSource picks the file to take a shot's thumbnail from: a library
// copy first (no camera read), then a JPEG, then whatever there is.
func thumbSource(ds []engine.Decision) string {
	for _, d := range ds {
		if d.Path != "" {
			return d.Key
		}
	}
	for _, d := range ds {
		if d.ID.Kind == media.JPG {
			return d.Key
		}
	}
	return ds[0].Key
}

func stateOf(action string) string {
	switch action {
	case engine.SkipPresent, engine.SkipDuplicate:
		return "library"
	case engine.SkipDeleted:
		return "deleted"
	case engine.SkipKind:
		return "excluded"
	}
	return "new"
}

// mergeState picks what a shot shows when its files differ: anything left to
// copy wins over files already handled.
func mergeState(a, b string) string {
	rank := map[string]int{"": 0, "library": 1, "deleted": 2, "excluded": 3, "new": 4, "picked": 5}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// Card returns the card browser's contents from the last time the card was
// read.
func (s *Service) Card() CardList { return s.worker.cardList() }

// Import copies the given files now, even if automatic copying is off or
// their kind is not selected.
func (s *Service) Import(keys []string) error {
	if len(keys) == 0 {
		return fmt.Errorf("Select at least one shot to import.")
	}
	s.worker.pick(keys)
	return nil
}

// cardThumb serves /cardthumb?k=<asset key>: the embedded preview of a card
// file, from the library copy, the thumbnail cache, or the camera.
func (s *Service) cardThumb(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("k")
	d, ok := s.worker.decision(key)
	root := s.config().Library
	if !ok || root == "" || !filepath.IsLocal(key) {
		http.NotFound(w, r)
		return
	}
	var b []byte
	var err error
	if d.Path != "" {
		b, err = media.Thumbnail(filepath.Join(root, filepath.FromSlash(d.Path)))
	} else {
		cache := filepath.Join(root, ".nivue", "thumbs", key+".jpg")
		if b, err = os.ReadFile(cache); err != nil {
			b, err = s.worker.cameraThumb(r.Context(), d)
			if err == nil {
				os.MkdirAll(filepath.Dir(cache), 0o755)
				os.WriteFile(cache, b, 0o644)
			}
		}
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "max-age=86400")
	w.Write(b)
}

// cameraThumb reads a file's embedded preview from the camera: its first
// bytes, then the preview range if it lies beyond them.
func (w *worker) cameraThumb(ctx context.Context, d engine.Decision) ([]byte, error) {
	sh := w.sharedSession()
	if sh == nil || !sh.Online() {
		return nil, fmt.Errorf("camera offline")
	}
	cam, err := sh.Get(ctx)
	if err != nil {
		return nil, err
	}
	var head bytes.Buffer
	if err := cam.Read(d.Entry.Handle, 0, min(d.Entry.Size, media.HeaderSize), &head); err != nil {
		return nil, err
	}
	off, n, err := media.ThumbnailAt(head.Bytes())
	if err != nil {
		return nil, err
	}
	var b []byte
	if off+n <= int64(head.Len()) {
		b = head.Bytes()[off : off+n]
	} else {
		var buf bytes.Buffer
		if err := cam.Read(d.Entry.Handle, uint64(off), uint64(n), &buf); err != nil {
			return nil, err
		}
		b = buf.Bytes()
	}
	if !media.IsJPEG(b) {
		return nil, media.ErrNoThumbnail
	}
	return b, nil
}
