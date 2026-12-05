package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stores returns a SQLite store and, if ACS_TEST_PG is set, a Postgres one.
func stores(t *testing.T) map[string]Store {
	t.Helper()
	ctx := context.Background()
	out := map[string]Store{}
	s, err := Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "acs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	out["sqlite"] = s
	if dsn := os.Getenv("ACS_TEST_PG"); dsn != "" {
		p, err := Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		for _, tbl := range []string{"messages", "agents", "shares"} {
			p.(*sqlStore).db.Exec("DELETE FROM " + tbl)
		}
		t.Cleanup(func() { p.Close() })
		out["postgres"] = p
	}
	return out
}

func hash(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

func TestShares(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			nb := func(id string, burn bool, ttl time.Duration) NewBlob {
				return NewBlob{ID: id, Ciphertext: []byte("ct-" + id), DeleteTokenHash: hash("tok-" + id), Burn: burn, CreatedAt: now, ExpiresAt: now.Add(ttl)}
			}
			for _, b := range []NewBlob{nb("keep", false, time.Hour), nb("burn", true, time.Hour), nb("old", false, -time.Second)} {
				if err := s.CreateShare(ctx, b); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				b, err := s.GetShare(ctx, "keep", now)
				if err != nil || string(b.Ciphertext) != "ct-keep" {
					t.Fatalf("keep: %v %+v", err, b)
				}
			}
			if _, err := s.GetShare(ctx, "burn", now); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetShare(ctx, "burn", now); !errors.Is(err, ErrNotFound) {
				t.Fatalf("burn second read: %v", err)
			}
			if _, err := s.GetShare(ctx, "old", now); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expired: %v", err)
			}
			if err := s.DeleteShare(ctx, "keep", hash("wrong")); !errors.Is(err, ErrForbidden) {
				t.Fatalf("wrong token: %v", err)
			}
			if err := s.DeleteShare(ctx, "keep", hash("tok-keep")); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetShare(ctx, "keep", now); !errors.Is(err, ErrNotFound) {
				t.Fatalf("deleted: %v", err)
			}
			if n, err := s.PurgeExpired(ctx, now); err != nil || n != 1 {
				t.Fatalf("purge: %d %v", n, err)
			}
		})
	}
}

func TestBurnIsAtomic(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			if err := s.CreateShare(ctx, NewBlob{ID: "race", Ciphertext: []byte("x"), DeleteTokenHash: hash("t"), Burn: true, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			var wins atomic.Int32
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() {
					if _, err := s.GetShare(ctx, "race", now); err == nil {
						wins.Add(1)
					}
				})
			}
			wg.Wait()
			if wins.Load() != 1 {
				t.Fatalf("burn share read %d times", wins.Load())
			}
		})
	}
}

func TestMessages(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			for _, id := range []string{"bob", "carol"} {
				if err := s.PutAgent(ctx, Agent{ID: id, SignPub: []byte("pub-" + id), AgeRecipient: "age1" + id, CreatedAt: now}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.PutAgent(ctx, Agent{ID: "bob", SignPub: []byte("pub-bob"), AgeRecipient: "age1bob", CreatedAt: now}); err != nil {
				t.Fatalf("re-register: %v", err)
			}
			a, err := s.GetAgent(ctx, "bob")
			if err != nil || a.AgeRecipient != "age1bob" {
				t.Fatalf("agent: %v %+v", err, a)
			}
			put := func(id string, burn bool) {
				if err := s.PutMessage(ctx, NewBlob{ID: id, AgentID: "bob", Ciphertext: []byte("ct"), DeleteTokenHash: hash(id), Burn: burn, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
			}
			put("m1", false)
			put("m2", true)
			put("m3", false)
			list, err := s.ListMessages(ctx, "bob", now)
			if err != nil || len(list) != 3 || list[0].Size != 2 {
				t.Fatalf("list: %v %+v", err, list)
			}
			if n, _ := s.CountMessages(ctx, "bob", now); n != 3 {
				t.Fatalf("count %d", n)
			}
			if _, err := s.GetMessage(ctx, "carol", "m1", now); !errors.Is(err, ErrNotFound) {
				t.Fatalf("carol read bob's message: %v", err)
			}
			if _, err := s.GetMessage(ctx, "bob", "m2", now); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetMessage(ctx, "bob", "m2", now); !errors.Is(err, ErrNotFound) {
				t.Fatalf("burned message read twice: %v", err)
			}
			if err := s.DeleteMessage(ctx, "m1", "carol", nil); !errors.Is(err, ErrNotFound) {
				t.Fatalf("carol deleted bob's message: %v", err)
			}
			if err := s.DeleteMessage(ctx, "m1", "bob", nil); err != nil {
				t.Fatal(err)
			}
			if err := s.DeleteMessage(ctx, "m3", "", hash("m3")); err != nil {
				t.Fatalf("sender retract: %v", err)
			}
			if list, _ := s.ListMessages(ctx, "bob", now); len(list) != 0 {
				t.Fatalf("left over: %+v", list)
			}
		})
	}
}

func TestStats(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			if st, err := s.Stats(ctx, now); err != nil || st != (Stats{}) {
				t.Fatalf("empty: %v %+v", err, st)
			}
			blob := func(id, agent string, ttl time.Duration) NewBlob {
				return NewBlob{ID: id, AgentID: agent, Ciphertext: []byte("0123456789"), DeleteTokenHash: hash(id), CreatedAt: now, ExpiresAt: now.Add(ttl)}
			}
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}
			must(s.CreateShare(ctx, blob("s1", "", time.Hour)))
			must(s.CreateShare(ctx, blob("s2", "", time.Hour)))
			must(s.CreateShare(ctx, blob("expired", "", -time.Second)))
			must(s.PutAgent(ctx, Agent{ID: "a1", SignPub: make([]byte, 32), AgeRecipient: "age1x", CreatedAt: now}))
			must(s.PutMessage(ctx, blob("m1", "a1", time.Hour)))
			st, err := s.Stats(ctx, now)
			want := Stats{Shares: 2, ShareBytes: 20, Messages: 1, MessageBytes: 10, Agents: 1}
			if err != nil || st != want {
				t.Fatalf("got %+v %v, want %+v", st, err, want)
			}
		})
	}
}
