// Package library is the catalog of the archive: every Item with its probed technical facts
// and playback preferences. Probed facts are written by ingest; credits and gain are kept
// across re-ingest.
package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	FlagLegacy     = "legacy"     // old codec or container, plays through live decode
	FlagHDR        = "hdr"        // needs tone-mapping
	FlagInterlaced = "interlaced" // needs deinterlacing
	FlagVFR        = "vfr"        // variable frame rate
)

// Segment is a credits segment in seconds; a nil End means "to the end of the Item".
type Segment struct {
	Start float64  `json:"start"`
	End   *float64 `json:"end,omitempty"`
}

type AudioTrack struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec"`
	Channels int    `json:"channels"`
	Language string `json:"language,omitempty"`
	Title    string `json:"title,omitempty"`
}

type Subtitle struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec"`
	Language string `json:"language,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
}

type Item struct {
	ID         string
	Path       string // relative to the archive root, slash-separated
	Size       int64
	ModTime    int64 // unix seconds
	Title      string
	Duration   float64 // seconds
	Container  string
	VideoCodec string
	Width      int
	Height     int
	FPS        float64
	Audio      []AudioTrack
	Subtitles  []Subtitle
	Flags      []string
	Credits    []Segment
	GainDB     *float64 // loudness gain to the target level, nil until measured
}

// ItemID is stable for a path, so playlists survive a re-ingest.
func ItemID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])[:16]
}

type Library struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS items (
	id          TEXT PRIMARY KEY,
	path        TEXT NOT NULL UNIQUE,
	size        INTEGER NOT NULL,
	mtime       INTEGER NOT NULL,
	title       TEXT NOT NULL,
	duration    REAL NOT NULL,
	container   TEXT NOT NULL,
	video_codec TEXT NOT NULL,
	width       INTEGER NOT NULL,
	height      INTEGER NOT NULL,
	fps         REAL NOT NULL,
	audio       TEXT NOT NULL,
	subtitles   TEXT NOT NULL,
	flags       TEXT NOT NULL,
	credits     TEXT NOT NULL,
	gain_db     REAL
)`

func Open(path string) (*Library, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Library{db: db}, nil
}

func (l *Library) Close() error { return l.db.Close() }

// Upsert writes the probed facts of it. For an existing Item the credits already stored are
// kept (they may have been set by hand or by mark-credits), and so is the gain unless the file
// changed on disk, which makes the measurement stale.
func (l *Library) Upsert(ctx context.Context, it Item) error {
	if it.ID == "" {
		it.ID = ItemID(it.Path)
	}
	audio, _ := json.Marshal(nonNil(it.Audio))
	subs, _ := json.Marshal(nonNil(it.Subtitles))
	credits, _ := json.Marshal(nonNil(it.Credits))
	_, err := l.db.ExecContext(ctx, `
INSERT INTO items (id, path, size, mtime, title, duration, container, video_codec, width, height, fps,
                   audio, subtitles, flags, credits, gain_db)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	size=excluded.size, mtime=excluded.mtime, title=excluded.title, duration=excluded.duration,
	container=excluded.container, video_codec=excluded.video_codec, width=excluded.width,
	height=excluded.height, fps=excluded.fps, audio=excluded.audio, subtitles=excluded.subtitles,
	flags=excluded.flags,
	gain_db=CASE WHEN items.size != excluded.size OR items.mtime != excluded.mtime THEN NULL ELSE items.gain_db END`,
		it.ID, it.Path, it.Size, it.ModTime, it.Title, it.Duration, it.Container, it.VideoCodec,
		it.Width, it.Height, it.FPS, audio, subs, strings.Join(it.Flags, ","), credits, it.GainDB)
	return err
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (l *Library) SetCredits(ctx context.Context, id string, segs []Segment) error {
	b, _ := json.Marshal(nonNil(segs))
	return l.exec(ctx, `UPDATE items SET credits=? WHERE id=?`, b, id)
}

func (l *Library) SetGain(ctx context.Context, id string, db float64) error {
	return l.exec(ctx, `UPDATE items SET gain_db=? WHERE id=?`, db, id)
}

var ErrNotFound = errors.New("item not found")

// exec runs an UPDATE that must hit one item.
func (l *Library) exec(ctx context.Context, q string, args ...any) error {
	res, err := l.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const columns = `id, path, size, mtime, title, duration, container, video_codec, width, height, fps,
	audio, subtitles, flags, credits, gain_db`

func (l *Library) Get(ctx context.Context, id string) (Item, error) {
	it, err := scan(l.db.QueryRowContext(ctx, `SELECT `+columns+` FROM items WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	return it, err
}

func (l *Library) ByPath(ctx context.Context, path string) (Item, error) {
	return l.Get(ctx, ItemID(path))
}

func (l *Library) All(ctx context.Context) ([]Item, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+columns+` FROM items ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(dest ...any) error }

func scan(r scanner) (Item, error) {
	var it Item
	var audio, subs, flags, credits string
	var gain sql.NullFloat64
	if err := r.Scan(&it.ID, &it.Path, &it.Size, &it.ModTime, &it.Title, &it.Duration, &it.Container,
		&it.VideoCodec, &it.Width, &it.Height, &it.FPS, &audio, &subs, &flags, &credits, &gain); err != nil {
		return Item{}, err
	}
	for _, p := range []struct {
		raw string
		dst any
	}{{audio, &it.Audio}, {subs, &it.Subtitles}, {credits, &it.Credits}} {
		if err := json.Unmarshal([]byte(p.raw), p.dst); err != nil {
			return Item{}, err
		}
	}
	if flags != "" {
		it.Flags = strings.Split(flags, ",")
	}
	if gain.Valid {
		it.GainDB = &gain.Float64
	}
	return it, nil
}

// Query filters the Library; zero fields match everything.
type Query struct {
	Text   string // case-insensitive, matched against path and title
	Flag   string // one of the Flag constants
	Limit  int    // 0 means 50
	Offset int
}

// Search returns one page of matches ordered by path, and how many items match in all.
func (l *Library) Search(ctx context.Context, q Query) ([]Item, int, error) {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	where, args := "1=1", []any{}
	if q.Text != "" {
		where += ` AND (LOWER(path) LIKE ? ESCAPE '\' OR LOWER(title) LIKE ? ESCAPE '\')`
		pat := "%" + likeEscape(strings.ToLower(q.Text)) + "%"
		args = append(args, pat, pat)
	}
	if q.Flag != "" {
		// flags is a comma-separated list: match the whole word
		where += ` AND (',' || flags || ',') LIKE ? ESCAPE '\'`
		args = append(args, "%,"+likeEscape(q.Flag)+",%")
	}
	var total int
	if err := l.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := l.db.QueryContext(ctx, `SELECT `+columns+` FROM items WHERE `+where+` ORDER BY path LIMIT ? OFFSET ?`,
		append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scan(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, it)
	}
	return out, total, rows.Err()
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
