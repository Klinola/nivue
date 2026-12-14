package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash"
	"io"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Klinola/nivue/internal/nikon"
	"github.com/Klinola/nivue/internal/ptp"
)

// probe checks, one by one, whether the camera accepts the standard PTP
// operations a sync tool needs, then downloads one file. Each step is
// recorded whether it passes or fails, so the report doubles as a
// compatibility record for the body and connection mode under test.
type probe struct {
	out        io.Writer
	steps      []step
	downloaded bool // a full file was fetched by some method
}

type step struct {
	name   string
	ok     bool
	detail string
}

func (p *probe) record(name string, err error, detail string, a ...any) bool {
	s := step{name: name, ok: err == nil, detail: fmt.Sprintf(detail, a...)}
	if err != nil {
		s.detail = strings.TrimSpace(s.detail + " " + err.Error())
	}
	p.steps = append(p.steps, s)
	mark := "PASS"
	if !s.ok {
		mark = "FAIL"
	}
	fmt.Fprintf(p.out, "[%s] %-26s %s\n", mark, name, s.detail)
	return s.ok
}

func cmdProbe(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	c.register(fs)
	out := fs.String("o", "nivue-probe", "directory for the downloaded file")
	report := fs.String("report", "nivue-probe.md", "write a Markdown report here")
	pick := fs.String("handle", "", "download this object handle instead of the newest NEF")
	fs.Parse(args)

	p := &probe{out: os.Stdout}
	started := time.Now()
	dev := p.run(ctx, &c, *out, *pick)
	if *report != "" {
		if err := os.WriteFile(*report, p.markdown(started, dev), 0o644); err != nil {
			return err
		}
		fmt.Printf("\nreport written to %s\n", *report)
	}
	if !p.downloaded {
		return errors.New("probe could not download a file")
	}
	return nil
}

func (p *probe) run(ctx context.Context, c *common, outDir, pick string) *ptp.DeviceInfo {
	conn, done, err := c.dial(ctx)
	if err != nil {
		p.record("PTP/IP handshake", err, "")
		return nil
	}
	defer done()
	p.record("PTP/IP handshake", nil, "camera name %q", conn.CameraName)

	var events atomic.Int32
	go func() {
		for ev := range conn.Events() {
			events.Add(1)
			fmt.Fprintf(p.out, "       event %v %v\n", ev.Code, ev.Params)
		}
	}()

	cl := ptp.Client{T: conn}
	dev, err := cl.GetDeviceInfo()
	if err != nil {
		p.record("GetDeviceInfo", err, "")
		return nil
	}
	p.record("GetDeviceInfo", nil, "%s %s, firmware %s, vendor ext 0x%X",
		dev.Manufacturer, dev.Model, dev.DeviceVersion, dev.VendorExtensionID)
	var missing []string
	for _, op := range []ptp.OpCode{ptp.OpGetStorageIDs, ptp.OpGetStorageInfo, ptp.OpGetObjectHandles,
		ptp.OpGetObjectInfo, ptp.OpGetObject, ptp.OpGetPartialObject} {
		if !dev.Supports(op) {
			missing = append(missing, op.String())
		}
	}
	p.record("DeviceInfo lists object ops", nil, "%d operations advertised; not listed: %s",
		len(dev.Operations), orNone(missing))

	if !p.record("OpenSession", cl.OpenSession(1), "") {
		return dev
	}
	defer cl.CloseSession()

	ids, err := cl.GetStorageIDs()
	if !p.record("GetStorageIDs", err, "%d storage(s) %s", len(ids), hexList(ids)) {
		return dev
	}
	for _, id := range ids {
		if id&0xFFFF == 0 {
			p.record("GetStorageInfo", nil, "storage %08X: slot empty", id)
			continue
		}
		si, err := cl.GetStorageInfo(id)
		if err != nil {
			p.record("GetStorageInfo", err, "storage %08X:", id)
			continue
		}
		p.record("GetStorageInfo", nil, "storage %08X: %q %.1f/%.1f GB free, access %d",
			id, si.VolumeLabel+si.StorageDescription, float64(si.FreeSpaceInBytes)/1e9,
			float64(si.MaxCapacity)/1e9, si.AccessCapability)
	}

	t0 := time.Now()
	objs, err := listObjects(cl, os.Stderr)
	p.record("GetObjectHandles+Info", err, "%d files in %v;", len(objs), time.Since(t0).Round(time.Millisecond))
	if len(objs) > 0 {
		counts := map[string]int{}
		for _, o := range objs {
			counts[ext(o.Info.Filename)+"/"+o.Info.Format.String()]++
		}
		p.record("File types", nil, "%s", formatCounts(counts))
	}

	if len(objs) == 0 && isDenied(err) {
		p.nikonDownload(conn, ids, outDir, pick)
		p.finish(&events)
		return dev
	}

	target := chooseTarget(objs, pick)
	if target == nil {
		p.record("GetObject", fmt.Errorf("no NEF file on the card, or -handle not found"), "")
		return dev
	}
	what := fmt.Sprintf("%s (handle %08X, captured %s)", target.Info.Filename, target.Handle, target.Info.CaptureDate)
	res, err := download(cl, target.Handle, target.Info, outDir)
	if err != nil {
		p.record("GetObject", err, "%s:", what)
		return dev
	}
	p.record("GetObject", nil, "%s: %d bytes in %v (%.1f MB/s), sha256 %s", what,
		res.Size, res.Duration.Round(time.Millisecond), res.MBps(), res.SHA256)
	p.downloaded = true

	// Resume support depends on GetPartialObject; check it returns the same
	// bytes as the start of the full download.
	const n = 64 << 10
	var part bytes.Buffer
	err = cl.GetPartialObject(target.Handle, 0, n, &part)
	if err == nil {
		head := make([]byte, n)
		f, ferr := os.Open(res.Path)
		if ferr == nil {
			m, _ := io.ReadFull(f, head)
			f.Close()
			if !bytes.Equal(part.Bytes(), head[:m]) {
				err = fmt.Errorf("bytes differ from GetObject")
			}
		}
	}
	if err != nil {
		p.record("GetPartialObject", err, "offset 0, %d bytes:", n)
	} else {
		p.record("GetPartialObject", nil, "offset 0, %d bytes match GetObject", part.Len())
	}

	p.finish(&events)
	return dev
}

func (p *probe) finish(events *atomic.Int32) {
	time.Sleep(500 * time.Millisecond) // let late events arrive
	p.record("Event channel", nil, "%d event(s) during probe", events.Load())
}

// nikonDownload is the path for bodies that deny the standard object
// operations: list files with GetObjectsMetaData, find the newest NEF by
// reading each candidate's first bytes, and fetch it with ranged reads.
func (p *probe) nikonDownload(t ptp.Transport, storages []uint32, outDir, pick string) {
	var files []nikon.ObjectMeta
	for _, sid := range storages {
		if sid&0xFFFF == 0 {
			continue
		}
		m, err := nikon.ObjectsMetaData(t, sid)
		if !p.record("Nikon.GetObjectsMetaData", err, "storage %08X: %d files", sid, len(m)) {
			return
		}
		files = append(files, m...)
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].Captured.After(files[j].Captured) })

	var target *nikon.ObjectMeta
	if pick != "" {
		h, _ := strconv.ParseUint(strings.TrimPrefix(pick, "0x"), 16, 32)
		for i := range files {
			if files[i].Handle == uint32(h) {
				target = &files[i]
			}
		}
	} else {
		for i := range files[:min(len(files), 50)] {
			var head bytes.Buffer
			if err := nikon.ReadRange(t, files[i].Handle, 0, 16, &head); err != nil {
				p.record("Nikon.GetPartialObjectEx", err, "handle %08X:", files[i].Handle)
				return
			}
			if sniffExt(head.Bytes()) == ".NEF" {
				target = &files[i]
				break
			}
		}
	}
	if target == nil {
		p.record("Nikon.GetPartialObjectEx", fmt.Errorf("no NEF among the newest files, or -handle not found"), "")
		return
	}
	res, err := downloadNikon(t, target.Handle, outDir, 0)
	what := fmt.Sprintf("handle %08X captured %s", target.Handle, target.Captured.Format("2006-01-02 15:04:05"))
	if err != nil {
		p.record("Nikon.GetPartialObjectEx", err, "%s:", what)
		return
	}
	p.record("Nikon.GetPartialObjectEx", nil, "%s -> %s: %d bytes in %v (%.1f MB/s), sha256 %s", what,
		res.Path, res.Size, res.Duration.Round(time.Millisecond), res.MBps(), res.SHA256)
	p.downloaded = true
}

func isDenied(err error) bool {
	var pe *ptp.Error
	return errors.As(err, &pe) && pe.Code == ptp.RespAccessDenied
}

// chooseTarget picks the handle given by the user, or the newest NEF.
func chooseTarget(objs []object, pick string) *object {
	if pick != "" {
		h, err := strconv.ParseUint(strings.TrimPrefix(pick, "0x"), 16, 32)
		if err != nil {
			return nil
		}
		for i := range objs {
			if objs[i].Handle == uint32(h) {
				return &objs[i]
			}
		}
		return nil
	}
	var best *object
	for i := range objs {
		if ext(objs[i].Info.Filename) != "NEF" {
			continue
		}
		if best == nil || objs[i].Info.CaptureDate > best.Info.CaptureDate {
			best = &objs[i]
		}
	}
	return best
}

func ext(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return "(none)"
	}
	return strings.ToUpper(name[i+1:])
}

func formatCounts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

func hexList(ids []uint32) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("%08X", id)
	}
	return strings.Join(parts, ", ")
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

func (p *probe) markdown(started time.Time, dev *ptp.DeviceInfo) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# nivue probe report\n\n")
	fmt.Fprintf(&b, "- Date: %s\n- Host: %s/%s\n", started.Format(time.RFC3339), runtime.GOOS, runtime.GOARCH)
	if dev != nil {
		fmt.Fprintf(&b, "- Camera: %s %s, firmware %s\n", dev.Manufacturer, dev.Model, dev.DeviceVersion)
	}
	fmt.Fprintf(&b, "- Connection mode: _fill in (e.g. Connect to computer, profile name)_\n\n")
	fmt.Fprintf(&b, "| Step | Result | Detail |\n|---|---|---|\n")
	for _, s := range p.steps {
		r := "PASS"
		if !s.ok {
			r = "FAIL"
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", s.name, r, strings.ReplaceAll(s.detail, "|", `\|`))
	}
	if dev != nil {
		fmt.Fprintf(&b, "\n## Advertised operations\n\n")
		for _, op := range dev.Operations {
			fmt.Fprintf(&b, "- 0x%04X %v\n", op, ptp.OpCode(op))
		}
		fmt.Fprintf(&b, "\n## Advertised events\n\n")
		for _, ev := range dev.Events {
			fmt.Fprintf(&b, "- 0x%04X %v\n", ev, ptp.EventCode(ev))
		}
	}
	return b.Bytes()
}

// hashWriter counts and hashes everything written through it.
type hashWriter struct {
	w io.Writer
	h hash.Hash
	n int64
}

func newHashWriter(w io.Writer) *hashWriter { return &hashWriter{w: w, h: sha256.New()} }

func (hw *hashWriter) Write(p []byte) (int, error) {
	n, err := hw.w.Write(p)
	hw.h.Write(p[:n])
	hw.n += int64(n)
	return n, err
}

func (hw *hashWriter) sum() string { return hex.EncodeToString(hw.h.Sum(nil)) }
