package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

var ErrTokenExists = errors.New("a token with that name exists")

type Token struct {
	Name    string
	Role    string
	Created time.Time
}

func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (s *Store) initTokens() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS tokens (
		name TEXT PRIMARY KEY, role TEXT NOT NULL, hash TEXT NOT NULL UNIQUE, created INTEGER NOT NULL)`)
	return err
}

// CreateToken makes a token for a client and returns its secret, which is not stored (only its
// hash is), so this is the only time it can be shown.
func (s *Store) CreateToken(ctx context.Context, name, role string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	secret := "cs_" + hex.EncodeToString(raw)
	_, err := s.db.ExecContext(ctx, `INSERT INTO tokens (name, role, hash, created) VALUES (?, ?, ?, ?)`,
		name, role, hash(secret), time.Now().Unix())
	if err != nil {
		var exists bool
		if s.db.QueryRowContext(ctx, `SELECT 1 FROM tokens WHERE name=?`, name).Scan(&exists) == nil {
			return "", ErrTokenExists
		}
		return "", err
	}
	return secret, nil
}

// TokenBySecret finds the token a client presented; ok is false for an unknown secret.
func (s *Store) TokenBySecret(ctx context.Context, secret string) (t Token, ok bool, err error) {
	var created int64
	err = s.db.QueryRowContext(ctx, `SELECT name, role, created FROM tokens WHERE hash=?`, hash(secret)).
		Scan(&t.Name, &t.Role, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	t.Created = time.Unix(created, 0)
	return t, err == nil, err
}

func (s *Store) ListTokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, role, created FROM tokens ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var t Token
		var created int64
		if err := rows.Scan(&t.Name, &t.Role, &created); err != nil {
			return nil, err
		}
		t.Created = time.Unix(created, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteToken revokes a token; it reports false when there was none by that name.
func (s *Store) DeleteToken(ctx context.Context, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM tokens WHERE name=?`, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
