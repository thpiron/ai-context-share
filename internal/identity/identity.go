// Package identity stores an agent's private keys and its contact book on disk.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"filippo.io/age"

	"github.com/thpiron/ai-context-share/internal/envelope"
)

// Dir returns the config directory: $ACS_HOME, else <UserConfigDir>/acs.
func Dir() (string, error) {
	if d := os.Getenv("ACS_HOME"); d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "acs"), nil
}

type fileFormat struct {
	Version     int    `json:"version"`
	AgeIdentity string `json:"age_identity"`
	SignSeed    []byte `json:"sign_seed"`
	Name        string `json:"name,omitempty"`
}

// Identity is an agent's private key material, and the name it declares in
// the messages it sends.
type Identity struct {
	AgeID   *age.X25519Identity
	SignKey ed25519.PrivateKey
	Name    string // self-declared, unverified by recipients; may be empty
}

func (id *Identity) ID() string                 { return id.Sender().ID() }
func (id *Identity) SignPub() ed25519.PublicKey { return id.SignKey.Public().(ed25519.PublicKey) }
func (id *Identity) AgeRecipient() string       { return id.AgeID.Recipient().String() }
func (id *Identity) Sender() envelope.Sender {
	return envelope.Sender{SignKey: id.SignKey, AgeID: id.AgeID}
}

var ErrNoIdentity = errors.New("no identity found: run `acs init` first")

func path(dir string) string { return filepath.Join(dir, "identity.json") }

// Generate creates a fresh identity.
func Generate() (*Identity, error) {
	a, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, err
	}
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Identity{AgeID: a, SignKey: sk}, nil
}

// Remove deletes the identity's key file. Contacts are kept. Irreversible.
func Remove(dir string) error {
	err := os.Remove(path(dir))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoIdentity
	}
	return err
}

func (id *Identity) file() fileFormat {
	return fileFormat{Version: 1, AgeIdentity: id.AgeID.String(), SignSeed: id.SignKey.Seed(), Name: id.Name}
}

func (f fileFormat) identity() (*Identity, error) {
	a, err := age.ParseX25519Identity(f.AgeIdentity)
	if err != nil {
		return nil, fmt.Errorf("identity file: %w", err)
	}
	if len(f.SignSeed) != ed25519.SeedSize {
		return nil, errors.New("identity file: bad signing key")
	}
	if err := CheckName(f.Name); err != nil {
		return nil, fmt.Errorf("identity file: %w", err)
	}
	return &Identity{AgeID: a, SignKey: ed25519.NewKeyFromSeed(f.SignSeed), Name: f.Name}, nil
}

// CheckName validates a self-declared name.
func CheckName(name string) error {
	if strings.TrimSpace(name) != name {
		return errors.New("name must not start or end with spaces")
	}
	return envelope.CheckText("name", name, envelope.MaxName)
}

// Save writes the identity with 0600 permissions, refusing to overwrite.
func Save(dir string, id *Identity) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(id.file(), "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path(dir), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("identity already exists at %s", path(dir))
		}
		return err
	}
	defer f.Close()
	_, err = f.Write(b)
	return err
}

// replace overwrites the identity file atomically.
func replace(dir string, id *Identity) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(id.file(), "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path(dir), b)
}

// SetName changes the name this agent declares. Empty removes it.
func SetName(dir, name string) (*Identity, error) {
	if err := CheckName(name); err != nil {
		return nil, err
	}
	id, err := Load(dir)
	if err != nil {
		return nil, err
	}
	if id.Name == name {
		return id, nil
	}
	id.Name = name
	return id, replace(dir, id)
}

// writeFileAtomic writes b to p with 0600 permissions through a rename, so a
// crash never leaves a half-written file.
func writeFileAtomic(p string, b []byte) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Load reads the identity from dir.
func Load(dir string) (*Identity, error) {
	b, err := os.ReadFile(path(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoIdentity
	}
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("identity file: %w", err)
	}
	return f.identity()
}

// Contacts maps an alias to a pinned agent id.
type Contacts map[string]string

func contactsPath(dir string) string { return filepath.Join(dir, "contacts.json") }

func LoadContacts(dir string) (Contacts, error) {
	c := Contacts{}
	b, err := os.ReadFile(contactsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	return c, json.Unmarshal(b, &c)
}

func SaveContacts(dir string, c Contacts) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(contactsPath(dir), b)
}

// Resolve turns an alias or a raw agent id into an agent id.
func (c Contacts) Resolve(s string) (string, error) {
	if id, ok := c[s]; ok {
		return id, nil
	}
	if envelope.ValidAgentID(s) {
		return s, nil
	}
	return "", fmt.Errorf("unknown contact %q (not an alias nor an agent id)", s)
}

// AliasOf returns the alias pinned for id, if any.
func (c Contacts) AliasOf(id string) string {
	names := make([]string, 0, len(c))
	for k, v := range c {
		if v == id {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}
