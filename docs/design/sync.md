# Sync engine design

Status: implemented in `internal/engine`; this note explains the reasoning.

## Goal

Copy every photo and video on the camera that is not yet in the local
library into the library, and verify each copy. Never change anything on the
camera. Behave correctly when:

- the camera has two card slots (overflow, backup, RAW + JPEG split);
- file numbers reset, or the same file name appears on two cards;
- the card is swapped or reformatted;
- files are deleted from the library;
- nivue is killed or the connection drops mid-transfer.

Out of scope for the first version: deleting from the camera, editing
metadata, uploading, GUI.

## What the camera gives us (Z f, Connect to computer)

| Need | Source | Cost |
|---|---|---|
| list of files | `GetObjectsMetaData(storage)`: handle + capture time (±1 s) | 1 request per storage |
| size | `GetObjectSize(handle)` | 1 request per file |
| content | `GetPartialObjectEx(handle, offset, length)` | ~2 MB/s |
| type | handle type byte (inferred: 0x09 NEF, 0x29 JPEG, 0x59 MOV) and the file's first bytes | free / 16 bytes |
| identity | EXIF in the first 128 KiB: body serial, shutter count, DateTimeOriginal + SubSec | 128 KiB per file |
| file name | not available (`GetObjectInfo` is denied) | – |

Handles and capture times are hints, not identities. Handles are derived from
folder and file number, so they repeat across cards. The metadata time is
truncated and can differ from EXIF.

## Identity

Each file is keyed by what the photo is, not by where it sits on the card.

```
capture  = (body serial, shutter count)              photos
           (body serial, capture time, size)         movies (no shutter count)
asset    = capture + kind                            kind: NEF, JPG, HIF, MOV
content  = SHA-256 of the bytes, computed while downloading
```

- RAW + JPEG from one shot share a capture and are two assets.
- Backup mode writes the same asset to both slots. It is downloaded once, and
  the second copy is only recorded as seen.
- Shutter count was checked on four files: it increases per shot and is
  shared by a RAW + JPEG pair. Whether it counts electronic-shutter frames and
  what happens in high-speed bursts is still open. If two different files ever
  share an asset key, the content hash tells them apart and the second file
  gets a `-2` suffix instead of being skipped.

Reading 128 KiB per file costs about 0.06 s, or roughly 20 s for a card of
350 files. To avoid paying that on every sync, the result is cached under the
file's on-camera fingerprint:

```
fingerprint = (body serial, storage ID, handle, size, metadata time)
```

A fingerprint that is already cached maps straight to its asset. A new
fingerprint, for example after a card swap or a new shot, is resolved by
reading its header. A stale cache entry can cause at most one unnecessary
header read. It can never cause a file to be skipped: before a file is
skipped, its asset key must match a library record whose size also matches.

## Local state

There are two sources of truth, and they are reconciled at the start of every
run.

1. **The library on disk**, the directory the user chose. It is the product.
2. **A SQLite database** at `<library>/.nivue/state.db` (pure-Go driver
   `modernc.org/sqlite`, so no cgo and cross-compilation keeps working). It
   travels with the library, so moving or restoring the library keeps its
   state.

```sql
assets(id, serial, shutter, kind, captured, size, sha256, path, added_at)
seen(fingerprint PRIMARY KEY, asset_id, last_seen)     -- header cache
runs(id, started, finished, camera, found, copied, failed, note)
```

Reconciliation at startup:

- **DB row, file present with the same size:** in the library.
- **DB row, file missing:** the user deleted it. What happens next is the
  `missing` policy below.
- **File in the library without a DB row:** usually a crash between rename
  and commit, or files copied in by hand. Adopt it: read its EXIF, hash it,
  insert the row.
- Full re-hashing of the library is a separate command (`nivue verify`),
  not part of every sync.

## Sync run

```
discover → connect → plan → download (one at a time) → close
```

1. **Snapshot the camera.** Get the storage IDs (skipping empty slots), then
   `GetObjectsMetaData` and `GetObjectSize` for each file. Resolve each
   fingerprint to an asset key, from the cache or a header read.
2. **Plan.** This is a pure function of (snapshot, DB, library state) that
   returns the list of downloads. It has no I/O, so every edge case above can
   be tested without a camera.
   - Skip the file if its asset is in the library with the same size.
   - Skip it if its asset is already queued from the other slot.
   - Skip it if its kind is excluded by config.
   - Otherwise download it. Order: newest first, so the shots of the day
     arrive first.
3. **Download** each file:
   - Write to `<library>/.nivue/partial/<asset>.part`, in chunks of 4 MiB
     through `GetPartialObjectEx`.
   - If a `.part` already exists for the same asset and its size is smaller,
     resume from its length. Hash the existing part first, then continue the
     hash.
   - Verify:
     - the byte count matches `GetObjectSize`;
     - the structure is complete: for NEF/TIFF, all strip and JPEG ranges end
       inside the file; for JPEG, it ends with `FFD9`; for MOV, the top-level
       atoms add up to the file size;
     - the EXIF identity re-read from the downloaded file matches the planned
       asset.
   - `fsync`, rename into place, insert the DB row in the same step. Only
     then move on.
   - On failure, keep the `.part` and retry later (see below). The file is
     never left half-written at its final path.
4. **Close the session** and record the run.

The camera exposes no checksum. Structural checks plus the EXIF round-trip
are the strongest integrity checks available without reading every file
twice.

## Errors and reconnection

- A transport error during a file (timeout, reset) closes the connection,
  waits with backoff (1 s, 2 s, 4 s … capped at 60 s), reconnects, and resumes
  the same `.part` from where it stopped.
- `AccessDenied`, `InvalidObjectHandle`, or a size that changed: re-snapshot.
  The card may have changed.
- The same file failing three times in a run is skipped for that run and
  reported.
- `InitFail` at connect means the camera no longer trusts this identity
  (wrong profile, re-paired elsewhere). Report it and point to `nivue pair`.

## Library layout and names

The original camera file name is not available over this connection. The
proposal is to build names from capture data, so they are unique, sort by
time, and RAW + JPEG share a stem:

```
<library>/2026/2026-12-14/20261214-200956-0424.NEF
<library>/2026/2026-12-14/20261214-200956-0424.JPG
```

Format: `date-time-shuttercount`, with the date and time from EXIF local
time. The pattern is configurable. A `{camname}` field (for example
`DSC_0444`, rebuilt from the file number in the handle and the configured
prefix) can be offered as an option, with the caveat that it is inferred.

## Configuration

`<user config dir>/nivue/config.toml`:

```toml
library = "D:/Photos/Nikon"
name    = "{yyyy}/{yyyy}-{mm}-{dd}/{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}"
kinds   = ["NEF", "JPG", "HIF", "MOV"]
missing = "skip"        # skip: files deleted from the library stay deleted
                        # restore: copy them again while still on the camera
```

## Background mode

`nivue watch`:

- Browse mDNS every 10 s. When a paired camera appears, run a sync.
- After the sync, keep the session open and poll `GetObjectsMetaData` every
  30 s, or react to `ObjectAdded` events if the camera sends them (not yet
  observed in this mode). New shots then arrive while the camera stays
  connected.
- On disconnect, go back to browsing.
- One process per library, enforced with a lock file in `.nivue/`.
- Installed as a per-user login item: Task Scheduler on Windows, launchd on
  macOS, a systemd user unit on Linux, through `nivue service install`. That
  comes after `sync` and `watch` are stable.

The camera accepts one client at a time, so WTU and nivue must not both be
enabled for the same camera.

## Code layout

```
internal/camera     Camera interface + implementations
                      nikonwifi: metadata/size/ranged-read path (Z f)
                      standard:  GetObjectInfo/GetObject path (other bodies, USB later)
                    chosen by a capability check at connect time
internal/media      EXIF identity from a header (TIFF, JPEG, Nikon MakerNote),
                    structural verification of NEF/JPEG/MOV
internal/library    layout, naming, partial files, reconciliation
internal/state      SQLite schema and queries
internal/sync       snapshot, plan (pure), executor, retry
cmd/nivue           sync, watch, status, verify
```

`camera.Camera`:

```go
type Camera interface {
	Serial() string
	Storages() ([]Storage, error)            // skips empty slots
	List(storage uint32) ([]Entry, error)    // handle, size, hint time, kind hint
	Read(handle uint32, off, n uint64, w io.Writer) error
}
```

The sync engine only sees this interface. The Z f specifics stay in
`nikonwifi`.

## Delivery order

1. `media`: EXIF identity and structure checks. Tested against the real NEF,
   JPEG and MOV headers saved from the camera.
2. `state` + `library`: schema, naming, reconciliation. Tested with temporary
   directories.
3. `camera` interface + `nikonwifi`.
4. `sync` planner, with table tests for each case in the Goal list, then the
   executor.
5. `nivue sync` end to end on the Z f, including a forced disconnect
   mid-file.
6. `nivue watch`, then `service install`.

## Open questions

- Does the shutter count include electronic-shutter and high-speed frames?
  This can be tested by shooting a short burst in each mode.
- Does the camera send events for new shots while connected?
- Can throughput be improved by moving the camera to 5 GHz?
- HEIF type byte and header layout (shoot one HLG HEIF to check).
