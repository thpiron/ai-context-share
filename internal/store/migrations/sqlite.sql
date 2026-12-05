CREATE TABLE IF NOT EXISTS shares (
    id                TEXT PRIMARY KEY,
    ciphertext        BLOB NOT NULL,
    delete_token_hash BLOB NOT NULL,
    burn              BOOLEAN NOT NULL,
    created_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS shares_expires_at ON shares (expires_at);

CREATE TABLE IF NOT EXISTS agents (
    id            TEXT PRIMARY KEY,
    sign_pub      BLOB NOT NULL,
    age_recipient TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    last_used_at  INTEGER NOT NULL  -- last request signed by this agent (idle agents are purged)
);
CREATE INDEX IF NOT EXISTS agents_last_used_at ON agents (last_used_at);

CREATE TABLE IF NOT EXISTS messages (
    id                TEXT PRIMARY KEY,
    agent_id          TEXT NOT NULL REFERENCES agents (id),
    ciphertext        BLOB NOT NULL,
    delete_token_hash BLOB NOT NULL,
    burn              BOOLEAN NOT NULL,
    created_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS messages_agent_id ON messages (agent_id, created_at);
CREATE INDEX IF NOT EXISTS messages_expires_at ON messages (expires_at);
