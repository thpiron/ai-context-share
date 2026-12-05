package identity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Blocked is the set of agent ids whose messages are discarded unread.
type Blocked []string

func blockedPath(dir string) string { return filepath.Join(dir, "blocked.json") }

func LoadBlocked(dir string) (Blocked, error) {
	var b Blocked
	if err := readJSON(blockedPath(dir), &b); err != nil {
		return nil, err
	}
	return b, nil
}

func SaveBlocked(dir string, b Blocked) error {
	slices.Sort(b)
	return writeJSON(dir, blockedPath(dir), slices.Compact(b))
}

func (b Blocked) Has(id string) bool { return slices.Contains(b, id) }

// ThreadRetention is how long a thread stays known after its last use.
// Messages live 7 days at most, so a thread older than that has no replies
// left to show.
const ThreadRetention = 30 * 24 * time.Hour

func threadsPath(dir string) string { return filepath.Join(dir, "threads.json") }

// KnownThreads returns the threads this agent took part in, by sending or
// reading a message in them, in the last ThreadRetention. Messages in these
// threads are listed even from senders who aren't contacts: they are answers
// to something this agent sent or chose to read.
func KnownThreads(dir string, now time.Time) (map[string]bool, error) {
	ts := map[string]time.Time{}
	if err := readJSON(threadsPath(dir), &ts); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for t, last := range ts {
		if now.Sub(last) < ThreadRetention {
			out[t] = true
		}
	}
	return out, nil
}

// RecordThread marks a thread as known, and forgets threads unused for
// longer than ThreadRetention.
func RecordThread(dir, thread string, now time.Time) error {
	ts := map[string]time.Time{}
	if err := readJSON(threadsPath(dir), &ts); err != nil {
		return err
	}
	for t, last := range ts {
		if now.Sub(last) >= ThreadRetention {
			delete(ts, t)
		}
	}
	ts[thread] = now
	return writeJSON(dir, threadsPath(dir), ts)
}

// readJSON decodes p into v; a missing file leaves v unchanged.
func readJSON(p string, v any) error {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(p), err)
	}
	return nil
}

func writeJSON(dir, p string, v any) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, b)
}
