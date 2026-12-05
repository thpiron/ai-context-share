package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"filippo.io/age"
	"filippo.io/age/armor"

	"github.com/thpiron/ai-context-share/internal/envelope"
)

// bundle is an exported identity: keys, name, contacts and blocked senders.
type bundle struct {
	Version  int        `json:"version"`
	Identity fileFormat `json:"identity"`
	Contacts Contacts   `json:"contacts"`
	Blocked  Blocked    `json:"blocked,omitempty"`
}

// Export returns the identity, contacts and blocked senders of dir, encrypted with a
// passphrase (age scrypt) and ASCII-armored.
func Export(dir string, passphrase []byte) ([]byte, error) {
	if len(passphrase) == 0 {
		return nil, errors.New("export: empty passphrase")
	}
	id, err := Load(dir)
	if err != nil {
		return nil, err
	}
	cs, err := LoadContacts(dir)
	if err != nil {
		return nil, err
	}
	bl, err := LoadBlocked(dir)
	if err != nil {
		return nil, err
	}
	pt, err := json.Marshal(bundle{Version: 1, Identity: id.file(), Contacts: cs, Blocked: bl})
	if err != nil {
		return nil, err
	}
	r, err := age.NewScryptRecipient(string(passphrase))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	aw := armor.NewWriter(&buf)
	w, err := age.Encrypt(aw, r)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(pt); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if err := aw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ImportResult says what Import changed.
type ImportResult struct {
	Identity      *Identity
	ContactsAdded int
}

// Import restores an exported identity into dir. It refuses to replace a
// different existing identity, or to repoint an existing alias, unless force.
func Import(dir string, data, passphrase []byte, force bool) (*ImportResult, error) {
	id, err := age.NewScryptIdentity(string(passphrase))
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(armor.NewReader(bytes.NewReader(data)), id)
	if err != nil {
		return nil, fmt.Errorf("import: wrong passphrase or not an acs identity export: %w", err)
	}
	pt, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var b bundle
	if err := json.Unmarshal(pt, &b); err != nil || b.Version != 1 {
		return nil, errors.New("import: not an acs identity export")
	}
	in, err := b.Identity.identity()
	if err != nil {
		return nil, err
	}
	cur, err := Load(dir)
	switch {
	case errors.Is(err, ErrNoIdentity):
	case err != nil:
		return nil, err
	case cur.ID() != in.ID() && !force:
		return nil, fmt.Errorf("import: %s already holds agent %s; use --force to replace it (its keys will be lost)", dir, cur.ID())
	}
	cs, err := LoadContacts(dir)
	if err != nil {
		return nil, err
	}
	added := 0
	for alias, aid := range b.Contacts {
		if old, ok := cs[alias]; ok && old != aid && !force {
			return nil, fmt.Errorf("import: alias %q is %s here but %s in the export; use --force to take the export's", alias, old, aid)
		}
		if cs[alias] != aid {
			added++
		}
		cs[alias] = aid
	}
	if err := replace(dir, in); err != nil {
		return nil, err
	}
	if err := SaveContacts(dir, cs); err != nil {
		return nil, err
	}
	if len(b.Blocked) > 0 {
		bl, err := LoadBlocked(dir)
		if err != nil {
			return nil, err
		}
		for _, aid := range b.Blocked {
			if !envelope.ValidAgentID(aid) {
				return nil, fmt.Errorf("import: %q in the blocked list is not an agent id", aid)
			}
		}
		if err := SaveBlocked(dir, append(bl, b.Blocked...)); err != nil {
			return nil, err
		}
	}
	return &ImportResult{Identity: in, ContactsAdded: added}, nil
}
