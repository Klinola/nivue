// Command nivue-app is the nivue desktop application: background sync with
// a window and a tray icon.
package main

import (
	"embed"
	"fmt"
	"log"
	"os"
	"slices"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

var version = "dev"

//go:embed all:frontend
var assets embed.FS

//go:embed frontend/icon.png
var appIcon []byte

func main() {
	svc, err := newService()
	if err != nil {
		log.Fatal(err)
	}
	background := slices.Contains(os.Args[1:], "--background")

	var window *application.WebviewWindow
	show := func() {
		if window != nil {
			window.Show()
			window.UnMinimise()
			window.Focus()
		}
	}

	app := application.New(application.Options{
		Name:        "nivue",
		Description: "Independent photography software for Nikon cameras",
		Icon:        appIcon,
		Services:    []application.Service{application.NewService(svc)},
		Assets:      application.AssetOptions{Handler: thumbHandler{s: svc, next: application.AssetFileServerFS(assets)}},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               "io.github.klinola.nivue",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { show() },
		},
		Windows: application.WindowsOptions{},
	})
	svc.app = app

	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "main",
		Title:            "nivue",
		Width:            1280,
		Height:           860,
		MinWidth:         900,
		MinHeight:        600,
		URL:              "/",
		Hidden:           background,
		BackgroundColour: application.NewRGB(14, 14, 13),
		Windows: application.WindowsWindow{
			Theme: application.Dark,
			// Match the body colour instead of the system accent colour.
			CustomTheme: application.ThemeSettings{
				DarkModeActive: &application.WindowTheme{
					TitleBarColour:  application.NewRGBPtr(14, 14, 13),
					TitleTextColour: application.NewRGBPtr(0xEC, 0xEB, 0xE4),
					BorderColour:    application.NewRGBPtr(0x2B, 0x2B, 0x29),
				},
				DarkModeInactive: &application.WindowTheme{
					TitleBarColour:  application.NewRGBPtr(14, 14, 13),
					TitleTextColour: application.NewRGBPtr(0x8A, 0x89, 0x82),
					BorderColour:    application.NewRGBPtr(0x2B, 0x2B, 0x29),
				},
			},
		},
	})
	// Closing the window keeps nivue running in the tray.
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		window.Hide()
		e.Cancel()
	})

	setupTray(app, svc, show)

	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var (
	trayMu     sync.Mutex
	trayStatus *application.MenuItem
	trayPause  *application.MenuItem
	trayIcon   *application.SystemTray
	trayMenu   *application.Menu
	trayPaused bool
)

func setupTray(app *application.App, svc *Service, show func()) {
	tray := app.SystemTray.New()
	tray.SetIcon(trayIconPNG)
	tray.SetTooltip("nivue")

	menu := app.NewMenu()
	trayStatus = menu.Add("Waiting for Nikon").SetEnabled(false)
	menu.AddSeparator()
	menu.Add("Open nivue").OnClick(func(*application.Context) { show() })
	menu.Add("Sync now").OnClick(func(*application.Context) { svc.SyncNow() })
	trayPause = menu.Add("Pause").OnClick(func(*application.Context) {
		if svc.Status().Sync.State == "paused" {
			svc.Resume()
		} else {
			svc.Pause()
		}
	})
	menu.Add("Open library folder").OnClick(func(*application.Context) { svc.OpenLibrary() })
	menu.AddSeparator()
	menu.Add("Quit nivue").OnClick(func(*application.Context) { app.Quit() })
	tray.SetMenu(menu)
	tray.OnClick(show)

	trayMu.Lock()
	trayIcon, trayMenu = tray, menu
	trayMu.Unlock()
}

// refreshTray mirrors the status in the tray tooltip and menu.
func refreshTray(st Status) {
	trayMu.Lock()
	defer trayMu.Unlock()
	if trayIcon == nil {
		return
	}
	line := statusLine(st)
	trayIcon.SetTooltip("nivue · " + line)
	trayStatus.SetLabel(line)
	paused := st.Sync.State == "paused"
	if paused != trayPaused {
		trayPaused = paused
		if paused {
			trayPause.SetLabel("Resume")
		} else {
			trayPause.SetLabel("Pause")
		}
	}
	trayMenu.Update()
}

func statusLine(st Status) string {
	s := st.Sync
	switch s.State {
	case "setup":
		return "Setup required"
	case "looking":
		return "Looking for Nikon"
	case "scanning":
		return "Scanning card"
	case "syncing":
		return fmt.Sprintf("Syncing · %d of %d", s.Done+1, s.ToCopy)
	case "reconnecting":
		return "Reconnecting"
	case "idle":
		return "Up to date"
	case "partial":
		return "Completed with errors"
	case "paused":
		return "Paused"
	case "pairing":
		return "Pairing required"
	case "error":
		return "Sync failed"
	}
	return "Waiting for Nikon"
}
