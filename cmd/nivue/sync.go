package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"golang.org/x/term"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/engine"
	"github.com/Klinola/nivue/internal/library"
	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/ptpip"
	"github.com/Klinola/nivue/internal/state"
)

// config is <user config dir>/nivue/config.toml. Flags override it.
type config struct {
	Library string   `toml:"library"`
	Name    string   `toml:"name"`
	Kinds   []string `toml:"kinds"`
	Missing string   `toml:"missing"` // "skip" (default) or "restore"
	Host    string   `toml:"host"`    // fixed camera address; empty means discover
	Watch   duration `toml:"watch_interval"`
}

type duration struct{ time.Duration }

func (d *duration) UnmarshalText(b []byte) (err error) {
	d.Duration, err = time.ParseDuration(string(b))
	return err
}

func loadConfig(path string) (config, string, error) {
	var c config
	if path == "" {
		dir, err := configDir()
		if err != nil {
			return c, "", err
		}
		path = filepath.Join(dir, "config.toml")
	}
	_, err := toml.DecodeFile(path, &c)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return c, path, err
}

// syncFlags are shared by sync and watch.
type syncFlags struct {
	common
	config  string
	library string
	kinds   string
	restore bool
	limit   int
	dryRun  bool
}

func (f *syncFlags) register(fs *flag.FlagSet) {
	f.common.register(fs)
	fs.StringVar(&f.config, "config", "", "config file (default <user config dir>/nivue/config.toml)")
	fs.StringVar(&f.library, "library", "", "library directory")
	fs.StringVar(&f.kinds, "kinds", "", "comma-separated kinds to copy, e.g. NEF,JPG (default all)")
	fs.BoolVar(&f.restore, "restore-missing", false, "copy again files deleted from the library")
	fs.IntVar(&f.limit, "limit", 0, "copy at most this many files per run (newest first)")
	fs.BoolVar(&f.dryRun, "dry-run", false, "show what would be copied without copying")
}

// setup opens the library and builds an engine from config and flags.
func (f *syncFlags) setup(rep engine.Reporter) (*engine.Engine, *dialer, config, error) {
	cfg, path, err := loadConfig(f.config)
	if err != nil {
		return nil, nil, cfg, fmt.Errorf("%s: %w", path, err)
	}
	if f.library != "" {
		cfg.Library = f.library
	}
	if cfg.Library == "" {
		return nil, nil, cfg, fmt.Errorf("no library: pass -library DIR or set library in %s", path)
	}
	if f.host != "" {
		cfg.Host = f.host
	}
	kinds := cfg.Kinds
	if f.kinds != "" {
		kinds = strings.Split(f.kinds, ",")
	}
	opt := engine.Options{RestoreMissing: f.restore || cfg.Missing == "restore", Limit: f.limit, DryRun: f.dryRun}
	for _, k := range kinds {
		if opt.Kinds == nil {
			opt.Kinds = map[media.Kind]bool{}
		}
		opt.Kinds[media.Kind(strings.ToUpper(strings.TrimSpace(k)))] = true
	}
	lib, err := library.Open(cfg.Library, cfg.Name)
	if err != nil {
		return nil, nil, cfg, err
	}
	id, _, err := loadIdentity()
	if err != nil {
		lib.Close()
		return nil, nil, cfg, err
	}
	d := &dialer{host: cfg.Host, id: id, trace: f.trace}
	return &engine.Engine{Lib: lib, Dial: d.dial, Opt: opt, Report: rep}, d, cfg, nil
}

// dialer connects to the camera, remembering the address it discovered so
// reconnects within a run skip discovery.
type dialer struct {
	host  string
	addr  string
	id    ptpip.Identity
	trace string
	quiet bool // do not print discovery messages (watch mode)
}

func (d *dialer) dial(ctx context.Context) (camera.Camera, error) {
	opts := ptpip.Options{}
	if d.trace != "" {
		f, err := os.OpenFile(d.trace, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		opts.Trace = f // left open for the life of the process
	}
	if d.addr == "" {
		c := common{host: d.host}
		var addr string
		var err error
		if d.quiet && d.host == "" {
			addr, err = discoverQuiet(ctx)
		} else {
			addr, err = c.addr(ctx)
		}
		if err != nil {
			return nil, err
		}
		d.addr = addr
	}
	cam, err := camera.Connect(ctx, d.addr, d.id, opts)
	if err != nil {
		if d.host == "" {
			d.addr = "" // the camera may have a new address; discover again
		}
		var fail *ptpip.InitFailError
		if errors.As(err, &fail) {
			return nil, fmt.Errorf("%w; run \"nivue pair\" with the camera on its pairing screen", err)
		}
		return nil, err
	}
	return cam, nil
}

func discoverQuiet(ctx context.Context) (string, error) {
	cams, err := browse(ctx, 3*time.Second)
	if err != nil {
		return "", err
	}
	for _, c := range cams {
		if a := c.Addr(); a != "" {
			return a, nil
		}
	}
	return "", errNoCamera
}

var errNoCamera = errors.New("no camera found")

func cmdSync(ctx context.Context, args []string) error {
	var f syncFlags
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	f.register(fs)
	fs.Parse(args)
	rep := newCLIReport(os.Stdout, false)
	e, _, _, err := f.setup(rep)
	if err != nil {
		return err
	}
	defer e.Lib.Close()
	res, err := e.Run(ctx)
	rep.summary(res)
	if err != nil {
		return err
	}
	if res.Failed > 0 {
		return fmt.Errorf("%d file(s) failed; run sync again to retry", res.Failed)
	}
	return nil
}

func cmdWatch(ctx context.Context, args []string) error {
	var f syncFlags
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	f.register(fs)
	interval := fs.Duration("interval", 0, "time between checks (default 1m, or watch_interval in config)")
	fs.Parse(args)
	rep := newCLIReport(os.Stdout, true)
	e, d, cfg, err := f.setup(rep)
	if err != nil {
		return err
	}
	defer e.Lib.Close()
	if *interval == 0 {
		*interval = cfg.Watch.Duration
	}
	if *interval == 0 {
		*interval = time.Minute
	}
	d.quiet = true // absence of the camera is normal while watching

	fmt.Printf("%s watching for cameras every %v, library %s\n", stamp(), *interval, e.Lib.Root)
	present := false
	for {
		res, err := e.Run(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil && (errors.Is(err, errNoCamera) || isUnreachable(err)):
			if present {
				fmt.Printf("%s camera gone\n", stamp())
			}
			present = false
		case err != nil:
			fmt.Printf("%s sync error: %v\n", stamp(), err)
		default:
			present = true
			if res.Copied > 0 || res.Failed > 0 {
				rep.summary(res)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(*interval):
		}
	}
}

func isUnreachable(err error) bool {
	var ne net.Error
	var oe *net.OpError
	return errors.As(err, &ne) || errors.As(err, &oe)
}

func stamp() string { return time.Now().Format("2006-01-02 15:04:05") }

// cliReport prints progress. On a terminal it redraws one progress line;
// otherwise it prints one line per file.
type cliReport struct {
	w      io.Writer
	tty    bool
	watch  bool
	start  time.Time
	file   time.Time
	copied uint64
}

func newCLIReport(w io.Writer, watch bool) *cliReport {
	return &cliReport{w: w, tty: term.IsTerminal(int(os.Stdout.Fd())), watch: watch}
}

func (r *cliReport) Connected(model, serial string) {
	r.start = time.Now()
	if !r.watch {
		fmt.Fprintf(r.w, "connected to %s (%s)\n", model, serial)
	}
}

func (r *cliReport) Listed(n int) {
	if !r.watch {
		fmt.Fprintf(r.w, "%d files on the camera\n", n)
	}
}

func (r *cliReport) Planned(jobs []engine.Item, skipped map[string]int) {
	if r.watch && len(jobs) == 0 {
		return
	}
	var total uint64
	for _, j := range jobs {
		total += j.Entry.Size
	}
	var parts []string
	for _, k := range sortedKeys(skipped) {
		parts = append(parts, fmt.Sprintf("%d %s", skipped[k], k))
	}
	prefix := ""
	if r.watch {
		prefix = stamp() + " "
	}
	fmt.Fprintf(r.w, "%sto copy: %d files, %s", prefix, len(jobs), mb(total))
	if len(parts) > 0 {
		fmt.Fprintf(r.w, "; skipped: %s", strings.Join(parts, ", "))
	}
	fmt.Fprintln(r.w)
}

func (r *cliReport) FileStarted(it engine.Item, i, n int) {
	r.file = time.Now()
	if r.tty {
		fmt.Fprintf(r.w, "[%d/%d] %s %s", i, n, it.ID.Kind, mb(it.Entry.Size))
	}
}

func (r *cliReport) FileProgress(it engine.Item, done uint64) {
	if !r.tty {
		return
	}
	rate := float64(done) / 1e6 / time.Since(r.file).Seconds()
	fmt.Fprintf(r.w, "\r\033[K  %s  %s / %s  %.1f MB/s", it.Captured().Format("2006-01-02 15:04:05"),
		mb(done), mb(it.Entry.Size), rate)
}

func (r *cliReport) FileDone(it engine.Item, path string, d time.Duration) {
	r.copied += it.Entry.Size
	if r.tty {
		fmt.Fprint(r.w, "\r\033[K")
	}
	fmt.Fprintf(r.w, "copied %s  %s  %.1f MB/s\n", path, mb(it.Entry.Size), float64(it.Entry.Size)/1e6/d.Seconds())
}

func (r *cliReport) FileFailed(it engine.Item, err error) {
	if r.tty {
		fmt.Fprint(r.w, "\r\033[K")
	}
	fmt.Fprintf(r.w, "FAILED %s %08X: %v\n", it.Key, it.Entry.Handle, err)
}

func (r *cliReport) Retrying(err error, wait time.Duration) {
	if r.tty {
		fmt.Fprint(r.w, "\r\033[K")
	}
	fmt.Fprintf(r.w, "connection problem (%v), retrying in %v\n", err, wait)
}

func (r *cliReport) summary(res engine.Result) {
	if res.Found == 0 && res.Copied == 0 && res.Failed == 0 {
		return
	}
	el := time.Since(r.start).Round(time.Second)
	prefix := ""
	if r.watch {
		prefix = stamp() + " "
	}
	fmt.Fprintf(r.w, "%sdone: %d copied (%s), %d failed, %d on camera, %v\n",
		prefix, res.Copied, mb(r.copied), res.Failed, res.Found, el)
	r.copied = 0
}

func mb(n uint64) string { return fmt.Sprintf("%.1f MB", float64(n)/1e6) }

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func cmdStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	cfgPath := fs.String("config", "", "config file")
	libFlag := fs.String("library", "", "library directory")
	fs.Parse(args)
	cfg, _, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *libFlag != "" {
		cfg.Library = *libFlag
	}
	if cfg.Library == "" {
		return errors.New("no library: pass -library DIR or set it in the config")
	}
	// Read the database directly so status works while watch holds the lock.
	db, err := state.Open(filepath.Join(cfg.Library, ".nivue", "state.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	assets, err := db.Assets()
	if err != nil {
		return err
	}
	byKind := map[string]int{}
	var total int64
	for _, a := range assets {
		byKind[string(a.ID.Kind)]++
		total += a.Size
	}
	fmt.Printf("library %s\n%d files, %s\n", cfg.Library, len(assets), mb(uint64(total)))
	for _, k := range sortedKeys(byKind) {
		fmt.Printf("  %-4s %d\n", k, byKind[k])
	}
	runs, err := db.LastRuns(5)
	if err != nil {
		return err
	}
	if len(runs) > 0 {
		fmt.Println("recent runs:")
	}
	for _, r := range runs {
		line := fmt.Sprintf("  %s  %s  found %d, copied %d, failed %d", r.Started.Format("2006-01-02 15:04"),
			r.Camera, r.Found, r.Copied, r.Failed)
		switch {
		case r.Finished.IsZero():
			line += "  (running, or interrupted)"
		case r.Note != "":
			line += "  (" + r.Note + ")"
		}
		fmt.Println(line)
	}
	return nil
}

func cmdVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	cfgPath := fs.String("config", "", "config file")
	libFlag := fs.String("library", "", "library directory")
	fs.Parse(args)
	cfg, _, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *libFlag != "" {
		cfg.Library = *libFlag
	}
	if cfg.Library == "" {
		return errors.New("no library: pass -library DIR or set it in the config")
	}
	lib, err := library.Open(cfg.Library, cfg.Name)
	if err != nil {
		return err
	}
	defer lib.Close()
	assets, err := lib.DB.Assets()
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(assets))
	for k := range assets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	bad := 0
	for i, k := range keys {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a := assets[k]
		sum, size, err := hashFile(lib.Abs(a.Path))
		switch {
		case errors.Is(err, os.ErrNotExist):
			fmt.Printf("missing   %s\n", a.Path)
			bad++
		case err != nil:
			fmt.Printf("error     %s: %v\n", a.Path, err)
			bad++
		case size != a.Size || sum != a.SHA256:
			fmt.Printf("CHANGED   %s\n", a.Path)
			bad++
		}
		if (i+1)%100 == 0 {
			fmt.Fprintf(os.Stderr, "%d/%d checked\n", i+1, len(keys))
		}
	}
	fmt.Printf("%d files checked, %d problem(s)\n", len(keys), bad)
	if bad > 0 {
		return errors.New("verification found problems")
	}
	return nil
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	hw := newHashWriter(io.Discard)
	if _, err := io.Copy(hw, f); err != nil {
		return "", 0, err
	}
	return hw.sum(), hw.n, nil
}
