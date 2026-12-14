package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/Klinola/nivue/internal/config"
	"github.com/Klinola/nivue/internal/library"
	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/state"
)

// Status is everything the window and tray show. It is sent whole on every
// change as the "status" event; the front end never needs to merge.
type Status struct {
	Camera  CameraView  `json:"camera"`
	Sync    SyncView    `json:"sync"`
	Card    CardView    `json:"card"`
	Library LibraryView `json:"library"`
	Backup  BackupView  `json:"backup"`
	Runs    []RunView   `json:"runs"`
}

// BackupView is the state of the second copy.
type BackupView struct {
	Target string `json:"target"` // empty when no backup is set up
	// State is off, waiting (not run yet), copying, ok, unavailable or problem.
	State     string     `json:"state"`
	Message   string     `json:"message"`
	Backed    int        `json:"backed"` // library files with a verified copy
	Total     int        `json:"total"`  // library files
	ToCopy    int        `json:"toCopy"` // in the current pass
	Done      int        `json:"done"`
	Bytes     int64      `json:"bytes"`
	BytesDone int64      `json:"bytesDone"`
	Current   string     `json:"current"`
	Failed    []FileView `json:"failed"`
	Last      string     `json:"last"` // when a pass last finished
}

type CameraView struct {
	Online   bool       `json:"online"`
	Model    string     `json:"model"`
	Serial   string     `json:"serial"`
	Battery  int        `json:"battery"` // -1 unknown
	Slots    []SlotView `json:"slots"`
	Clock    string     `json:"clock"`    // camera clock, RFC 3339; empty when unknown
	LastSeen string     `json:"lastSeen"` // RFC 3339; empty when never
}

type SlotView struct {
	Label    string `json:"label"`
	Empty    bool   `json:"empty"`
	Capacity uint64 `json:"capacity"`
	Free     uint64 `json:"free"`
}

// SyncView is the state of the current or last run.
type SyncView struct {
	// State is one of: setup, waiting (no camera), looking, scanning,
	// syncing, reconnecting, idle (up to date), partial (finished with
	// failures), paused, pairing (camera does not trust us) or error.
	State      string     `json:"state"`
	Message    string     `json:"message"`
	Found      int        `json:"found"`
	ToCopy     int        `json:"toCopy"`
	Done       int        `json:"done"`
	Failed     int        `json:"failed"`
	BytesTotal uint64     `json:"bytesTotal"`
	BytesDone  uint64     `json:"bytesDone"`
	Rate       float64    `json:"rate"` // bytes per second
	Current    *FileView  `json:"current"`
	Queue      []FileView `json:"queue"` // next files, after Current
	Problems   []FileView `json:"problems"`
	NextCheck  string     `json:"nextCheck"`
}

type FileView struct {
	Name   string `json:"name"`
	Size   uint64 `json:"size"`
	Done   uint64 `json:"done"`
	Error  string `json:"error,omitempty"`
	Detail string `json:"detail,omitempty"` // technical detail, e.g. hashes
	// Kind of failure: transfer or verification.
	Kind string `json:"kind,omitempty"`
}

// CardView answers "can I format this card?".
type CardView struct {
	OnCard   int  `json:"onCard"`
	Handled  int  `json:"handled"`  // in the library, or deliberately deleted from it
	Excluded int  `json:"excluded"` // kinds the settings do not copy
	Backed   int  `json:"backed"`   // card files whose library copy is also backed up
	Safe     bool `json:"safe"`     // every file is in two verified places, or deleted on purpose
}

type LibraryView struct {
	Path   string         `json:"path"`
	Files  int            `json:"files"`
	Bytes  int64          `json:"bytes"`
	ByKind map[string]int `json:"byKind"`
	Days   []DayView      `json:"days"`
}

type DayView struct {
	Date    string   `json:"date"` // YYYY-MM-DD
	Files   int      `json:"files"`
	Bytes   int64    `json:"bytes"`
	Samples []Sample `json:"samples"` // a few photos spread over the day
}

// Sample is a photo shown as a thumbnail; Path is relative to the library.
type Sample struct {
	Path string `json:"path"`
	Time string `json:"time"` // HH:MM, local capture time
}

type RunView struct {
	Started  string `json:"started"`
	Finished string `json:"finished"`
	Found    int    `json:"found"`
	Copied   int    `json:"copied"`
	Failed   int    `json:"failed"`
	Note     string `json:"note"`
}

// Settings is the editable part of config.toml plus app-only options.
type Settings struct {
	Library        string          `json:"library"`
	Pattern        string          `json:"pattern"`
	Kinds          map[string]bool `json:"kinds"`
	RestoreMissing bool            `json:"restoreMissing"`
	IntervalSec    int             `json:"intervalSec"`
	AutoCopy       bool            `json:"autoCopy"`
	Backup         string          `json:"backup"`
	StartAtLogin   bool            `json:"startAtLogin"`
}

// AllKinds are the kinds the settings screen offers.
var AllKinds = []media.Kind{media.NEF, media.JPG, media.HIF, media.MOV, media.MP4}

// Service is bound to the front end. Its exported methods are callable as
// "main.Service.<Method>".
type Service struct {
	app *application.App

	mu          sync.Mutex
	status      Status
	cfg         config.Config
	cfgPath     string
	lastEmit    time.Time
	pending     bool
	cardPending bool

	worker *worker
	pair   pairing
}

func newService() (*Service, error) {
	cfg, path, err := config.Load("")
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, cfgPath: path}
	s.status.Camera.Battery = -1
	s.status.Library.Path = cfg.Library
	s.status.Sync.State = "waiting"
	s.status.Backup = BackupView{Target: cfg.Backup, State: "off"}
	if cfg.Backup != "" {
		s.status.Backup.State = "waiting"
	}
	if cfg.Library == "" {
		s.status.Sync.State = "setup"
		s.status.Sync.Message = "Choose a library folder in Settings."
	}
	s.worker = newWorker(s)
	return s, nil
}

// ServiceStartup starts background sync when the app starts.
func (s *Service) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	go s.worker.loop(ctx)
	return nil
}

// Status returns the current status.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Pause stops copying; the file in progress resumes later from where it
// stopped.
func (s *Service) Pause() { s.worker.pause() }

// Resume continues after Pause.
func (s *Service) Resume() { s.worker.resume() }

// SyncNow looks for the camera immediately instead of at the next interval.
func (s *Service) SyncNow() { s.worker.kick() }

// Settings returns the current settings.
func (s *Service) Settings() Settings {
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	st := Settings{
		Library: cfg.Library, Pattern: cfg.Name, RestoreMissing: cfg.RestoreMissing(),
		IntervalSec: int(interval(cfg) / time.Second), Kinds: map[string]bool{}, AutoCopy: !cfg.Manual, Backup: cfg.Backup,
	}
	if st.Pattern == "" {
		st.Pattern = library.DefaultPattern
	}
	sel := cfg.EngineOptions().Kinds
	for _, k := range AllKinds {
		st.Kinds[string(k)] = len(sel) == 0 || sel[k]
	}
	if s.app != nil {
		if a, err := s.app.Autostart.Status(); err == nil {
			st.StartAtLogin = a.Enabled
		}
	}
	return st
}

// SaveSettings validates and stores settings, then restarts background sync
// with them.
func (s *Service) SaveSettings(in Settings) error {
	if in.Library == "" {
		return errors.New("Choose a library folder.")
	}
	if !filepath.IsAbs(in.Library) {
		return errors.New("The library folder must be an absolute path.")
	}
	if err := checkPattern(in.Pattern); err != nil {
		return err
	}
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	cfg.Library = in.Library
	cfg.Name = in.Pattern
	if cfg.Name == library.DefaultPattern {
		cfg.Name = ""
	}
	cfg.Kinds = nil
	all := true
	for _, k := range AllKinds {
		if in.Kinds[string(k)] {
			cfg.Kinds = append(cfg.Kinds, string(k))
		} else {
			all = false
		}
	}
	if len(cfg.Kinds) == 0 {
		return errors.New("Select at least one file type for automatic sync.")
	}
	if all {
		cfg.Kinds = nil
	}
	cfg.Missing = ""
	if in.RestoreMissing {
		cfg.Missing = "restore"
	}
	cfg.Manual = !in.AutoCopy
	cfg.Backup = strings.TrimSpace(in.Backup)
	if cfg.Backup != "" && !filepath.IsAbs(cfg.Backup) {
		return errors.New("The backup location must be an absolute path.")
	}
	if cfg.Backup != "" {
		if rel, err := filepath.Rel(cfg.Library, cfg.Backup); err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return errors.New("The backup location cannot be inside the library folder.")
		}
	}
	cfg.Watch = config.Duration{Duration: time.Duration(max(in.IntervalSec, 15)) * time.Second}
	if err := cfg.Save(s.cfgPath); err != nil {
		return err
	}
	if s.app != nil {
		var err error
		if in.StartAtLogin {
			err = s.app.Autostart.EnableWithOptions(application.AutostartOptions{Arguments: []string{"--background"}})
		} else {
			err = s.app.Autostart.Disable()
		}
		if err != nil {
			return fmt.Errorf("Could not update launch at sign-in: %v.", err)
		}
	}
	s.mu.Lock()
	s.cfg = cfg
	s.status.Library.Path = cfg.Library
	s.mu.Unlock()
	s.worker.kick()
	return nil
}

// ChooseFolder asks the user for a folder. An empty result means cancelled.
func (s *Service) ChooseFolder(title string) (string, error) {
	if s.app == nil {
		return "", errors.New("no window")
	}
	return s.app.Dialog.OpenFile().
		SetTitle(title).
		CanChooseDirectories(true).
		CanChooseFiles(false).
		PromptForSingleSelection()
}

// PreviewNames shows where a few example files would go with a pattern.
func (s *Service) PreviewNames(pattern string) ([]string, error) {
	if err := checkPattern(pattern); err != nil {
		return nil, err
	}
	l := &library.Library{Pattern: pattern}
	zone := time.Local
	shot := time.Date(2026, 12, 14, 20, 9, 56, 0, zone)
	ex := []media.Identity{
		{Kind: media.NEF, Serial: "1000001", Shutter: 444, Captured: shot},
		{Kind: media.JPG, Serial: "1000001", Shutter: 444, Captured: shot},
		{Kind: media.JPG, Serial: "1000001", Shutter: 262, Captured: time.Date(2026, 12, 9, 19, 5, 17, 0, zone),
			Modified: time.Date(2026, 12, 9, 19, 5, 41, 0, zone)},
	}
	out := make([]string, len(ex))
	for i, id := range ex {
		out[i] = filepath.FromSlash(l.Name(id))
	}
	return out, nil
}

// OpenLibrary shows the library folder in the system file manager.
func (s *Service) OpenLibrary() error {
	s.mu.Lock()
	dir := s.cfg.Library
	s.mu.Unlock()
	if dir == "" {
		return errors.New("Choose a library folder in Settings.")
	}
	return openFolder(dir)
}

// Version is the build version.
func (s *Service) Version() string { return version }

func checkPattern(p string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return errors.New("Enter a naming pattern.")
	}
	if !strings.Contains(p, "{shutter}") && !strings.Contains(p, "{SS}") {
		return errors.New("Include {shutter} or {SS} to prevent duplicate file names.")
	}
	if strings.Contains(p, "..") || filepath.IsAbs(p) {
		return errors.New("The naming pattern must resolve to a path within the library folder.")
	}
	return nil
}

func interval(cfg config.Config) time.Duration {
	if cfg.Watch.Duration > 0 {
		return cfg.Watch.Duration
	}
	return time.Minute
}

func openFolder(dir string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("explorer", dir).Start()
	case "darwin":
		return exec.Command("open", dir).Start()
	}
	return exec.Command("xdg-open", dir).Start()
}

// update changes the status under the lock and tells the front end. Bursts
// of progress are coalesced to a few events per second; force sends now.
func (s *Service) update(force bool, f func(st *Status)) {
	s.mu.Lock()
	f(&s.status)
	now := time.Now()
	send := force || now.Sub(s.lastEmit) > 250*time.Millisecond
	if send {
		s.lastEmit = now
		s.pending = false
	} else if !s.pending {
		s.pending = true
		time.AfterFunc(300*time.Millisecond, func() { s.update(false, func(*Status) {}) })
	}
	st := s.status
	s.mu.Unlock()
	if send && s.app != nil {
		s.app.Event.Emit("status", st)
		refreshTray(st)
	}
}

// notifyCard tells the front end the card list changed; it fetches it with
// Card. Bursts are coalesced.
func (s *Service) notifyCard() {
	s.mu.Lock()
	if s.cardPending {
		s.mu.Unlock()
		return
	}
	s.cardPending = true
	s.mu.Unlock()
	time.AfterFunc(400*time.Millisecond, func() {
		s.mu.Lock()
		s.cardPending = false
		s.mu.Unlock()
		if s.app != nil {
			s.app.Event.Emit("card")
		}
	})
}

func (s *Service) config() config.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// libraryView summarises the library database.
func libraryView(lib *library.Library) (LibraryView, []RunView) {
	v := LibraryView{Path: lib.Root, ByKind: map[string]int{}}
	assets, err := lib.DB.Assets()
	if err != nil {
		return v, nil
	}
	days := map[string]*DayView{}
	shots := map[string][]state.Asset{} // photos per day, one per shot
	seen := map[string]bool{}
	for _, a := range assets {
		v.Files++
		v.Bytes += a.Size
		v.ByKind[string(a.ID.Kind)]++
		if a.ID.Captured.IsZero() {
			continue
		}
		local := a.ID.Captured.In(time.Local)
		d := local.Format("2006-01-02")
		if days[d] == nil {
			days[d] = &DayView{Date: d}
		}
		days[d].Files++
		days[d].Bytes += a.Size
		if a.ID.Kind != media.JPG && a.ID.Kind != media.NEF {
			continue
		}
		shot := fmt.Sprintf("%s-%d-%d", a.ID.Serial, a.ID.Shutter, a.ID.Modified.UnixNano())
		if !seen[shot] {
			seen[shot] = true
			shots[d] = append(shots[d], a)
		}
	}
	for _, d := range days {
		v.Days = append(v.Days, *d)
	}
	sort.Slice(v.Days, func(i, j int) bool { return v.Days[i].Date > v.Days[j].Date })
	if len(v.Days) > 5 {
		v.Days = v.Days[:5]
	}
	for i := range v.Days {
		list := shots[v.Days[i].Date]
		sort.Slice(list, func(a, b int) bool { return list[a].ID.Captured.Before(list[b].ID.Captured) })
		for _, a := range spread(list, 4) {
			v.Days[i].Samples = append(v.Days[i].Samples, Sample{Path: a.Path, Time: a.ID.Captured.In(time.Local).Format("15:04")})
		}
	}
	var runs []RunView
	if rs, err := lib.DB.LastRuns(6); err == nil {
		for _, r := range rs {
			rv := RunView{Started: stamp(r.Started), Finished: stamp(r.Finished), Found: r.Found, Copied: r.Copied, Failed: r.Failed, Note: r.Note}
			runs = append(runs, rv)
		}
	}
	return v, runs
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// spread picks up to n items evenly from a sorted list, first and last
// included.
func spread[T any](list []T, n int) []T {
	if len(list) <= n {
		return list
	}
	out := make([]T, n)
	for i := range n {
		out[i] = list[i*(len(list)-1)/(n-1)]
	}
	return out
}

// thumbHandler serves /thumb?p=<library-relative path> with the file's
// embedded preview, and passes every other request to the front end.
type thumbHandler struct {
	s    *Service
	next http.Handler
}

func (h thumbHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/cardthumb" {
		h.s.cardThumb(w, r)
		return
	}
	if r.URL.Path != "/thumb" {
		h.next.ServeHTTP(w, r)
		return
	}
	root := h.s.config().Library
	rel := filepath.FromSlash(r.URL.Query().Get("p"))
	if root == "" || rel == "" || filepath.IsAbs(rel) || !filepath.IsLocal(rel) {
		http.NotFound(w, r)
		return
	}
	b, err := media.Thumbnail(filepath.Join(root, rel))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "max-age=86400")
	w.Write(b)
}
