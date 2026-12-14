# nivue

nivue lets a computer talk to Nikon cameras over Wi-Fi. It discovers the
camera on the local network, connects with PTP/IP and reads the memory card.
It does not rely on the camera's upload marks.

The first goal is reliable incremental sync from a Nikon Z f to a local photo
library. The longer-term goal is an open base for other camera workflows:
browsing, status, settings and tethered shooting.

> **Status: early experiment.** The current tool checks which PTP operations
> the camera allows over Wi-Fi. Sync is not implemented yet.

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

`probe` checks `GetDeviceInfo`, `OpenSession`, `GetStorageIDs`,
`GetStorageInfo`, `GetObjectHandles`, `GetObjectInfo`, `GetObject` and
`GetPartialObject` one by one. It downloads the newest NEF into
`./nivue-probe/` and writes a report to `nivue-probe.md`.

Other commands:

```sh
nivue ls                   # list files with handle, size and capture time
nivue get -o DIR HANDLE    # download by handle
```

Every command accepts `-host ADDR` to skip discovery and `-trace FILE` to
record the packet exchange.

## Layout

```
cmd/nivue            command-line interface
internal/discovery   mDNS discovery of PTP/IP cameras
internal/ptpip       PTP/IP transport: handshake, transactions, events, streaming
internal/ptp         PTP codes, datasets, typed read-only operations
internal/nikon       Nikon vendor operations (pairing)
```

The packages are internal until the interfaces have settled on real
hardware.

## License

[Apache-2.0](LICENSE)
