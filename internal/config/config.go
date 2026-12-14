// Package config reads and writes nivue's per-user settings and the
// identity this computer uses with cameras. Both live in
// <user config dir>/nivue and are shared by the command line and the app.
package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Klinola/nivue/internal/engine"
	"github.com/Klinola/nivue/internal/media"
	"github.com/Klinola/nivue/internal/ptpip"
)

// Config is config.toml.
type Config struct {
	Library string   `toml:"library"`
	Name    string   `toml:"name,omitempty"`  // library file pattern; empty means the default
	Kinds   []string `toml:"kinds,omitempty"` // kinds to copy; empty means all
	Missing string   `toml:"missing,omitempty"`
	Host    string   `toml:"host,omitempty"` // fixed camera address; empty means discover
	Watch   Duration `toml:"watch_interval,omitempty"`
	// Manual makes the app copy only files picked in the card browser
	// instead of everything new. The command line ignores it.
	Manual bool `toml:"manual,omitempty"`
	// Backup is a second location that mirrors the library, verified file
	// by file. Empty means none.
	Backup string `toml:"backup,omitempty"`
}

// RestoreMissing reports whether files deleted from the library are copied
// again.
func (c Config) RestoreMissing() bool { return c.Missing == "restore" }

// Duration is a time.Duration written as "1m", "30s".
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) (err error) {
	d.Duration, err = time.ParseDuration(string(b))
	return err
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// IsZero lets omitempty drop an unset interval.
func (d Duration) IsZero() bool { return d.Duration == 0 }

// Dir is <user config dir>/nivue.
func Dir() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "nivue"), nil
}

// Load reads the config file at path, or the default file when path is
// empty. A missing file yields the zero Config. It returns the path used.
func Load(path string) (Config, string, error) {
	var c Config
	if path == "" {
		dir, err := Dir()
		if err != nil {
			return c, "", err
		}
		path = filepath.Join(dir, "config.toml")
	}
	_, err := toml.DecodeFile(path, &c)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", path, err)
	}
	return c, path, err
}

// Save writes the config to path, replacing the file atomically.
func (c Config) Save(path string) error {
	var buf bytes.Buffer
	buf.WriteString("# nivue settings\n")
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// The camera remembers the GUID and name that completed pairing, so they are
// generated once per machine and kept next to the config.
type identityFile struct {
	GUID string `json:"guid"`
	Name string `json:"name"`
}

// LoadIdentity returns this computer's PTP/IP identity, creating it on first
// use. It also returns the file's path.
func LoadIdentity() (ptpip.Identity, string, error) {
	dir, err := Dir()
	if err != nil {
		return ptpip.Identity{}, "", err
	}
	path := filepath.Join(dir, "identity.json")
	var f identityFile
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		var g [16]byte
		if _, err := rand.Read(g[:]); err != nil {
			return ptpip.Identity{}, "", err
		}
		host, _ := os.Hostname()
		if host == "" {
			host = "computer"
		}
		f = identityFile{GUID: hex.EncodeToString(g[:]), Name: "nivue@" + host}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return ptpip.Identity{}, "", err
		}
		b, _ = json.MarshalIndent(f, "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			return ptpip.Identity{}, "", err
		}
	case err != nil:
		return ptpip.Identity{}, "", err
	default:
		if err := json.Unmarshal(b, &f); err != nil {
			return ptpip.Identity{}, "", fmt.Errorf("%s: %w", path, err)
		}
	}
	g, err := hex.DecodeString(f.GUID)
	if err != nil || len(g) != 16 {
		return ptpip.Identity{}, "", fmt.Errorf("%s: guid must be 32 hex digits", path)
	}
	id := ptpip.Identity{Name: f.Name}
	copy(id.GUID[:], g)
	return id, path, nil
}

// EngineOptions turns the copy settings into engine options.
func (c Config) EngineOptions() engine.Options {
	opt := engine.Options{RestoreMissing: c.RestoreMissing()}
	for _, k := range c.Kinds {
		k = strings.ToUpper(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if opt.Kinds == nil {
			opt.Kinds = map[media.Kind]bool{}
		}
		opt.Kinds[media.Kind(k)] = true
	}
	return opt
}
