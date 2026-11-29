package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

type Channel interface {
	Status(ctx context.Context) (core.Status, error)
	Skip(ctx context.Context) error
	Enqueue(ctx context.Context, it engine.Item) error
	SetPlaylist(ctx context.Context, items []engine.Item) error
	Playlist(ctx context.Context) ([]engine.Item, error)
	Subscribe(ctx context.Context) (<-chan core.Event, func(), error)
}

// Credits is the part of the Library the API writes to (mark-credits).
type Credits interface {
	Get(ctx context.Context, id string) (library.Item, error)
	SetCredits(ctx context.Context, id string, segs []library.Segment) error
}

type Tokens interface {
	CreateToken(ctx context.Context, name, role string) (string, error)
	ListTokens(ctx context.Context) ([]store.Token, error)
	DeleteToken(ctx context.Context, name string) (bool, error)
}

// Resolver turns a Library path or id into an Item; it returns library.ErrNotFound for none.
type Resolver func(ctx context.Context, ref string) (engine.Item, error)

type Options struct {
	Channel Channel
	Library Credits
	Tokens  Tokens
	Resolve Resolver
	Matrix  Matrix // nil means DefaultMatrix
	Logger  *slog.Logger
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
	route("GET /queue", CmdStatus, s.queue)
	route("POST /queue", CmdEnqueue, s.enqueue)
	route("GET /playlist", CmdPlaylist, s.getPlaylist)
	route("PUT /playlist", CmdPlaylist, s.putPlaylist)
	route("POST /credits", CmdCredits, s.credits)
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
	case errors.Is(err, core.ErrNotPlaying):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, library.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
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
	}
	if !decode(w, r, &body) {
		return
	}
	it, err := s.Resolve(r.Context(), body.Item)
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

func (s *Server) getPlaylist(w http.ResponseWriter, r *http.Request, _ Principal) {
	items, err := s.Channel.Playlist(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": toItems(items)})
}

func (s *Server) putPlaylist(w http.ResponseWriter, r *http.Request, p Principal) {
	var body struct {
		Items []string `json:"items"`
	}
	if !decode(w, r, &body) {
		return
	}
	items := make([]engine.Item, 0, len(body.Items))
	for _, ref := range body.Items {
		it, err := s.Resolve(r.Context(), ref)
		if err != nil {
			writeError(w, http.StatusNotFound, fmt.Sprintf("%s: %v", ref, err))
			return
		}
		items = append(items, it)
	}
	if err := s.Channel.SetPlaylist(r.Context(), items); err != nil {
		fail(w, err)
		return
	}
	s.Logger.Info("playlist set", "by", p.Name, "items", len(items))
	writeJSON(w, http.StatusOK, map[string]any{"items": toItems(items)})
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

type eventJSON struct {
	Type  core.EventType `json:"type"`
	Time  time.Time      `json:"time"`
	State core.State     `json:"state,omitempty"`
	Item  *itemJSON      `json:"item,omitempty"`
	Error string         `json:"error,omitempty"`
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
			if !send(string(ev.Type), eventJSON{Type: ev.Type, Time: ev.Time, State: ev.State, Item: toItemPtr(ev.Item), Error: ev.Error}) {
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
