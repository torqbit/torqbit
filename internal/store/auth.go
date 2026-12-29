package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// AdminHash returns the stored admin password hash, or "" if there is none.
func (s *Store) AdminHash(ctx context.Context) (string, error) {
	var h string
	err := s.db.QueryRowContext(ctx, "SELECT password_hash FROM admin WHERE id = 1").Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return h, err
}

// SetAdminHash stores a new password hash and signs everyone out.
func (s *Store) SetAdminHash(ctx context.Context, hash string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO admin (id, password_hash) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET password_hash = excluded.password_hash", hash); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM session")
		return err
	})
}

// CreateSession stores a session by the hash of its token.
func (s *Store) CreateSession(ctx context.Context, tokenHash string, expires time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.now().Unix()
		if _, err := tx.ExecContext(ctx, "DELETE FROM session WHERE expires_at <= ?", now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO session (token_hash, created_at, expires_at) VALUES (?, ?, ?)", tokenHash, now, expires.Unix())
		return err
	})
}

// Session returns when a session expires, or ErrNotFound.
func (s *Store) Session(ctx context.Context, tokenHash string) (time.Time, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, "SELECT expires_at FROM session WHERE token_hash = ? AND expires_at > ?", tokenHash, s.now().Unix()).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	return time.Unix(at, 0).UTC(), err
}

// DeleteSession ends a session.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM session WHERE token_hash = ?", tokenHash)
	return err
}

// APIToken describes an API token, without its secret.
type APIToken struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt time.Time // zero = never
}

// CreateAPIToken stores a token by its hash.
func (s *Store) CreateAPIToken(ctx context.Context, name, tokenHash string) (APIToken, error) {
	now := s.now()
	r, err := s.db.ExecContext(ctx, "INSERT INTO api_token (name, token_hash, created_at) VALUES (?, ?, ?)", name, tokenHash, now.Unix())
	if err != nil {
		return APIToken{}, err
	}
	id, err := r.LastInsertId()
	return APIToken{ID: id, Name: name, CreatedAt: time.Unix(now.Unix(), 0).UTC()}, err
}

// UseAPIToken finds a token by its hash and notes that it was used.
func (s *Store) UseAPIToken(ctx context.Context, tokenHash string) (APIToken, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, tokenQuery+" WHERE token_hash = ?", tokenHash))
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	} else if err != nil {
		return t, err
	}
	// Once a minute is precise enough, and saves a write per request.
	if now := s.now(); now.Sub(t.LastUsedAt) >= time.Minute {
		if _, err := s.db.ExecContext(ctx, "UPDATE api_token SET last_used_at = ? WHERE id = ?", now.Unix(), t.ID); err != nil {
			return t, err
		}
	}
	return t, nil
}

// APITokens lists all tokens, oldest first.
func (s *Store) APITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, tokenQuery+" ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteAPIToken revokes a token.
func (s *Store) DeleteAPIToken(ctx context.Context, id int64) error {
	r, err := s.db.ExecContext(ctx, "DELETE FROM api_token WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

const tokenQuery = "SELECT id, name, created_at, last_used_at FROM api_token"

func scanToken(row interface{ Scan(...any) error }) (APIToken, error) {
	var t APIToken
	var created int64
	var used sql.NullInt64
	err := row.Scan(&t.ID, &t.Name, &created, &used)
	t.CreatedAt = time.Unix(created, 0).UTC()
	if used.Valid {
		t.LastUsedAt = time.Unix(used.Int64, 0).UTC()
	}
	return t, err
}
