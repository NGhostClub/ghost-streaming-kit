package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/outputs"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

type Channel interface {
	Status(ctx context.Context) (core.Status, error)
	Skip(ctx context.Context) error
	Enqueue(ctx context.Context, it engine.Item) error
	QueueRemove(ctx context.Context, n int) error
	QueueClear(ctx context.Context) error
	GotoPlaylist(ctx context.Context, n int, now bool) (engine.Item, error)
	SetPlaylist(ctx context.Context, items []engine.Item) error
	Playlist(ctx context.Context) ([]engine.Item, error)
	Subscribe(ctx context.Context) (<-chan core.Event, func(), error)
	SkipCredits(ctx context.Context) error
	CastSkip(ctx context.Context, v voting.Voter, forSkip bool) (voting.SkipResult, error)
	CastNext(ctx context.Context, v voting.Voter, candidate int) error
	CastPlaylist(ctx context.Context, v voting.Voter, candidate int) error
	OpenPlaylistVote(ctx context.Context, names []string, d time.Duration) error
	ClosePlaylistVote(ctx context.Context) error
	VotingSettings(ctx context.Context) (voting.Settings, error)
	SetVotingSettings(ctx context.Context, s voting.Settings) error
	SetVotingFlags(ctx context.Context, skip, next *bool) (voting.Settings, error)
}

// Credits is the part of the Library the API writes to (mark-credits).
type Credits interface {
	Get(ctx context.Context, id string) (library.Item, error)
	SetCredits(ctx context.Context, id string, segs []library.Segment) error
}

var (
	ErrBadName    = errors.New("playlist names are 1-64 characters: letters, digits, space, '_', '.', '-'")
	ErrNoRotation = errors.New("name at least one playlist")
	ErrActive     = errors.New("that playlist is playing or in the rotation; change the rotation first")
)

type PlaylistInfo struct {
	Name         string
	Items        int
	Active       bool
	Restrictions voting.Restrictions
}

// Rotation is the order playlists play in, round and round.
type Rotation struct {
	Names   []string
	Current int      // the entry that played last
	OneOff  []string // playlists queued to play once, before the rotation goes on
}

// Playlists are the Channel's named playlists; one of them is active.
type Playlists interface {
	Rotation(ctx context.Context) (Rotation, error)
	SetRotation(ctx context.Context, names []string) error
	List(ctx context.Context) ([]PlaylistInfo, error)
	Get(ctx context.Context, name string) ([]engine.Item, error)
	Put(ctx context.Context, name string, refs []string) error
	Add(ctx context.Context, name string, refs []string) error
	Remove(ctx context.Context, name string, refs []string) error
	Delete(ctx context.Context, name string) error
	Activate(ctx context.Context, name string) error
	Active(ctx context.Context) (string, error)
	Options(ctx context.Context, name string) (voting.Restrictions, error)
	SetOptions(ctx context.Context, name string, r voting.Restrictions) error
}

// Catalog is read access to the Library.
type Catalog interface {
	Search(ctx context.Context, q library.Query) ([]library.Item, int, error)
	Get(ctx context.Context, id string) (library.Item, error)
	ByPath(ctx context.Context, path string) (library.Item, error)
}

// OutputStatus reports how each Output is doing.
type OutputStatus interface {
	Status() []outputs.Status
}

type Tokens interface {
	CreateToken(ctx context.Context, name, role string) (string, error)
	ListTokens(ctx context.Context) ([]store.Token, error)
	DeleteToken(ctx context.Context, name string) (bool, error)
}

// Resolver turns a Library path or id into an Item; it returns library.ErrNotFound for none.
type Resolver func(ctx context.Context, ref string) (engine.Item, error)

type Options struct {
	Channel   Channel
	Library   Credits
	Catalog   Catalog
	Playlists Playlists
	Outputs   OutputStatus
	Tokens    Tokens
	Resolve   Resolver
	Matrix    Matrix // nil means DefaultMatrix
	Logger    *slog.Logger
}

type Server struct {
	Options
}

func New(o Options) *Server {
	if o.Matrix == nil {
		o.Matrix = DefaultMatrix()
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Server{o}
}

// Handler serves the API to callers authenticated by auth.
func (s *Server) Handler(auth Authenticator) http.Handler {
	mux := http.NewServeMux()
	route := func(pattern string, cmd Command, h func(http.ResponseWriter, *http.Request, Principal)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p, ok := auth(r)
			if !ok {
				writeError(w, http.StatusUnauthorized, "unauthenticated")
				return
			}
			if !s.Matrix.allows(p, cmd) || (cmd == CmdTokens && !p.Local) {
				writeError(w, http.StatusForbidden, fmt.Sprintf("%s may not %s here", p.Role, cmd))
				return
			}
			h(w, r, p)
		})
	}
	route("GET /status", CmdStatus, s.status)
	route("GET /health", CmdStatus, s.status)
	route("GET /events", CmdEvents, s.events)
	route("POST /skip", CmdSkip, s.skip)
	route("GET /outputs", CmdStatus, s.outputsStatus)
	route("GET /queue", CmdStatus, s.queue)
	route("POST /queue", CmdEnqueue, s.enqueue)
	route("DELETE /queue/{n}", CmdEnqueue, s.queueRemove)
	route("POST /queue/clear", CmdEnqueue, s.queueClear)
	route("POST /playlist/goto", CmdPlaylist, s.gotoPlaylist)
	route("GET /playlist", CmdPlaylist, s.getPlaylist)
	route("PUT /playlist", CmdPlaylist, s.putPlaylist)
	route("GET /library", CmdPlaylist, s.library)
	route("GET /library/item", CmdPlaylist, s.libraryItem)
	route("GET /master", CmdPlaylist, s.getMaster)
	route("PUT /master", CmdPlaylist, s.putMaster)
	route("GET /playlists", CmdPlaylist, s.listPlaylists)
	route("GET /playlists/{name}", CmdPlaylist, s.showPlaylist)
	route("PUT /playlists/{name}", CmdPlaylist, s.changePlaylist(func(pl Playlists) func(context.Context, string, []string) error { return pl.Put }))
	route("POST /playlists/{name}/items", CmdPlaylist, s.changePlaylist(func(pl Playlists) func(context.Context, string, []string) error { return pl.Add }))
	route("POST /playlists/{name}/remove", CmdPlaylist, s.changePlaylist(func(pl Playlists) func(context.Context, string, []string) error { return pl.Remove }))
	route("DELETE /playlists/{name}", CmdPlaylist, s.deletePlaylist)
	route("POST /playlists/{name}/activate", CmdPlaylist, s.activatePlaylist)
	route("PUT /playlists/{name}/options", CmdPlaylist, s.putOptions)
	route("POST /credits", CmdCredits, s.credits)
	route("POST /credits/skip", CmdCreditsSkip, s.skipCredits)
	route("GET /votes", CmdStatus, s.votes)
	route("POST /votes/skip", CmdVote, s.voteSkip)
	route("POST /votes/next", CmdVote, s.voteChoice("next"))
	route("POST /votes/playlist", CmdVote, s.voteChoice("playlist"))
	route("POST /votes/playlist/open", CmdVoteManage, s.openPlaylistVote)
	route("POST /votes/playlist/close", CmdVoteManage, s.closePlaylistVote)
	route("POST /votes/flags", CmdVoteFlags, s.voteFlags)
	route("GET /settings", CmdSettings, s.getSettings)
	route("PUT /settings", CmdSettings, s.putSettings)
	route("GET /tokens", CmdTokens, s.listTokens)
	route("POST /tokens", CmdTokens, s.createToken)
	route("DELETE /tokens/{name}", CmdTokens, s.deleteToken)
	return mux
}

type itemJSON struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	DurationSec float64 `json:"duration_sec"`
}

func toItem(it engine.Item) itemJSON {
	return itemJSON{ID: it.ID, Title: it.Title, DurationSec: it.Duration.Seconds()}
}

func toItems(items []engine.Item) []itemJSON {
	out := make([]itemJSON, 0, len(items))
	for _, it := range items {
		out = append(out, toItem(it))
	}
	return out
}

func toItemPtr(it *engine.Item) *itemJSON {
	if it == nil {
		return nil
	}
	j := toItem(*it)
	return &j
}

type statusJSON struct {
	State       core.State `json:"state"`
	Since       time.Time  `json:"since"`
	Current     *itemJSON  `json:"current,omitempty"`
	PositionSec float64    `json:"position_sec,omitempty"`
	Next        *itemJSON  `json:"next,omitempty"`
	Queue       []itemJSON `json:"queue"`
	LastError   string     `json:"last_error,omitempty"`
}

func toStatus(st core.Status) statusJSON {
	out := statusJSON{State: st.State, Since: st.Since, Current: toItemPtr(st.Current),
		PositionSec: st.Position.Seconds(), Next: toItemPtr(st.Next), Queue: toItems(st.Queue)}
	if st.LastError != nil {
		out.LastError = st.LastError.Error()
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// fail maps an error to a status code.
func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, core.ErrNotPlaying), errors.Is(err, core.ErrNotInCredits), errors.Is(err, voting.ErrClosed):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, voting.ErrDisabled), errors.Is(err, core.ErrVotingOff):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, voting.ErrNoSuchCandidate), errors.Is(err, core.ErrNoSuchEntry):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, library.ErrNotFound), errors.Is(err, store.ErrNoPlaylist):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrBadName), errors.Is(err, ErrNoRotation):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrActive):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, core.ErrStopped):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad request body: "+err.Error())
		return false
	}
	return true
}

func (s *Server) status(w http.ResponseWriter, r *http.Request, _ Principal) {
	st, err := s.Channel.Status(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toStatus(st))
}

func (s *Server) outputsStatus(w http.ResponseWriter, _ *http.Request, _ Principal) {
	type oj struct {
		Name      string    `json:"name"`
		Rendition int       `json:"rendition"`
		State     string    `json:"state"`
		Since     time.Time `json:"since"`
		Restarts  int       `json:"restarts"`
		Dropped   int64     `json:"dropped"`
		LastError string    `json:"last_error,omitempty"`
	}
	out := []oj{}
	if s.Outputs != nil {
		for _, o := range s.Outputs.Status() {
			out = append(out, oj{o.Name, o.Rendition, string(o.State), o.Since, o.Restarts, o.Dropped, o.LastError})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"outputs": out})
}

func (s *Server) skip(w http.ResponseWriter, r *http.Request, p Principal) {
	if err := s.Channel.Skip(r.Context()); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("skip", "by", p.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) queue(w http.ResponseWriter, r *http.Request, _ Principal) {
	st, err := s.Channel.Status(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"next": toItemPtr(st.Next), "queue": toItems(st.Queue)})
}

func (s *Server) enqueue(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		Item string `json:"item"`
		// PlaylistPos queues the n-th Item (1-based) of the playing Playlist instead of a Library reference.
		PlaylistPos int `json:"playlist_pos"`
	}
	if !decode(w, r, &body) {
		return
	}
	var it engine.Item
	var err error
	if body.PlaylistPos > 0 {
		var items []engine.Item
		if items, err = s.Channel.Playlist(r.Context()); err == nil {
			if body.PlaylistPos > len(items) {
				err = core.ErrNoSuchEntry
			} else {
				it = items[body.PlaylistPos-1]
			}
		}
	} else {
		it, err = s.Resolve(r.Context(), body.Item)
	}
	if err != nil {
		fail(w, err)
		return
	}
	if err := s.Channel.Enqueue(r.Context(), it); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("enqueue", "by", p.Name, "item", it.ID)
	writeJSON(w, http.StatusOK, toItem(it))
}

func (s *Server) queueRemove(w http.ResponseWriter, r *http.Request, p Principal) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "the queue number must be a number")
		return
	}
	if err := s.Channel.QueueRemove(r.Context(), n); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("queue remove", "by", p.Name, "n", n)
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) queueClear(w http.ResponseWriter, r *http.Request, p Principal) {
	if err := s.Channel.QueueClear(r.Context()); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("queue clear", "by", p.Name)
	writeJSON(w, http.StatusOK, map[string]any{})
}

// gotoPlaylist plays the n-th Item of the playing Playlist next (now: cutting the playing one).
func (s *Server) gotoPlaylist(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		N   int  `json:"n"`
		Now bool `json:"now"`
	}
	if !decode(w, r, &body) {
		return
	}
	it, err := s.Channel.GotoPlaylist(r.Context(), body.N, body.Now)
	if err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("goto", "by", p.Name, "n", body.N, "now", body.Now, "item", it.ID)
	writeJSON(w, http.StatusOK, toItem(it))
}

// getPlaylist and putPlaylist work on the active playlist.
func (s *Server) getPlaylist(w http.ResponseWriter, r *http.Request, _ Principal) {
	name, err := s.Playlists.Active(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	items := []engine.Item{}
	if name != "" {
		if items, err = s.Playlists.Get(r.Context(), name); err != nil {
			fail(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "items": toItems(items)})
}

const defaultPlaylist = "main"

func (s *Server) putPlaylist(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		Items []string `json:"items"`
	}
	if !decode(w, r, &body) {
		return
	}
	name, err := s.Playlists.Active(r.Context())
	if err == nil && name == "" {
		name = defaultPlaylist
	}
	if err == nil {
		err = s.Playlists.Put(r.Context(), name, body.Items)
	}
	if err == nil {
		err = s.Playlists.Activate(r.Context(), name)
	}
	if err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("playlist set", "by", p.Name, "playlist", name, "items", len(body.Items))
	s.showNamed(w, r, name)
}

type libraryItemJSON struct {
	itemJSON
	Path       string               `json:"path"`
	Container  string               `json:"container"`
	VideoCodec string               `json:"video_codec"`
	Width      int                  `json:"width"`
	Height     int                  `json:"height"`
	FPS        float64              `json:"fps"`
	Audio      []library.AudioTrack `json:"audio"`
	Subtitles  []library.Subtitle   `json:"subtitles"`
	Flags      []string             `json:"flags"`
	Credits    []library.Segment    `json:"credits"`
	GainDB     *float64             `json:"gain_db,omitempty"`
}

func toLibraryItem(it library.Item) libraryItemJSON {
	return libraryItemJSON{
		itemJSON: itemJSON{ID: it.ID, Title: it.Title, DurationSec: it.Duration},
		Path:     it.Path, Container: it.Container, VideoCodec: it.VideoCodec, Width: it.Width, Height: it.Height,
		FPS: it.FPS, Audio: nonNil(it.Audio), Subtitles: nonNil(it.Subtitles), Flags: nonNil(it.Flags),
		Credits: nonNil(it.Credits), GainDB: it.GainDB,
	}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (s *Server) library(w http.ResponseWriter, r *http.Request, _ Principal) {
	q := library.Query{Text: r.URL.Query().Get("q"), Flag: r.URL.Query().Get("flag")}
	var err error
	if q.Limit, err = intParam(r, "limit"); err == nil {
		q.Offset, err = intParam(r, "offset")
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	items, total, err := s.Catalog.Search(r.Context(), q)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]libraryItemJSON, 0, len(items))
	for _, it := range items {
		out = append(out, toLibraryItem(it))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "total": total})
}

func intParam(r *http.Request, name string) (int, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative number", name)
	}
	return n, nil
}

func (s *Server) libraryItem(w http.ResponseWriter, r *http.Request, _ Principal) {
	ref := r.URL.Query().Get("ref")
	it, err := s.Catalog.ByPath(r.Context(), ref)
	if err != nil {
		it, err = s.Catalog.Get(r.Context(), ref)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toLibraryItem(it))
}

func (s *Server) getMaster(w http.ResponseWriter, r *http.Request, _ Principal) {
	rot, err := s.Playlists.Rotation(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlists": orEmpty(rot.Names), "current": rot.Current, "one_off": orEmpty(rot.OneOff)})
}

func orEmpty(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func (s *Server) putMaster(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		Playlists []string `json:"playlists"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.Playlists.SetRotation(r.Context(), body.Playlists); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("rotation set", "by", p.Name, "playlists", body.Playlists)
	s.getMaster(w, r, p)
}

func (s *Server) listPlaylists(w http.ResponseWriter, r *http.Request, _ Principal) {
	list, err := s.Playlists.List(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	type pj struct {
		Name       string `json:"name"`
		Items      int    `json:"items"`
		Active     bool   `json:"active"`
		NoSkipVote bool   `json:"no_skip_vote"`
		NoNextVote bool   `json:"no_next_vote"`
	}
	out := make([]pj, 0, len(list))
	for _, p := range list {
		out = append(out, pj{p.Name, p.Items, p.Active, p.Restrictions.NoSkipVote, p.Restrictions.NoNextVote})
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlists": out})
}

func (s *Server) showNamed(w http.ResponseWriter, r *http.Request, name string) {
	items, err := s.Playlists.Get(r.Context(), name)
	if err != nil {
		fail(w, err)
		return
	}
	active, _ := s.Playlists.Active(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "active": name == active, "items": toItems(items)})
}

func (s *Server) showPlaylist(w http.ResponseWriter, r *http.Request, _ Principal) {
	s.showNamed(w, r, r.PathValue("name"))
}

// changePlaylist builds the handler of a Command that takes {"items": [refs]}.
func (s *Server) changePlaylist(op func(Playlists) func(context.Context, string, []string) error) func(http.ResponseWriter, *http.Request, Principal) {
	return func(w http.ResponseWriter, r *http.Request, p Principal) {
		var body struct {
			Items []string `json:"items"`
		}
		if !decode(w, r, &body) {
			return
		}
		name := r.PathValue("name")
		if err := op(s.Playlists)(r.Context(), name, body.Items); err != nil {
			fail(w, err)
			return
		}
		s.Logger.Info("playlist changed", "by", p.Name, "playlist", name, "method", r.Method, "path", r.URL.Path)
		s.showNamed(w, r, name)
	}
}

func (s *Server) deletePlaylist(w http.ResponseWriter, r *http.Request, p Principal) {
	if err := s.Playlists.Delete(r.Context(), r.PathValue("name")); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("playlist deleted", "by", p.Name, "playlist", r.PathValue("name"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) activatePlaylist(w http.ResponseWriter, r *http.Request, p Principal) {
	if err := s.Playlists.Activate(r.Context(), r.PathValue("name")); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("playlist activated", "by", p.Name, "playlist", r.PathValue("name"))
	s.showNamed(w, r, r.PathValue("name"))
}

// credits records a credits boundary at the current position of the playing Item.
func (s *Server) credits(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		Kind string `json:"kind"` // "start" or "end"
	}
	if !decode(w, r, &body) {
		return
	}
	st, err := s.Channel.Status(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	if st.Current == nil {
		fail(w, core.ErrNotPlaying)
		return
	}
	it, err := s.Library.Get(r.Context(), st.Current.ID)
	if err != nil {
		fail(w, err)
		return
	}
	pos := st.Position.Seconds()
	segs := it.Credits
	switch body.Kind {
	case "start":
		segs = append(segs, library.Segment{Start: pos})
	case "end":
		i := len(segs) - 1
		if i < 0 || segs[i].End != nil || segs[i].Start > pos {
			writeError(w, http.StatusConflict, "no open credits segment to end here")
			return
		}
		segs[i].End = &pos
	default:
		writeError(w, http.StatusBadRequest, `kind must be "start" or "end"`)
		return
	}
	if err := s.Library.SetCredits(r.Context(), it.ID, segs); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("credits marked", "by", p.Name, "item", it.ID, "kind", body.Kind, "at", pos)
	writeJSON(w, http.StatusOK, map[string]any{"item": it.ID, "credits": segs})
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, _ Principal) {
	toks, err := s.Tokens.ListTokens(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	type tj struct {
		Name    string    `json:"name"`
		Role    string    `json:"role"`
		Created time.Time `json:"created"`
	}
	out := make([]tj, 0, len(toks))
	for _, t := range toks {
		out = append(out, tj{t.Name, t.Role, t.Created})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct{ Name, Role string }
	if !decode(w, r, &body) {
		return
	}
	switch Role(body.Role) {
	case Admin, Moderator, Viewer:
	default:
		writeError(w, http.StatusBadRequest, "role must be admin, moderator or viewer")
		return
	}
	if body.Name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	secret, err := s.Tokens.CreateToken(r.Context(), body.Name, body.Role)
	if errors.Is(err, store.ErrTokenExists) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("token created", "by", p.Name, "name", body.Name, "role", body.Role)
	writeJSON(w, http.StatusOK, map[string]string{"name": body.Name, "role": body.Role, "token": secret})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request, p Principal) {
	name := r.PathValue("name")
	ok, err := s.Tokens.DeleteToken(r.Context(), name)
	if err != nil {
		fail(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no such token")
		return
	}
	s.Logger.Info("token revoked", "by", p.Name, "name", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type voteEventJSON struct {
	Kind    string  `json:"kind"`
	Action  string  `json:"action"`
	For     int     `json:"for,omitempty"`
	Against int     `json:"against,omitempty"`
	Passed  bool    `json:"passed,omitempty"`
	Skipped bool    `json:"skipped,omitempty"`
	Chance  float64 `json:"chance,omitempty"`
	Winner  string  `json:"winner,omitempty"`
}

type eventJSON struct {
	Type  core.EventType `json:"type"`
	Time  time.Time      `json:"time"`
	State core.State     `json:"state,omitempty"`
	Item  *itemJSON      `json:"item,omitempty"`
	Error string         `json:"error,omitempty"`
	Vote  *voteEventJSON `json:"vote,omitempty"`
}

// events streams Server-Sent Events: a status snapshot first, then every change.
func (s *Server) events(w http.ResponseWriter, r *http.Request, _ Principal) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	ch, cancel, err := s.Channel.Subscribe(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	defer cancel()
	st, err := s.Channel.Status(r.Context())
	if err != nil {
		fail(w, err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	send := func(name string, v any) bool {
		b, _ := json.Marshal(v)
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		fl.Flush()
		return err == nil
	}
	if !send("snapshot", toStatus(st)) {
		return
	}
	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			fl.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			ej := eventJSON{Type: ev.Type, Time: ev.Time, State: ev.State, Item: toItemPtr(ev.Item), Error: ev.Error}
			if v := ev.Vote; v != nil {
				ej.Vote = &voteEventJSON{v.Kind, v.Action, v.For, v.Against, v.Passed, v.Skipped, v.Chance, v.Winner}
			}
			if !send(string(ev.Type), ej) {
				return
			}
		}
	}
}

// TokensFromStore authenticates bearer tokens against the Channel's state database.
func TokensFromStore(st *store.Store) TokenLookup {
	return func(ctx context.Context, secret string) (string, Role, bool, error) {
		t, ok, err := st.TokenBySecret(ctx, secret)
		return t.Name, Role(t.Role), ok, err
	}
}

func (s *Server) skipCredits(w http.ResponseWriter, r *http.Request, p Principal) {
	if err := s.Channel.SkipCredits(r.Context()); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("credits skipped", "by", p.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type choiceJSON struct {
	N     int    `json:"n"` // the number to vote with, from 1
	ID    string `json:"id"`
	Title string `json:"title"`
	Votes int    `json:"votes"`
}

type choiceVoteJSON struct {
	Enabled    bool         `json:"enabled"`
	Open       bool         `json:"open"`
	CloseAt    *time.Time   `json:"close_at,omitempty"`
	Candidates []choiceJSON `json:"candidates"`
}

func toChoice(st voting.ChoiceStatus) choiceVoteJSON {
	out := choiceVoteJSON{Enabled: st.Enabled, Open: st.Open, Candidates: []choiceJSON{}}
	if st.Open {
		t := st.CloseAt
		out.CloseAt = &t
	}
	for i, c := range st.Candidates {
		out.Candidates = append(out.Candidates, choiceJSON{i + 1, c.ID, c.Title, c.Votes})
	}
	return out
}

func (s *Server) votes(w http.ResponseWriter, r *http.Request, _ Principal) {
	st, err := s.Channel.Status(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	v := st.Votes
	skip := map[string]any{"enabled": v.Skip.Enabled, "open": v.Skip.Open, "for": v.Skip.For, "against": v.Skip.Against,
		"min_votes": v.Skip.MinVotes, "chance": v.Skip.Chance}
	if v.Skip.Open {
		skip["deadline"] = v.Skip.Deadline
	}
	next := toChoice(v.Next)
	writeJSON(w, http.StatusOK, map[string]any{"skip": skip, "next": next, "playlist": toChoice(v.Playlist), "notice": v.Notice})
}

// voter reads who is voting from the request: identities exist per platform, and the caller
// vouches for them.
type voterBody struct {
	Platform string `json:"platform"`
	User     string `json:"user"`
}

func (b voterBody) voter() (voting.Voter, error) {
	p, u := strings.TrimSpace(b.Platform), strings.TrimSpace(b.User)
	if p == "" || u == "" || len(p) > 32 || len(u) > 64 {
		return voting.Voter{}, errors.New("platform (up to 32 characters) and user (up to 64) are required")
	}
	return voting.Voter{Platform: p, ID: u}, nil
}

func (s *Server) voteSkip(w http.ResponseWriter, r *http.Request, _ Principal) {
	var body struct {
		voterBody
		Choice string `json:"choice"` // "for" or "against"
	}
	if !decode(w, r, &body) {
		return
	}
	v, err := body.voter()
	if err == nil && body.Choice != "for" && body.Choice != "against" {
		err = errors.New(`choice must be "for" or "against"`)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.Channel.CastSkip(r.Context(), v, body.Choice == "for")
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"for": res.For, "against": res.Against, "passed": res.Passed,
		"skipped": res.Skipped, "chance": res.Chance})
}

// voteChoice serves the votes among candidates ("next" Item, "playlist").
func (s *Server) voteChoice(kind string) func(http.ResponseWriter, *http.Request, Principal) {
	return func(w http.ResponseWriter, r *http.Request, _ Principal) {
		var body struct {
			voterBody
			Candidate string `json:"candidate"` // its number from 1, its id or its name
		}
		if !decode(w, r, &body) {
			return
		}
		v, err := body.voter()
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		st, err := s.Channel.Status(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		cands := st.Votes.Next.Candidates
		if kind == "playlist" {
			cands = st.Votes.Playlist.Candidates
		}
		idx, err := pickCandidate(cands, body.Candidate)
		if err != nil {
			fail(w, err)
			return
		}
		if kind == "playlist" {
			err = s.Channel.CastPlaylist(r.Context(), v, idx)
		} else {
			err = s.Channel.CastNext(r.Context(), v, idx)
		}
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "candidate": cands[idx].Title})
	}
}

// pickCandidate finds the candidate a ballot names: "2" is the second one, anything else is
// matched against ids and titles.
func pickCandidate(cands []voting.Candidate, ref string) (int, error) {
	ref = strings.TrimSpace(ref)
	if n, err := strconv.Atoi(ref); err == nil {
		if n >= 1 && n <= len(cands) {
			return n - 1, nil
		}
		return 0, fmt.Errorf("%w: %s", voting.ErrNoSuchCandidate, ref)
	}
	for i, c := range cands {
		if strings.EqualFold(c.ID, ref) || strings.EqualFold(c.Title, ref) {
			return i, nil
		}
	}
	return 0, fmt.Errorf("%w: %q", voting.ErrNoSuchCandidate, ref)
}

func (s *Server) openPlaylistVote(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		Playlists []string `json:"playlists"` // default: every playlist but the active one
		Duration  string   `json:"duration"`  // default 30m
	}
	if !decode(w, r, &body) {
		return
	}
	d := 30 * time.Minute
	if body.Duration != "" {
		var err error
		if d, err = time.ParseDuration(body.Duration); err != nil || d <= 0 {
			writeError(w, http.StatusBadRequest, "duration must be like 30m or 2h")
			return
		}
	}
	names := body.Playlists
	if len(names) == 0 {
		list, err := s.Playlists.List(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		for _, pl := range list {
			if !pl.Active && pl.Items > 0 {
				names = append(names, pl.Name)
			}
		}
	}
	if err := s.Channel.OpenPlaylistVote(r.Context(), names, d); err != nil {
		if errors.Is(err, core.ErrVotingOff) {
			fail(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Logger.Info("playlist vote opened", "by", p.Name, "playlists", names, "for", d)
	writeJSON(w, http.StatusOK, map[string]any{"playlists": names, "duration": d.String()})
}

func (s *Server) closePlaylistVote(w http.ResponseWriter, r *http.Request, p Principal) {
	if err := s.Channel.ClosePlaylistVote(r.Context()); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("playlist vote closed", "by", p.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request, _ Principal) {
	set, err := s.Channel.VotingSettings(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

// putSettings replaces the voting settings; fields left out of the body keep their defaults.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request, p Principal) {
	cur, err := s.Channel.VotingSettings(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	set := cur // a partial body changes only what it names
	if !decode(w, r, &set) {
		return
	}
	if err := s.Channel.SetVotingSettings(r.Context(), set); err != nil {
		if errors.Is(err, core.ErrVotingOff) {
			fail(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Logger.Info("voting settings changed", "by", p.Name)
	s.getSettings(w, r, p)
}

// putOptions switches votes off or on again for a playlist; fields left out stay as they are.
func (s *Server) putOptions(w http.ResponseWriter, r *http.Request, p Principal) {
	name := r.PathValue("name")
	cur, err := s.Playlists.Options(r.Context(), name)
	if err != nil {
		fail(w, err)
		return
	}
	if !decode(w, r, &cur) {
		return
	}
	if err := s.Playlists.SetOptions(r.Context(), name, cur); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("playlist options changed", "by", p.Name, "playlist", name, "options", cur)
	writeJSON(w, http.StatusOK, cur)
}

// voteFlags switches the skip and next votes on or off without touching any other setting.
func (s *Server) voteFlags(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		Skip *bool `json:"skip"`
		Next *bool `json:"next"`
	}
	if !decode(w, r, &body) {
		return
	}
	set, err := s.Channel.SetVotingFlags(r.Context(), body.Skip, body.Next)
	if err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("voting flags changed", "by", p.Name, "skip", set.Skip.Enabled, "next", set.Next.Enabled)
	writeJSON(w, http.StatusOK, map[string]bool{"skip": set.Skip.Enabled, "next": set.Next.Enabled})
}
