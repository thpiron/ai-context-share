package identity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Received is what `acs reply` needs to know about a message that was read:
// metadata only, never content. Entries are kept for ReceivedRetention.
type Received struct {
	ServerID   string    `json:"server_id"` // the inbox message id on the server
	ID         string    `json:"id"`        // the sender's message id
	Thread     string    `json:"thread"`
	From       string    `json:"from"`
	FromName   string    `json:"from_name,omitempty"`
	To         []string  `json:"to"`
	Subject    string    `json:"subject,omitempty"`
	Server     string    `json:"server"`
	ReceivedAt time.Time `json:"received_at"`
}

const ReceivedRetention = 30 * 24 * time.Hour

var ErrNotReceived = errors.New("no message with that id was read here in the last 30 days: read it first with `acs read`")

func receivedPath(dir string) string { return filepath.Join(dir, "received.json") }

func loadReceived(dir string) ([]Received, error) {
	b, err := os.ReadFile(receivedPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs []Received
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, fmt.Errorf("received.json: %w", err)
	}
	return rs, nil
}

// RecordReceived remembers a message that was read, and forgets entries
// older than ReceivedRetention.
func RecordReceived(dir string, r Received, now time.Time) error {
	rs, err := loadReceived(dir)
	if err != nil {
		return err
	}
	kept := []Received{}
	for _, old := range rs {
		if now.Sub(old.ReceivedAt) < ReceivedRetention && old.ServerID != r.ServerID {
			kept = append(kept, old)
		}
	}
	kept = append(kept, r)
	b, err := json.MarshalIndent(kept, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(receivedPath(dir), b)
}

// FindReceived looks a read message up by its server id or its message id.
func FindReceived(dir, ref string) (*Received, error) {
	rs, err := loadReceived(dir)
	if err != nil {
		return nil, err
	}
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].ServerID == ref || rs[i].ID == ref {
			return &rs[i], nil
		}
	}
	return nil, ErrNotReceived
}
