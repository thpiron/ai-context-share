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
	// DeleteAgent removes an agent and every message in its inbox, and
	// returns how many messages went with it.
	DeleteAgent(ctx context.Context, id string) (messages int64, err error)
	// ListAgents is for operators: ids, registration and last-use times,
	// live messages.
	ListAgents(ctx context.Context, now time.Time) ([]AgentSummary, error)
	// TouchAgent records that the agent signed a request at now. It writes
	// at most once per TouchInterval per agent.
	TouchAgent(ctx context.Context, id string, now time.Time) error
	// PurgeIdleAgents deletes agents unused since before, with their inboxes.
	PurgeIdleAgents(ctx context.Context, before time.Time) (agents, messages int64, err error)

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

// AgentSummary describes a registered agent, without its keys.
type AgentSummary struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	Messages   int64     `json:"messages"`
}

// TouchInterval is the precision of an agent's last-use time: an agent's row
// is written at most this often, however many requests it signs.
const TouchInterval = time.Hour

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
	// The schema has no upgrade path: a database from an older version must
	// be recreated. Detect it before running the DDL.
	if _, err := db.ExecContext(ctx, `SELECT 1 FROM agents LIMIT 0`); err == nil {
		_, noLastUsed := db.ExecContext(ctx, `SELECT last_used_at FROM agents LIMIT 0`)
		_, burnErr := db.ExecContext(ctx, `SELECT burn FROM messages LIMIT 0`)
		if noLastUsed != nil || burnErr == nil {
			db.Close()
			return nil, errors.New("store: this database was created by an older version and has no upgrade path: recreate the database")
		}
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

// GetShare reads a share. Burn-after-read shares are removed by the same
// atomic DELETE ... RETURNING statement, so only one reader can ever get them.
func (s *sqlStore) GetShare(ctx context.Context, id string, now time.Time) (*Blob, error) {
	const cols = `id, ciphertext, burn, created_at, expires_at`
	scan := func(row *sql.Row) (*Blob, error) {
		var b Blob
		var created, expires int64
		if err := row.Scan(&b.ID, &b.Ciphertext, &b.Burn, &created, &expires); err != nil {
			return nil, err
		}
		b.CreatedAt, b.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
		return &b, nil
	}
	b, err := scan(s.db.QueryRowContext(ctx,
		`DELETE FROM shares WHERE id = $1 AND expires_at > $2 AND burn = TRUE RETURNING `+cols, id, unix(now)))
	if err == nil {
		return b, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	b, err = scan(s.db.QueryRowContext(ctx,
		`SELECT `+cols+` FROM shares WHERE id = $1 AND expires_at > $2 AND burn = FALSE`, id, unix(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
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
	// The id is a fingerprint of the keys, so re-registering only counts as
	// a use of the agent.
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agents (id, sign_pub, age_recipient, created_at, last_used_at) VALUES ($1, $2, $3, $4, $4)
		 ON CONFLICT (id) DO UPDATE SET last_used_at = excluded.last_used_at`,
		a.ID, a.SignPub, a.AgeRecipient, unix(a.CreatedAt))
	return err
}

func (s *sqlStore) TouchAgent(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agents SET last_used_at = $2 WHERE id = $1 AND last_used_at <= $3`,
		id, unix(now), unix(now.Add(-TouchInterval)))
	return err
}

func (s *sqlStore) PurgeIdleAgents(ctx context.Context, before time.Time) (int64, int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE agent_id IN (SELECT id FROM agents WHERE last_used_at < $1)`, unix(before))
	if err != nil {
		return 0, 0, err
	}
	msgs, _ := res.RowsAffected()
	res, err = tx.ExecContext(ctx, `DELETE FROM agents WHERE last_used_at < $1`, unix(before))
	if err != nil {
		return 0, 0, err
	}
	agents, _ := res.RowsAffected()
	return agents, msgs, tx.Commit()
}

func (s *sqlStore) DeleteAgent(ctx context.Context, id string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE agent_id = $1`, id)
	if err != nil {
		return 0, err
	}
	msgs, _ := res.RowsAffected()
	res, err = tx.ExecContext(ctx, `DELETE FROM agents WHERE id = $1`, id)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	return msgs, tx.Commit()
}

func (s *sqlStore) ListAgents(ctx context.Context, now time.Time) ([]AgentSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.created_at, a.last_used_at,
		(SELECT COUNT(*) FROM messages m WHERE m.agent_id = a.id AND m.expires_at > $1)
		FROM agents a ORDER BY a.last_used_at, a.id`, unix(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentSummary
	for rows.Next() {
		var a AgentSummary
		var created, used int64
		if err := rows.Scan(&a.ID, &created, &used, &a.Messages); err != nil {
			return nil, err
		}
		a.CreatedAt, a.LastUsedAt = time.Unix(created, 0), time.Unix(used, 0)
		out = append(out, a)
	}
	return out, rows.Err()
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
		`INSERT INTO messages (id, agent_id, ciphertext, delete_token_hash, created_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		b.ID, b.AgentID, b.Ciphertext, b.DeleteTokenHash, unix(b.CreatedAt), unix(b.ExpiresAt))
	return err
}

func (s *sqlStore) ListMessages(ctx context.Context, agentID string, now time.Time) ([]MessageMeta, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, LENGTH(ciphertext), created_at, expires_at FROM messages WHERE agent_id = $1 AND expires_at > $2 ORDER BY created_at, id`,
		agentID, unix(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MessageMeta{}
	for rows.Next() {
		var m MessageMeta
		var created, expires int64
		if err := rows.Scan(&m.ID, &m.Size, &created, &expires); err != nil {
			return nil, err
		}
		m.CreatedAt, m.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMessage reads a message without deleting it: the recipient deletes it
// after reading. Inbox messages have no burn-after-read, so fetching one to
// list it never destroys it.
func (s *sqlStore) GetMessage(ctx context.Context, agentID, id string, now time.Time) (*Blob, error) {
	var b Blob
	var created, expires int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, ciphertext, created_at, expires_at, agent_id FROM messages WHERE id = $1 AND agent_id = $2 AND expires_at > $3`,
		id, agentID, unix(now)).Scan(&b.ID, &b.Ciphertext, &created, &expires, &b.AgentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	b.CreatedAt, b.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
	return &b, nil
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
