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
}

// Identity is an agent's private key material.
type Identity struct {
	AgeID   *age.X25519Identity
	SignKey ed25519.PrivateKey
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

// Save writes the identity with 0600 permissions, refusing to overwrite.
func Save(dir string, id *Identity) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(fileFormat{Version: 1, AgeIdentity: id.AgeID.String(), SignSeed: id.SignKey.Seed()}, "", "  ")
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
	a, err := age.ParseX25519Identity(f.AgeIdentity)
	if err != nil {
		return nil, fmt.Errorf("identity file: %w", err)
	}
	if len(f.SignSeed) != ed25519.SeedSize {
		return nil, errors.New("identity file: bad signing key")
	}
	return &Identity{AgeID: a, SignKey: ed25519.NewKeyFromSeed(f.SignSeed)}, nil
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
	tmp := contactsPath(dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, contactsPath(dir))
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
