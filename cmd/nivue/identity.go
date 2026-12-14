package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Klinola/nivue/internal/ptpip"
)

// The camera remembers the GUID and name that completed pairing, so they are
// generated once per machine and kept in the user config directory.
type identityFile struct {
	GUID string `json:"guid"`
	Name string `json:"name"`
}

func configDir() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "nivue"), nil
}

func loadIdentity() (ptpip.Identity, string, error) {
	dir, err := configDir()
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
