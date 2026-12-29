-- NULL = as configured in the rule files. Set when someone uses the switch.
ALTER TABLE rule ADD COLUMN enabled_override INTEGER;

-- Only hashes are stored, never a password, session cookie or API token.
CREATE TABLE admin (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  password_hash TEXT NOT NULL           -- argon2id
);

CREATE TABLE session (
  token_hash TEXT PRIMARY KEY,          -- SHA-256
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE api_token (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  name         TEXT NOT NULL,
  token_hash   TEXT NOT NULL UNIQUE,    -- SHA-256
  created_at   INTEGER NOT NULL,
  last_used_at INTEGER
);
