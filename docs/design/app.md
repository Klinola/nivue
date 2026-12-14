# Desktop app design

Status: agreed direction, not yet built.

## Shape

One process, built with [Wails v3](https://v3.wails.io). It holds the
camera session, the sync engine and the window, and it keeps running in the
system tray after the window closes.

```
┌──────────────────────── nivue (one process) ────────────────────────┐
│  camera manager ── owns the only PTP/IP session to each body        │
│  engine         ── sync runs, queue, progress events                │
│  library        ── state database, files, verification              │
│  app service    ── methods + event stream for every front end       │
└────────▲──────────────────▲─────────────────────▲───────────────────┘
         │                  │                     │
     window (web UI)    tray icon + menu    local API (later): CLI,
                                            scripts, agents
```

Rules:

- **One owner per camera.** A body accepts one PTP/IP client at a time, so
  only the camera manager talks to it. Everything else asks the manager:
  sync, browsing the card, reading status.
- **The engine stays UI-free.** The app service adapts `engine.Reporter`
  events into front-end events. The CLI keeps working without the app.
- **The front end is plain web code** in `app/frontend`, bundled into the
  binary. It reaches Go only through the app service's bound methods and
  events, so a browser front end or a local HTTP API can reuse the same
  service later.
- **Nothing on the camera is modified by sync or import.** Writing camera
  settings (clock, owner info) is a separate, explicit action on the Camera
  screen.

## Screens

| Screen | Purpose | Phase |
|---|---|---|
| Overview | Camera status, current sync, card safety, recent shoots, library summary | 1 |
| Import | Browse the card grouped by shoot, pick and import, see what is already in the library | 2 |
| Tasks | Queue with per-file progress, reorder, pause and resume, failures with retry, history | 1 |
| Library | Shoots, culling (pick, reject, stars), details panel, ratings written to XMP | 3 |
| Camera | Battery, card space, shutter count, firmware, clock sync, owner info, lens stats | 4 |
| Settings | Library folder, folder and name templates with live preview, routing by kind, second copy, deletion policy, background behaviour, language | 1 |
| Tray | Status, pause and resume, open window, pick and import, last import | 1 |

"Card safety" says a card is safe to format only when every file on it is in
the library and in the second-copy location, and both copies are verified.

## Visual language

The look follows the film-era camera bodies the Z f is styled after: black
leatherette, a brushed silver top plate, engraved type, and one vermilion
mark colour. Interfaces avoid soft cards, gradients used as decoration, and
pill buttons.

Tokens:

| Token | Value | Use |
|---|---|---|
| body | `#0E0E0D` with a fine two-layer dot texture | window background |
| plate | `#C3C4C1`, vertical brush lines | sidebar, title nameplates |
| card | `#161615`, 1 px `#2B2B29`, 3 px radius | panels |
| text | `#ECEBE4`; muted `#B4B3AA`; faint `#A3A29A` | all reach 4.5:1 on card |
| mark | `#E2592A`, text on it `#140804` | index marks, primary actions |
| imprint | `#FF8A3D` with glow | date imprint on thumbnails |
| LCD | `#A9AE98`, text `#141810` | status strip |

Type: Jost for text and engraved labels (upper case, 0.16–0.3 em tracking),
IBM Plex Mono for numbers, paths and file names. Both are under the SIL Open
Font License and ship inside the app. No web fonts are fetched at run time.

Components:

- **LCD strip** at the top of every screen: body, battery segments, free space
  per slot, sync count (blinks when paused), rate.
- **Nameplate**: the screen title on a small brushed plate with two screws.
- **Dial**: a knurled scale that turns so the current value sits under a
  fixed index mark. Used for sync progress.
- **Scale bar**: a progress bar with a tick ruler above it, like a lens
  distance scale.
- **Frame counter**: a small dark window with a number, for counts.
- **Film strip**: contact-sheet rows with sprocket holes, an edge code, a
  frame number (the shutter count) and an orange date imprint.
- **Meter**: a needle gauge on a cream face, for battery.
- Buttons and chips are square-cornered, upper-case labels; the primary
  action is the mark colour.

The reference mockup lives outside the repository; this section is the
source of truth for the look.

## Data the screens need

| Need | Source | Status |
|---|---|---|
| Files on the card, sizes, capture times | `GetObjectsMetaData`, `GetObjectSize` | works |
| Thumbnails for the card browser | embedded JPEG preview in each NEF/JPEG via ranged reads | to build |
| In-library state per card file | fingerprint cache + assets table | works |
| Battery, free space, firmware | `GetDevicePropValue` / `GetStorageInfo` | storage works; battery to verify |
| Shutter count | EXIF of the newest file | works |
| Clock and owner info writes | `SetDevicePropValue` | to verify, phase 4 |
| "Like the card" names (`DCIM\100NCZ_F\DSC_0444`) | folder and file number inferred from the object handle | to verify before offering |

## Settings model

Today's `config.toml` holds one library. The app moves to per-camera
settings, keyed by body serial:

```toml
[cameras."<serial>"]
name    = "Z f"
library = 'D:\Photos\Nikon'
folder  = "{yyyy}/{yyyy}-{mm}-{dd}"
file    = "{yyyy}{mm}{dd}-{HH}{MM}{SS}-{shutter}"
missing = "skip"

[cameras."<serial>".kinds]
NEF   = "library"
JPG   = "library"
HIF   = "library"
MOV   = "skip"            # or a folder path

[cameras."<serial>".backup]
path = ''                 # second copy; empty means none
```

The CLI reads the same file.

## Build and layout

```
app/                  Wails application (main package, app service)
app/frontend/         HTML, CSS and JS; no framework until one is needed
internal/...          unchanged; the app imports engine, library, camera
cmd/nivue/            CLI, unchanged
```

Windows is the first target. The app is built with `CGO_ENABLED=0` where
Wails allows it, so it can be cross-compiled like the CLI.

## Phases

1. App shell: window, tray, start at sign-in, Overview, Tasks, Settings,
   background sync through the camera manager.
2. Card browser and selective import, shoots, second-copy backup, card safety.
3. Library: browsing, culling, XMP ratings, search, stats.
4. Camera screen and settings writes.
5. Remote shooting; hooks, notifications and an agent-facing API.
