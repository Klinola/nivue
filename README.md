<p align="center"><img src="app/frontend/icon.png" width="128" alt="nivue"></p>

# nivue

nivue lets a computer talk to Nikon cameras over Wi-Fi. It discovers the
camera on the local network, connects with PTP/IP and reads the memory card.
It does not rely on the camera's upload marks.

The first goal is reliable incremental sync from a Nikon Z f to a local photo
library. The longer-term goal is an open base for other camera workflows:
browsing, status, settings and tethered shooting.

> **Status: early.** Incremental sync from a Nikon Z f over Wi-Fi works and
> is tested on hardware. There is no GUI yet. See
> [docs/design/sync.md](docs/design/sync.md) for how sync works.

nivue is non-destructive. It never deletes, formats or modifies anything on
the camera.

nivue is an independent project. It is not affiliated with or endorsed by
Nikon. "Nikon" and "Z f" are trademarks of Nikon Corporation.

## Requirements

- A Nikon body with built-in Wi-Fi in **Connect to computer** mode, on the same
  network as the computer. Developed against the Z f.
- Go 1.26 or newer to build from source.

## Build

```sh
make build        # ./nivue
make dist         # cross-compiled binaries in ./dist
```

## First run

1. On the camera, create a **new** *Connect to computer* profile for your
   network and start pairing. Keep any profile you use with Wireless
   Transmitter Utility separate.
2. Quit Wireless Transmitter Utility. The camera accepts one client at a time.
3. On the computer:

   ```sh
   nivue discover          # the camera should show up; apps=PAIR while pairing
   nivue pair              # compare the code with the one on the camera
   nivue probe -trace zf.trace
   ```

Then sync:

```sh
nivue sync -library "D:/Photos/Nikon" -dry-run   # show what would be copied
nivue sync -library "D:/Photos/Nikon"            # copy new files, newest first
nivue watch -library "D:/Photos/Nikon"           # keep syncing while the camera is around
nivue status -library "D:/Photos/Nikon"
nivue verify -library "D:/Photos/Nikon"          # re-hash everything in the library
```

Files are named by capture time and shutter count, for example
`2026/2026-12-14/20261214-200956-0444.NEF`; a RAW + JPEG pair shares the
stem. Files already in the library, including ones copied there by other
tools, are recognised by their EXIF identity and not copied again. Files you
delete from the library are not brought back unless you pass
`-restore-missing`.

Settings can live in `<user config dir>/nivue/config.toml`:

```toml
library = "D:/Photos/Nikon"
kinds   = ["NEF", "JPG", "MOV"]   # default: all
missing = "skip"                  # or "restore"
watch_interval = "1m"
```

Diagnostics: `nivue probe` checks the camera's PTP operations one by one and
writes a report, `nivue ls` / `nivue get` list and fetch single files, and
`nivue raw` sends allowlisted read-only operations. Every command accepts
`-host ADDR` to skip discovery and `-trace FILE` to record the packet
exchange.

## Layout

```
cmd/nivue            command-line interface
internal/discovery   mDNS discovery of PTP/IP cameras
internal/ptpip       PTP/IP transport: handshake, transactions, events, streaming
internal/ptp         PTP codes, datasets, typed read-only operations
internal/nikon       Nikon vendor operations (pairing, object access)
internal/camera      camera interface used by sync
internal/media       EXIF identity and download verification
internal/library     library layout, naming, reconciliation
internal/state       SQLite state database
internal/engine      sync planning and execution
docs/design          design notes
```

The packages are internal until the interfaces have settled on real
hardware.

## License

[Apache-2.0](LICENSE)
