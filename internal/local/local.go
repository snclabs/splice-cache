// Package local manages the per-user runtime file through which a locally
// started demo server and the CLI find each other without any setup.
package local

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Info is what a local server publishes for the CLI of the same user.
type Info struct {
	Addr      string `json:"addr"`
	AdminAddr string `json:"admin_addr"`
	Token     string `json:"token"`
	PID       int    `json:"pid"`
	Mode      string `json:"mode"`
}

// Dir returns the runtime directory: override, or the user's configuration
// directory. It is created with owner-only access.
func Dir(override string) (string, error) {
	dir := override
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			base = os.TempDir()
		}
		dir = filepath.Join(base, "splicecache")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// Path names the runtime file of the server on a port.
func Path(dir string, port int) string {
	return filepath.Join(dir, fmt.Sprintf("local-%d.json", port))
}

// Write stores the runtime file readable by its owner only.
func Write(path string, info Info) error {
	raw, _ := json.MarshalIndent(info, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Read loads a runtime file.
func Read(path string) (*Info, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var info Info
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &info, nil
}
