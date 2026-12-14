package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Klinola/nivue/internal/ptp"
)

// rawAllowed lists the operations "nivue raw" may send. It is an allowlist
// so that exploration can never reach DeleteObject, FormatStore, SendObject,
// property writes or similar. Mode changes are included because they only
// affect the current session, not the card.
var rawAllowed = map[ptp.OpCode]string{
	0x1001: "GetDeviceInfo",
	0x1004: "GetStorageIDs",
	0x1005: "GetStorageInfo",
	0x1006: "GetNumObjects",
	0x1007: "GetObjectHandles",
	0x1008: "GetObjectInfo",
	0x1009: "GetObject",
	0x100A: "GetThumb",
	0x1014: "GetDevicePropDesc",
	0x1015: "GetDevicePropValue",
	0x101B: "GetPartialObject",
	0x90C2: "Nikon.ChangeCameraMode",
	0x90C7: "Nikon.GetEvent",
	0x90C8: "Nikon.DeviceReady",
	0x90CC: "Nikon.GetPictCtrlData",
	0x90CF: "Nikon.GetPicCtrlCapability",
	0x941C: "Nikon.GetEventEx",
	0x9421: "Nikon.GetObjectSize",
	0x9431: "Nikon.GetPartialObjectEx",
	0x9434: "Nikon.GetObjectsMetaData",
	0x9435: "Nikon.ChangeApplicationMode",
	0x9439: "Nikon.GetVendorCodes",
	0x943A: "Nikon.GetDevicePropDescEx",
	0x943B: "Nikon.GetDevicePropValueEx",
}

func cmdRaw(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("raw", flag.ExitOnError)
	c.register(fs)
	session := fs.Bool("session", true, "open a session before the operations")
	save := fs.String("save", "", "write each data phase to DIR/NN_OPCODE.bin")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `usage: nivue raw [flags] OP[:P1[:P2...]]...

Runs read-only or session-mode operations in one session and prints each
response. Codes and parameters are hex. Example:
  nivue raw 1015:D1F0 9435:1 1008:11004000

"sleep:MS" pauses between operations. Only allowlisted operations are sent.`)
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() == 0 {
		fs.Usage()
		return errors.New("no operations given")
	}

	type call struct {
		op     ptp.OpCode
		params []uint32
		sleep  time.Duration
	}
	var calls []call
	for _, a := range fs.Args() {
		parts := strings.Split(a, ":")
		if parts[0] == "sleep" && len(parts) == 2 {
			ms, err := strconv.Atoi(parts[1])
			if err != nil {
				return fmt.Errorf("bad sleep %q", a)
			}
			calls = append(calls, call{sleep: time.Duration(ms) * time.Millisecond})
			continue
		}
		var nums []uint32
		for _, p := range parts {
			v, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(p), "0x"), 16, 32)
			if err != nil {
				return fmt.Errorf("bad number %q in %q", p, a)
			}
			nums = append(nums, uint32(v))
		}
		op := ptp.OpCode(nums[0])
		if _, ok := rawAllowed[op]; !ok || nums[0] > 0xFFFF {
			return fmt.Errorf("operation 0x%04X is not on the read-only allowlist", nums[0])
		}
		calls = append(calls, call{op: op, params: nums[1:]})
	}

	conn, done, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer done()
	go func() {
		for ev := range conn.Events() {
			fmt.Printf("  event %v params % X\n", ev.Code, ev.Params)
		}
	}()
	cl := ptp.Client{T: conn}
	if *session {
		if err := cl.OpenSession(1); err != nil {
			return err
		}
		defer cl.CloseSession()
	}
	if *save != "" {
		if err := os.MkdirAll(*save, 0o755); err != nil {
			return err
		}
	}
	for i, k := range calls {
		if k.sleep > 0 {
			time.Sleep(k.sleep)
			continue
		}
		var data bytes.Buffer
		resp, err := conn.Transact(k.op, k.params, &data)
		var pe *ptp.Error
		if err != nil && !errors.As(err, &pe) {
			return err
		}
		fmt.Printf("%-28s % X -> %v params % X, %d data bytes\n",
			rawAllowed[k.op], k.params, resp.Code, resp.Params, data.Len())
		if *save != "" && data.Len() > 0 {
			name := filepath.Join(*save, fmt.Sprintf("%02d_%04X.bin", i, uint16(k.op)))
			if err := os.WriteFile(name, data.Bytes(), 0o644); err != nil {
				return err
			}
		}
		if data.Len() > 0 {
			b := data.Bytes()
			if len(b) > 256 {
				b = b[:256]
			}
			fmt.Printf("  % x\n", b)
		}
	}
	time.Sleep(300 * time.Millisecond) // let trailing events print
	return nil
}
