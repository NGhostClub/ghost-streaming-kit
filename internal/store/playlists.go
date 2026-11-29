package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrNoPlaylist = errors.New("no such playlist")

type PlaylistInfo struct {
	Name    string
	Items   int
	Created time.Time
	Options []byte // JSON the caller defined; empty when none were set
}

func (s *Store) initPlaylists() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS playlists (name TEXT PRIMARY KEY, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS playlist_items (
	playlist TEXT NOT NULL REFERENCES playlists(name) ON DELETE CASCADE,
	pos      INTEGER NOT NULL,
	item_id  TEXT NOT NULL,
	PRIMARY KEY (playlist, pos))`)
	if err != nil {
		return err
	}
	// playlists made before options existed get the column now
	var has int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('playlists') WHERE name='options'`).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		_, err = s.db.Exec(`ALTER TABLE playlists ADD COLUMN options TEXT NOT NULL DEFAULT ''`)
	}
	return err
}

// SetPlaylistOptions stores caller-defined JSON with the playlist.
func (s *Store) SetPlaylistOptions(ctx context.Context, name string, options []byte) error {
	res, err := s.db.ExecContext(ctx, `UPDATE playlists SET options=? WHERE name=?`, string(options), name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoPlaylist
	}
	return nil
}

func (s *Store) PlaylistOptions(ctx context.Context, name string) ([]byte, error) {
	var opts string
	err := s.db.QueryRowContext(ctx, `SELECT options FROM playlists WHERE name=?`, name).Scan(&opts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoPlaylist
	}
	return []byte(opts), err
}

// PutPlaylist creates the playlist or replaces its items; item ids may repeat.
func (s *Store) PutPlaylist(ctx context.Context, name string, itemIDs []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO playlists (name, created) VALUES (?, ?)`, name, time.Now().Unix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_items WHERE playlist=?`, name); err != nil {
		return err
	}
	for i, id := range itemIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO playlist_items (playlist, pos, item_id) VALUES (?, ?, ?)`, name, i, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetPlaylist returns the item ids in order; ErrNoPlaylist when the name is unknown.
func (s *Store) GetPlaylist(ctx context.Context, name string) ([]string, error) {
	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM playlists WHERE name=?`, name).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoPlaylist
	} else if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT item_id FROM playlist_items WHERE playlist=? ORDER BY pos`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) ListPlaylists(ctx context.Context) ([]PlaylistInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT p.name, p.created, p.options, COUNT(i.item_id) FROM playlists p
LEFT JOIN playlist_items i ON i.playlist = p.name GROUP BY p.name ORDER BY p.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlaylistInfo
	for rows.Next() {
		var p PlaylistInfo
		var created int64
		var opts string
		if err := rows.Scan(&p.Name, &created, &opts, &p.Items); err != nil {
			return nil, err
		}
		p.Options = []byte(opts)
		p.Created = time.Unix(created, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeletePlaylist(ctx context.Context, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// foreign keys are off by default in SQLite, so remove the items explicitly
	if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_items WHERE playlist=?`, name); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM playlists WHERE name=?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoPlaylist
	}
	return tx.Commit()
}
