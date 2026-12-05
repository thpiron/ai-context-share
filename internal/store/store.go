// Package store persists opaque ciphertext blobs and agent public keys in
// SQLite or PostgreSQL. It never sees plaintext.
package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

var (
	ErrNotFound  = errors.New("not found")
	ErrForbidden = errors.New("forbidden")
)

// Blob is a stored ciphertext (a share or an inbox message).
type Blob struct {
	ID         string
	AgentID    string // empty for shares
	Ciphertext []byte
	Burn       bool
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// NewBlob holds what is needed to insert a blob.
type NewBlob struct {
	ID              string
	AgentID         string // inbox owner; ignored for shares
	Ciphertext      []byte
	DeleteTokenHash []byte
	Burn            bool
	CreatedAt       time.Time
	ExpiresAt       time.Time
}

type MessageMeta struct {
	ID        string
	Size      int
	Burn      bool
	CreatedAt time.Time
	ExpiresAt time.Time
}

type Agent struct {
	ID           string
	SignPub      []byte
	AgeRecipient string
	CreatedAt    time.Time
}

// Store is the persistence interface used by the server.
type Store interface {
	CreateShare(ctx context.Context, b NewBlob) error
	GetShare(ctx context.Context, id string, now time.Time) (*Blob, error)
	DeleteShare(ctx context.Context, id string, tokenHash []byte) error

	PutAgent(ctx context.Context, a Agent) error
	GetAgent(ctx context.Context, id string) (*Agent, error)

	CountMessages(ctx context.Context, agentID string, now time.Time) (int, error)
	PutMessage(ctx context.Context, b NewBlob) error
	ListMessages(ctx context.Context, agentID string, now time.Time) ([]MessageMeta, error)
	GetMessage(ctx context.Context, agentID, id string, now time.Time) (*Blob, error)
	// DeleteMessage deletes as the inbox owner (agentID != "") or with the
	// sender's delete token (agentID == "").
	DeleteMessage(ctx context.Context, id, agentID string, tokenHash []byte) error

	PurgeExpired(ctx context.Context, now time.Time) (int64, error)
	// Stats counts live (unexpired) rows for monitoring.
	Stats(ctx context.Context, now time.Time) (Stats, error)
	// DB exposes the connection pool, for its metrics.
	DB() *sql.DB
	Close() error
}

// Stats is a snapshot of what the store holds. Ciphertext sizes only.
type Stats struct {
	Shares, ShareBytes     int64
	Messages, MessageBytes int64
	Agents                 int64
}

type sqlStore struct{ db *sql.DB }

// Open connects to sqlite://path or postgres://... and runs migrations.
func Open(ctx context.Context, dsn string) (Store, error) {
	var (
		db        *sql.DB
		err       error
		migration string
	)
	switch {
	case strings.HasPrefix(dsn, "sqlite://"):
		path := strings.TrimPrefix(dsn, "sqlite://")
		db, err = sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(1) // serialise writers; avoids SQLITE_BUSY
		migration = "migrations/sqlite.sql"
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		db, err = sql.Open("pgx", dsn)
		if err != nil {
			return nil, err
		}
		migration = "migrations/postgres.sql"
	default:
		return nil, fmt.Errorf("store: unsupported DSN %q (want sqlite://path or postgres://...)", dsn)
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	ddl, err := migrations.ReadFile(migration)
	if err != nil {
		db.Close()
		return nil, err
	}
	for stmt := range strings.SplitSeq(string(ddl), ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: migrate: %w", err)
		}
	}
	return &sqlStore{db: db}, nil
}

func (s *sqlStore) Close() error { return s.db.Close() }

func (s *sqlStore) DB() *sql.DB { return s.db }

func (s *sqlStore) Stats(ctx context.Context, now time.Time) (Stats, error) {
	var st Stats
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM shares WHERE expires_at > $1),
		(SELECT CAST(COALESCE(SUM(LENGTH(ciphertext)), 0) AS BIGINT) FROM shares WHERE expires_at > $1),
		(SELECT COUNT(*) FROM messages WHERE expires_at > $1),
		(SELECT CAST(COALESCE(SUM(LENGTH(ciphertext)), 0) AS BIGINT) FROM messages WHERE expires_at > $1),
		(SELECT COUNT(*) FROM agents)`, unix(now)).
		Scan(&st.Shares, &st.ShareBytes, &st.Messages, &st.MessageBytes, &st.Agents)
	return st, err
}

func unix(t time.Time) int64 { return t.Unix() }

func (s *sqlStore) CreateShare(ctx context.Context, b NewBlob) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO shares (id, ciphertext, delete_token_hash, burn, created_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		b.ID, b.Ciphertext, b.DeleteTokenHash, b.Burn, unix(b.CreatedAt), unix(b.ExpiresAt))
	return err
}

// fetch reads a blob; burn-after-read blobs are removed by the same atomic
// DELETE ... RETURNING statement, so only one reader can ever get them.
func (s *sqlStore) fetch(ctx context.Context, table, where string, args ...any) (*Blob, error) {
	cols := `id, ciphertext, burn, created_at, expires_at`
	if table == "messages" {
		cols += `, agent_id`
	}
	scan := func(row *sql.Row) (*Blob, error) {
		var b Blob
		var created, expires int64
		dst := []any{&b.ID, &b.Ciphertext, &b.Burn, &created, &expires}
		if table == "messages" {
			dst = append(dst, &b.AgentID)
		}
		if err := row.Scan(dst...); err != nil {
			return nil, err
		}
		b.CreatedAt, b.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
		return &b, nil
	}
	b, err := scan(s.db.QueryRowContext(ctx,
		`DELETE FROM `+table+` WHERE `+where+` AND burn = TRUE RETURNING `+cols, args...))
	if err == nil {
		return b, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	b, err = scan(s.db.QueryRowContext(ctx,
		`SELECT `+cols+` FROM `+table+` WHERE `+where+` AND burn = FALSE`, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

func (s *sqlStore) GetShare(ctx context.Context, id string, now time.Time) (*Blob, error) {
	return s.fetch(ctx, "shares", `id = $1 AND expires_at > $2`, id, unix(now))
}

// deleteWithToken deletes row id from table if tokenHash matches.
func (s *sqlStore) deleteWithToken(ctx context.Context, table, id string, tokenHash []byte) error {
	var stored []byte
	err := s.db.QueryRowContext(ctx, `SELECT delete_token_hash FROM `+table+` WHERE id = $1`, id).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(stored, tokenHash) != 1 {
		return ErrForbidden
	}
	return s.deleteRows(ctx, `DELETE FROM `+table+` WHERE id = $1`, id)
}

func (s *sqlStore) deleteRows(ctx context.Context, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *sqlStore) DeleteShare(ctx context.Context, id string, tokenHash []byte) error {
	return s.deleteWithToken(ctx, "shares", id, tokenHash)
}

func (s *sqlStore) PutAgent(ctx context.Context, a Agent) error {
	// The id is a fingerprint of the keys, so re-registering is a no-op.
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agents (id, sign_pub, age_recipient, created_at) VALUES ($1, $2, $3, $4) ON CONFLICT (id) DO NOTHING`,
		a.ID, a.SignPub, a.AgeRecipient, unix(a.CreatedAt))
	return err
}

func (s *sqlStore) GetAgent(ctx context.Context, id string) (*Agent, error) {
	var a Agent
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, sign_pub, age_recipient, created_at FROM agents WHERE id = $1`, id).
		Scan(&a.ID, &a.SignPub, &a.AgeRecipient, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.CreatedAt = time.Unix(created, 0)
	return &a, nil
}

func (s *sqlStore) CountMessages(ctx context.Context, agentID string, now time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE agent_id = $1 AND expires_at > $2`, agentID, unix(now)).Scan(&n)
	return n, err
}

func (s *sqlStore) PutMessage(ctx context.Context, b NewBlob) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO messages (id, agent_id, ciphertext, delete_token_hash, burn, created_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		b.ID, b.AgentID, b.Ciphertext, b.DeleteTokenHash, b.Burn, unix(b.CreatedAt), unix(b.ExpiresAt))
	return err
}

func (s *sqlStore) ListMessages(ctx context.Context, agentID string, now time.Time) ([]MessageMeta, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, LENGTH(ciphertext), burn, created_at, expires_at FROM messages WHERE agent_id = $1 AND expires_at > $2 ORDER BY created_at, id`,
		agentID, unix(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MessageMeta{}
	for rows.Next() {
		var m MessageMeta
		var created, expires int64
		if err := rows.Scan(&m.ID, &m.Size, &m.Burn, &created, &expires); err != nil {
			return nil, err
		}
		m.CreatedAt, m.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *sqlStore) GetMessage(ctx context.Context, agentID, id string, now time.Time) (*Blob, error) {
	return s.fetch(ctx, "messages", `id = $1 AND agent_id = $2 AND expires_at > $3`, id, agentID, unix(now))
}

func (s *sqlStore) DeleteMessage(ctx context.Context, id, agentID string, tokenHash []byte) error {
	if agentID != "" {
		return s.deleteRows(ctx, `DELETE FROM messages WHERE id = $1 AND agent_id = $2`, id, agentID)
	}
	return s.deleteWithToken(ctx, "messages", id, tokenHash)
}

func (s *sqlStore) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	var total int64
	for _, table := range []string{"shares", "messages"} {
		res, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE expires_at <= $1`, unix(now))
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}
