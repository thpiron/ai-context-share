package identity

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Config holds settings saved by `acs server` and the installers, so nobody
// has to edit a shell profile. ACS_SERVER and --server take precedence.
type Config struct {
	Server string `json:"server,omitempty"`
}

func configPath(dir string) string { return filepath.Join(dir, "config.json") }

// LoadConfig reads config.json; a missing file is an empty Config.
func LoadConfig(dir string) (Config, error) {
	var c Config
	b, err := os.ReadFile(configPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", configPath(dir), err)
	}
	return c, nil
}

// SaveConfig writes config.json.
func SaveConfig(dir string, c Config) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(configPath(dir), b)
}

// NormalizeServer checks a server URL and returns it without a trailing
// slash. "acs.example.com" becomes "https://acs.example.com".
func NormalizeServer(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("empty server URL")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("%q is not a server URL, such as https://acs.example.com", s)
	}
	return strings.TrimRight(u.String(), "/"), nil
}
