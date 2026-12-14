// Command nivue talks to Nikon cameras over Wi-Fi (PTP/IP).
//
// It only reads from the camera: nothing on the memory card is deleted,
// formatted or modified.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Klinola/nivue/internal/config"
	"github.com/Klinola/nivue/internal/discovery"
	"github.com/Klinola/nivue/internal/nikon"
	"github.com/Klinola/nivue/internal/ptp"
	"github.com/Klinola/nivue/internal/ptpip"
)

var version = "dev"

const usage = `nivue - Nikon camera interaction over Wi-Fi

Usage:
  nivue sync                copy new files from the camera into the library
  nivue watch               sync whenever the camera is on the network
  nivue status              show what the library holds and recent runs
  nivue verify              re-hash every file in the library
  nivue backup              copy the library to the backup location and verify it

  nivue discover            list cameras advertising PTP/IP on the LAN
  nivue pair                pair this computer with a camera on its pairing screen
  nivue probe               run the standard-operation checklist and download one file
  nivue ls                  list files on the camera
  nivue get HANDLE...       download files by object handle
  nivue raw OP[:PARAMS]...   run allowlisted read-only operations in one session
  nivue version             print the version

Common flags (after the command):
  -host ADDR    camera address, host or host:port (default: discover)
  -trace FILE   write a packet trace to FILE

Run "nivue COMMAND -h" for command flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	cmds := map[string]func(context.Context, []string) error{
		"sync":     cmdSync,
		"watch":    cmdWatch,
		"status":   cmdStatus,
		"verify":   cmdVerify,
		"backup":   cmdBackup,
		"discover": cmdDiscover,
		"pair":     cmdPair,
		"probe":    cmdProbe,
		"ls":       cmdLs,
		"get":      cmdGet,
		"raw":      cmdRaw,
		"version": func(context.Context, []string) error {
			fmt.Println("nivue", version)
			return nil
		},
	}
	run, ok := cmds[os.Args[1]]
	if !ok {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(ctx, os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "nivue:", err)
		os.Exit(1)
	}
}

type common struct {
	host  string
	trace string
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.host, "host", "", "camera address (host or host:port)")
	fs.StringVar(&c.trace, "trace", "", "write a packet trace to this file")
}

// addr resolves the camera address, discovering it when -host is not set.
func (c *common) addr(ctx context.Context) (string, error) {
	if c.host != "" {
		if _, _, err := net.SplitHostPort(c.host); err != nil {
			return net.JoinHostPort(c.host, strconv.Itoa(ptpip.DefaultPort)), nil
		}
		return c.host, nil
	}
	fmt.Fprintln(os.Stderr, "searching for cameras...")
	cams, err := browse(ctx, 3*time.Second)
	if err != nil {
		return "", err
	}
	var usable []discovery.Camera
	for _, cam := range cams {
		if cam.Addr() != "" {
			usable = append(usable, cam)
		}
	}
	switch len(usable) {
	case 0:
		return "", errors.New("no camera found; check that the camera is in \"Connect to computer\" mode on this network, or pass -host")
	case 1:
		fmt.Fprintf(os.Stderr, "found %s at %s\n", usable[0].Instance, usable[0].Addr())
		return usable[0].Addr(), nil
	}
	return "", errors.New("several cameras found; pick one with -host (see nivue discover)")
}

func (c *common) dial(ctx context.Context) (*ptpip.Conn, func(), error) {
	addr, err := c.addr(ctx)
	if err != nil {
		return nil, nil, err
	}
	id, _, err := config.LoadIdentity()
	if err != nil {
		return nil, nil, err
	}
	opts := ptpip.Options{}
	var traceFile *os.File
	if c.trace != "" {
		if traceFile, err = os.Create(c.trace); err != nil {
			return nil, nil, err
		}
		opts.Trace = traceFile
	}
	conn, err := ptpip.Dial(ctx, addr, id, opts)
	if err != nil {
		if traceFile != nil {
			traceFile.Close()
		}
		var fail *ptpip.InitFailError
		if errors.As(err, &fail) {
			return nil, nil, fmt.Errorf("%w\nthe camera does not trust this computer yet; run \"nivue pair\" with the camera on its pairing screen", err)
		}
		return nil, nil, err
	}
	closer := func() {
		conn.Close()
		if traceFile != nil {
			traceFile.Close()
		}
	}
	return conn, closer, nil
}

func browse(ctx context.Context, d time.Duration) ([]discovery.Camera, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return discovery.Browse(ctx)
}

func cmdDiscover(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("discover", flag.ExitOnError)
	wait := fs.Duration("wait", 3*time.Second, "how long to listen")
	fs.Parse(args)
	cams, err := browse(ctx, *wait)
	if err != nil {
		return err
	}
	if len(cams) == 0 {
		fmt.Println("no PTP/IP cameras found")
		return nil
	}
	for _, c := range cams {
		fmt.Printf("%s\n  address: %s (via %s)\n  host:    %s\n", c.Instance, c.Addr(), c.Iface, c.Host)
		keys := make([]string, 0, len(c.TXT))
		for k := range c.TXT {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("  %s=%s\n", k, c.TXT[k])
		}
		if c.Pairing() {
			fmt.Println("  (camera is waiting for pairing)")
		}
	}
	return nil
}

func cmdPair(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	c.register(fs)
	fs.Parse(args)

	id, path, err := config.LoadIdentity()
	if err != nil {
		return err
	}
	fmt.Printf("pairing as %q (identity in %s)\n", id.Name, path)
	conn, done, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer done()
	cl := ptp.Client{T: conn}
	if err := cl.OpenSession(1); err != nil {
		return err
	}
	if _, err := cl.GetDeviceInfo(); err != nil {
		return err
	}
	code, raw, err := nikon.AuthCode(conn)
	if err != nil {
		return fmt.Errorf("%w (raw % x)", err, raw)
	}
	fmt.Printf("\nauth code: %s\ndoes the camera show the same code? [y/N] ", code)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if !strings.EqualFold(strings.TrimSpace(line), "y") {
		return errors.New("pairing cancelled")
	}
	if err := nikon.ConfirmPairing(conn); err != nil {
		return err
	}
	fmt.Println("paired. confirm on the camera if it asks, then run \"nivue probe\".")
	return nil
}

// object is an object handle with its info.
type object struct {
	Handle uint32
	Info   *ptp.ObjectInfo
}

// listObjects returns every non-folder object on every storage that has
// media. Objects whose info cannot be read are skipped; the first such error
// is returned together with the count.
func listObjects(cl ptp.Client, progress io.Writer) ([]object, error) {
	ids, err := cl.GetStorageIDs()
	if err != nil {
		return nil, err
	}
	var (
		out      []object
		failed   int
		total    int
		firstErr error
	)
	for _, sid := range ids {
		if sid&0xFFFF == 0 { // PTP: no media in this slot
			continue
		}
		handles, err := cl.GetObjectHandles(sid)
		if err != nil {
			return out, fmt.Errorf("storage 0x%08X: %w", sid, err)
		}
		total += len(handles)
		for i, h := range handles {
			if progress != nil && (i%50 == 0 || i == len(handles)-1) {
				fmt.Fprintf(progress, "\rstorage 0x%08X: %d/%d", sid, i+1, len(handles))
			}
			info, err := cl.GetObjectInfo(h)
			if err != nil {
				failed++
				if firstErr == nil {
					firstErr = fmt.Errorf("object 0x%08X: %w", h, err)
				}
				continue
			}
			if info.Format != ptp.FormatAssociation {
				out = append(out, object{h, info})
			}
		}
		if progress != nil && len(handles) > 0 {
			fmt.Fprintln(progress)
		}
	}
	if failed > 0 {
		return out, fmt.Errorf("%d of %d objects unreadable, first %w", failed, total, firstErr)
	}
	return out, nil
}

func cmdLs(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("ls", flag.ExitOnError)
	c.register(fs)
	fs.Parse(args)
	conn, done, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer done()
	cl := ptp.Client{T: conn}
	if err := cl.OpenSession(1); err != nil {
		return err
	}
	objs, err := listObjects(cl, os.Stderr)
	if len(objs) == 0 && isDenied(err) {
		return lsNikon(conn, cl)
	}
	for _, o := range objs {
		fmt.Printf("%08X  storage=%08X  %-14s %12d  %s  %v\n", o.Handle, o.Info.StorageID,
			o.Info.Filename, o.Info.CompressedSize, o.Info.CaptureDate, o.Info.Format)
	}
	return err
}

func cmdGet(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("get", flag.ExitOnError)
	c.register(fs)
	out := fs.String("o", ".", "output directory")
	chunk := fs.Int("chunk", nikon.ChunkSize>>10, "KiB per ranged read when the standard download is denied")
	fs.Parse(args)
	if fs.NArg() == 0 {
		return errors.New("get: object handle required (see nivue ls)")
	}
	conn, done, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer done()
	cl := ptp.Client{T: conn}
	if err := cl.OpenSession(1); err != nil {
		return err
	}
	for _, a := range fs.Args() {
		h, err := strconv.ParseUint(strings.TrimPrefix(a, "0x"), 16, 32)
		if err != nil {
			return fmt.Errorf("bad handle %q", a)
		}
		var res downloadResult
		info, err := cl.GetObjectInfo(uint32(h))
		var pe *ptp.Error
		switch {
		case err == nil:
			res, err = download(cl, uint32(h), info, *out)
		case errors.As(err, &pe) && pe.Code == ptp.RespAccessDenied:
			// The Z f denies the standard object operations over Wi-Fi but
			// serves the same data through Nikon's ranged read.
			res, err = downloadNikon(conn, uint32(h), *out, uint64(*chunk)<<10)
		}
		if err != nil {
			return err
		}
		fmt.Printf("%s  %d bytes  %.1f MB/s  sha256 %s\n", res.Path, res.Size, res.MBps(), res.SHA256)
	}
	return nil
}

// downloadResult describes a completed download.
type downloadResult struct {
	Path     string
	Size     int64
	SHA256   string
	Duration time.Duration
}

func (r downloadResult) MBps() float64 {
	return float64(r.Size) / 1e6 / r.Duration.Seconds()
}

// download writes the object to dir. It never overwrites an existing file:
// data goes to a .part file that is renamed only after the size matches.
func download(cl ptp.Client, h uint32, info *ptp.ObjectInfo, dir string) (downloadResult, error) {
	name := filepath.Base(info.Filename)
	if name == "." || name == string(filepath.Separator) || name == "" {
		name = fmt.Sprintf("object_%08X", h)
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return downloadResult{}, fmt.Errorf("%s already exists", path)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return downloadResult{}, err
	}
	part := path + ".part"
	f, err := os.Create(part)
	if err != nil {
		return downloadResult{}, err
	}
	hw := newHashWriter(f)
	start := time.Now()
	err = cl.GetObject(h, hw)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(part)
		return downloadResult{}, err
	}
	res := downloadResult{Path: path, Size: hw.n, SHA256: hw.sum(), Duration: time.Since(start)}
	if info.CompressedSize != 0xFFFFFFFF && int64(info.CompressedSize) != hw.n {
		os.Remove(part)
		return res, fmt.Errorf("size mismatch: camera reported %d bytes, received %d", info.CompressedSize, hw.n)
	}
	return res, os.Rename(part, path)
}

// downloadNikon fetches an object with Nikon's GetObjectSize and
// GetPartialObjectEx, for when the standard operations are denied. Without
// ObjectInfo there is no filename, so the file is named after the handle and
// given an extension from its leading bytes.
func downloadNikon(t ptp.Transport, h uint32, dir string, chunk uint64) (downloadResult, error) {
	size, err := nikon.ObjectSize(t, h)
	if err != nil {
		return downloadResult{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return downloadResult{}, err
	}
	part := filepath.Join(dir, fmt.Sprintf("%08X.part", h))
	f, err := os.Create(part)
	if err != nil {
		return downloadResult{}, err
	}
	hw := newHashWriter(f)
	start := time.Now()
	n, err := nikon.ReadObject(t, h, 0, size, chunk, hw)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("size mismatch: camera reported %d bytes, received %d", size, n)
	}
	if err != nil {
		os.Remove(part)
		return downloadResult{}, err
	}
	head := make([]byte, 16)
	if f, err := os.Open(part); err == nil {
		io.ReadFull(f, head)
		f.Close()
	}
	path := filepath.Join(dir, fmt.Sprintf("%08X%s", h, sniffExt(head)))
	if _, err := os.Stat(path); err == nil {
		os.Remove(part)
		return downloadResult{}, fmt.Errorf("%s already exists", path)
	}
	res := downloadResult{Path: path, Size: hw.n, SHA256: hw.sum(), Duration: time.Since(start)}
	return res, os.Rename(part, path)
}

// sniffExt guesses a file extension from the first bytes of a camera file.
func sniffExt(b []byte) string {
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return ".JPG"
	case len(b) >= 4 && string(b[:4]) == "II*\x00":
		return ".NEF" // Nikon raw files are little-endian TIFF
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		switch string(b[8:12]) {
		case "heic", "heix", "mif1":
			return ".HIF"
		case "qt  ":
			return ".MOV"
		}
		return ".MP4"
	}
	return ".bin"
}

// lsNikon lists files with Nikon's metadata and size operations, for bodies
// that deny GetObjectInfo.
func lsNikon(t ptp.Transport, cl ptp.Client) error {
	ids, err := cl.GetStorageIDs()
	if err != nil {
		return err
	}
	for _, sid := range ids {
		if sid&0xFFFF == 0 {
			continue
		}
		files, err := nikon.ObjectsMetaData(t, sid)
		if err != nil {
			return err
		}
		for _, f := range files {
			size, err := nikon.ObjectSize(t, f.Handle)
			if err != nil {
				return err
			}
			fmt.Printf("%08X  storage=%08X  %12d  %s\n", f.Handle, sid, size, f.Captured.Format("2006-01-02 15:04:05"))
		}
	}
	return nil
}
