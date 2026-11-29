package store

import (
	"context"
	"time"
)

type Viewer struct {
	Platform  string
	ID        string
	FirstSeen time.Time
	LastSeen  time.Time
	Votes     int
}

func (s *Store) initViewers() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS viewers (
		platform TEXT NOT NULL, id TEXT NOT NULL, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
		votes INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (platform, id))`)
	return err
}

// RecordVote notes that a Viewer voted. Identities are per platform: the same person on two
// platforms is two Viewers.
func (s *Store) RecordVote(ctx context.Context, platform, id string) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `INSERT INTO viewers (platform, id, first_seen, last_seen, votes) VALUES (?, ?, ?, ?, 1)
		ON CONFLICT(platform, id) DO UPDATE SET last_seen=excluded.last_seen, votes=votes+1`, platform, id, now, now)
	return err
}

func (s *Store) Viewers(ctx context.Context) ([]Viewer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT platform, id, first_seen, last_seen, votes FROM viewers ORDER BY votes DESC, platform, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Viewer
	for rows.Next() {
		var v Viewer
		var first, last int64
		if err := rows.Scan(&v.Platform, &v.ID, &first, &last, &v.Votes); err != nil {
			return nil, err
		}
		v.FirstSeen, v.LastSeen = time.Unix(first, 0), time.Unix(last, 0)
		out = append(out, v)
	}
	return out, rows.Err()
}
