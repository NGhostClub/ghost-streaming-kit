package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/api"
	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine/fake"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/outputs"
	"github.com/NGhostClub/ghost-streaming-kit/internal/runner"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

type rig struct {
	t      *testing.T
	eng    *fake.Engine
	lib    *library.Library
	st     *store.Store
	local  *httptest.Server // the unix-socket side: trusted, local
	remote *httptest.Server // the 127.0.0.1 side: bearer tokens
}

func item(id string) engine.Item { return engine.Item{ID: id, Title: id, Duration: time.Minute} }

func newRig(t *testing.T, matrix api.Matrix, playlist ...string) *rig {
	t.Helper()
	dir := t.TempDir()
	lib, err := library.Open(filepath.Join(dir, "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close(); st.Close() })

	ctx := context.Background()
	for _, p := range []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"} {
		if err := lib.Upsert(ctx, library.Item{Path: p, Title: p, Duration: 60}); err != nil {
			t.Fatal(err)
		}
	}
	resolve := func(ctx context.Context, ref string) (engine.Item, error) {
		it, err := lib.ByPath(ctx, ref)
		if err != nil {
			it, err = lib.Get(ctx, ref)
		}
		return engine.Item{ID: it.ID, Title: it.Title, Duration: time.Duration(it.Duration * float64(time.Second))}, err
	}
	plays := &runner.Playlists{Store: st, Library: lib, Archive: "/arc"}
	pl, err := plays.Seed(ctx, playlist)
	if err != nil {
		t.Fatal(err)
	}

	eng := fake.New()
	settings := voting.DefaultSettings()
	settings.Skip.Enabled, settings.Next.Enabled = true, true
	ch := core.New(core.Config{Playlist: pl, Voting: &core.VotingConfig{Settings: settings, Rand: func() float64 { return 0 },
		QueuePlaylist: func(context.Context, string) error { return nil }}},
		eng, clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	plays.Channel = ch
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- ch.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })

	srv := api.New(api.Options{Channel: ch, Library: lib, Catalog: lib, Playlists: plays, Tokens: st, Resolve: resolve, Matrix: matrix})
	r := &rig{t: t, eng: eng, lib: lib, st: st}
	r.local = httptest.NewServer(srv.Handler(api.LocalSocket()))
	r.remote = httptest.NewServer(srv.Handler(api.BearerToken(api.TokensFromStore(st))))
	t.Cleanup(func() { r.local.Close(); r.remote.Close() })
	return r
}

func (r *rig) token(role string) string {
	r.t.Helper()
	secret, err := r.st.CreateToken(context.Background(), "t-"+role, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return secret
}

func call(t *testing.T, srv *httptest.Server, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, srv.URL+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (r *rig) playing(id string) {
	r.t.Helper()
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item(id)})
	r.waitPlaying()
}

// waitPlaying waits until the Channel plays an Item that the test already announced.
func (r *rig) waitPlaying() {
	r.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, st := call(r.t, r.local, "GET", "/status", "", nil); st["state"] == "playing" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	r.t.Fatal("never playing")
}

func TestRolesDecideWhatIsAllowed(t *testing.T) {
	r := newRig(t, nil, "a.mkv")
	r.playing("x")
	viewer, mod := r.token("viewer"), r.token("moderator")

	for _, tc := range []struct {
		name, method, path, token string
		want                      int
	}{
		{"no token", "GET", "/status", "", http.StatusUnauthorized},
		{"bad token", "GET", "/status", "cs_nope", http.StatusUnauthorized},
		{"viewer reads", "GET", "/status", viewer, http.StatusOK},
		{"viewer cannot skip", "POST", "/skip", viewer, http.StatusForbidden},
		{"moderator skips", "POST", "/skip", mod, http.StatusOK},
		{"moderator cannot touch tokens", "GET", "/tokens", mod, http.StatusForbidden},
	} {
		if code, _ := call(t, r.remote, tc.method, tc.path, tc.token, nil); code != tc.want {
			t.Errorf("%s: %s %s = %d, want %d", tc.name, tc.method, tc.path, code, tc.want)
		}
	}
	if r.eng.Skips() != 1 {
		t.Fatalf("engine skips = %d, want only the moderator's", r.eng.Skips())
	}
}

func TestTokensAreLocalOnlyEvenForAdmins(t *testing.T) {
	r := newRig(t, nil)
	admin := r.token("admin")
	if code, _ := call(t, r.remote, "GET", "/tokens", admin, nil); code != http.StatusForbidden {
		t.Fatalf("admin token over the network = %d, want 403", code)
	}
	code, out := call(t, r.local, "POST", "/tokens", "", map[string]string{"name": "bot", "role": "moderator"})
	if code != http.StatusOK || !strings.HasPrefix(out["token"].(string), "cs_") {
		t.Fatalf("create = %d %v", code, out)
	}
	secret := out["token"].(string)
	if code, _ := call(t, r.remote, "POST", "/skip", secret, nil); code == http.StatusUnauthorized || code == http.StatusForbidden {
		t.Fatalf("the new token was refused: %d", code)
	}
	if code, _ := call(t, r.local, "POST", "/tokens", "", map[string]string{"name": "bot", "role": "viewer"}); code != http.StatusConflict {
		t.Fatalf("duplicate name = %d, want 409", code)
	}
	if code, _ := call(t, r.local, "POST", "/tokens", "", map[string]string{"name": "x", "role": "root"}); code != http.StatusBadRequest {
		t.Fatalf("bad role = %d, want 400", code)
	}
	if code, _ := call(t, r.local, "DELETE", "/tokens/bot", "", nil); code != http.StatusOK {
		t.Fatalf("revoke = %d", code)
	}
	if code, _ := call(t, r.remote, "GET", "/status", secret, nil); code != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d, want 401", code)
	}
}

func TestPermissionOverridesFromConfig(t *testing.T) {
	m, err := api.DefaultMatrix().WithOverrides(map[string][]string{"skip": {"viewer", "moderator", "admin"}})
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, m)
	r.playing("x")
	if code, _ := call(t, r.remote, "POST", "/skip", r.token("viewer"), nil); code != http.StatusOK {
		t.Fatalf("viewer skip with the override = %d, want 200", code)
	}
	if _, err := api.DefaultMatrix().WithOverrides(map[string][]string{"nope": {"admin"}}); err == nil {
		t.Fatal("want an error for an unknown command")
	}
	if _, err := api.DefaultMatrix().WithOverrides(map[string][]string{"skip": {"root"}}); err == nil {
		t.Fatal("want an error for an unknown role")
	}
}

func TestSkipWhileNothingPlaysIsAConflict(t *testing.T) {
	r := newRig(t, nil)
	if code, _ := call(t, r.local, "POST", "/skip", "", nil); code != http.StatusConflict {
		t.Fatalf("skip with nothing playing = %d, want 409", code)
	}
}

func TestEnqueueByPathAndById(t *testing.T) {
	r := newRig(t, nil)
	if code, out := call(t, r.local, "POST", "/queue", "", map[string]string{"item": "b.mkv"}); code != http.StatusOK || out["id"] != library.ItemID("b.mkv") {
		t.Fatalf("by path = %d %v", code, out)
	}
	if code, _ := call(t, r.local, "POST", "/queue", "", map[string]string{"item": library.ItemID("c.mkv")}); code != http.StatusOK {
		t.Fatalf("by id = %d", code)
	}
	if code, _ := call(t, r.local, "POST", "/queue", "", map[string]string{"item": "nope.mkv"}); code != http.StatusNotFound {
		t.Fatalf("unknown = %d, want 404", code)
	}
	if code, _ := call(t, r.local, "POST", "/queue", "", map[string]any{"item": 5}); code != http.StatusBadRequest {
		t.Fatalf("bad body = %d, want 400", code)
	}
}

func TestActivePlaylistReadAndReplace(t *testing.T) {
	r := newRig(t, nil, "a.mkv")
	_, out := call(t, r.local, "GET", "/playlist", "", nil)
	if items := out["items"].([]any); len(items) != 1 || out["name"] != "main" {
		t.Fatalf("playlist = %v", out)
	}
	code, out := call(t, r.local, "PUT", "/playlist", "", map[string]any{"items": []string{"b.mkv", "c.mkv"}})
	if code != http.StatusOK || len(out["items"].([]any)) != 2 {
		t.Fatalf("put = %d %v", code, out)
	}
	_, out = call(t, r.local, "GET", "/playlist", "", nil)
	if first := out["items"].([]any)[0].(map[string]any); first["id"] != library.ItemID("b.mkv") {
		t.Fatalf("playlist after put = %v", out)
	}
	if code, _ := call(t, r.local, "PUT", "/playlist", "", map[string]any{"items": []string{"nope.mkv"}}); code != http.StatusNotFound {
		t.Fatalf("unknown item = %d, want 404", code)
	}
}

func TestPutPlaylistWithoutAnActiveOneCreatesMain(t *testing.T) {
	r := newRig(t, nil)
	if code, _ := call(t, r.local, "PUT", "/playlist", "", map[string]any{"items": []string{"a.mkv"}}); code != http.StatusOK {
		t.Fatalf("put = %d", code)
	}
	_, out := call(t, r.local, "GET", "/playlists", "", nil)
	pls := out["playlists"].([]any)
	if len(pls) != 1 || pls[0].(map[string]any)["name"] != "main" || pls[0].(map[string]any)["active"] != true {
		t.Fatalf("playlists = %v", out)
	}
}

func TestLibrarySearchAndItem(t *testing.T) {
	r := newRig(t, nil)
	it := library.Item{Path: "tv/Show/S01E01.mkv", Title: "Show S01E01", Duration: 1300, Container: "matroska", VideoCodec: "h264",
		Width: 1920, Height: 1080, FPS: 24, Flags: []string{library.FlagHDR}}
	if err := r.lib.Upsert(context.Background(), it); err != nil {
		t.Fatal(err)
	}

	_, out := call(t, r.local, "GET", "/library?q=show", "", nil)
	items := out["items"].([]any)
	if len(items) != 1 || out["total"].(float64) != 1 {
		t.Fatalf("search = %v", out)
	}
	if first := items[0].(map[string]any); first["path"] != "tv/Show/S01E01.mkv" || first["flags"].([]any)[0] != "hdr" {
		t.Fatalf("item = %v", first)
	}
	if _, out = call(t, r.local, "GET", "/library?flag=hdr", "", nil); out["total"].(float64) != 1 {
		t.Fatalf("flag search = %v", out)
	}
	_, out = call(t, r.local, "GET", "/library?limit=1&offset=1", "", nil)
	if out["total"].(float64) != 5 || len(out["items"].([]any)) != 1 {
		t.Fatalf("page = %v", out)
	}
	if code, _ := call(t, r.local, "GET", "/library?limit=x", "", nil); code != http.StatusBadRequest {
		t.Fatalf("bad limit = %d, want 400", code)
	}

	code, out := call(t, r.local, "GET", "/library/item?ref=tv/Show/S01E01.mkv", "", nil)
	if code != http.StatusOK || out["video_codec"] != "h264" || out["width"].(float64) != 1920 {
		t.Fatalf("item = %d %v", code, out)
	}
	if code, _ := call(t, r.local, "GET", "/library/item?ref=nope", "", nil); code != http.StatusNotFound {
		t.Fatalf("unknown item = %d, want 404", code)
	}
}

func TestNamedPlaylistsOverHTTP(t *testing.T) {
	r := newRig(t, nil, "a.mkv")
	if code, out := call(t, r.local, "PUT", "/playlists/night", "", map[string]any{"items": []string{"b.mkv", "c.mkv"}}); code != http.StatusOK || out["active"] != false {
		t.Fatalf("create = %d %v", code, out)
	}
	if code, out := call(t, r.local, "POST", "/playlists/night/items", "", map[string]any{"items": []string{"a.mkv"}}); code != http.StatusOK || len(out["items"].([]any)) != 3 {
		t.Fatalf("add = %d %v", code, out)
	}
	if code, out := call(t, r.local, "POST", "/playlists/night/remove", "", map[string]any{"items": []string{"b.mkv"}}); code != http.StatusOK || len(out["items"].([]any)) != 2 {
		t.Fatalf("remove = %d %v", code, out)
	}
	if code, out := call(t, r.local, "POST", "/playlists/night/activate", "", nil); code != http.StatusOK || out["active"] != true {
		t.Fatalf("activate = %d %v", code, out)
	}
	_, out := call(t, r.local, "GET", "/playlists", "", nil)
	if len(out["playlists"].([]any)) != 2 {
		t.Fatalf("list = %v", out)
	}

	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"GET", "/playlists/nope", nil, http.StatusNotFound},
		{"POST", "/playlists/nope/activate", nil, http.StatusNotFound},
		{"POST", "/playlists/nope/items", map[string]any{"items": []string{"a.mkv"}}, http.StatusNotFound},
		{"PUT", "/playlists/x", map[string]any{"items": []string{"nope.mkv"}}, http.StatusNotFound},
		{"PUT", "/playlists/-bad", map[string]any{"items": []string{}}, http.StatusBadRequest},
		{"DELETE", "/playlists/night", nil, http.StatusConflict},
		{"DELETE", "/playlists/main", nil, http.StatusOK},
		{"DELETE", "/playlists/main", nil, http.StatusNotFound},
	} {
		if code, out := call(t, r.local, tc.method, tc.path, "", tc.body); code != tc.want {
			t.Errorf("%s %s = %d %v, want %d", tc.method, tc.path, code, out, tc.want)
		}
	}
}

type fakeOutputs struct{}

func (fakeOutputs) Status() []outputs.Status {
	return []outputs.Status{
		{Name: "twitch", State: outputs.Running},
		{Name: "low", Rendition: 1, State: outputs.Backoff, Restarts: 3, Dropped: 40, LastError: "Connection refused"},
	}
}

func TestOutputsStatus(t *testing.T) {
	r := newRig(t, nil)
	// the rig has no Outputs: an empty list, not an error
	if code, out := call(t, r.local, "GET", "/outputs", "", nil); code != http.StatusOK || len(out["outputs"].([]any)) != 0 {
		t.Fatalf("no outputs = %d %v", code, out)
	}
	srv := api.New(api.Options{Outputs: fakeOutputs{}})
	ts := httptest.NewServer(srv.Handler(api.LocalSocket()))
	defer ts.Close()
	code, out := call(t, ts, "GET", "/outputs", "", nil)
	list := out["outputs"].([]any)
	if code != http.StatusOK || len(list) != 2 {
		t.Fatalf("outputs = %d %v", code, out)
	}
	low := list[1].(map[string]any)
	if low["name"] != "low" || low["state"] != "backoff" || low["restarts"].(float64) != 3 || low["last_error"] != "Connection refused" {
		t.Fatalf("low = %v", low)
	}
	if _, leaked := list[0].(map[string]any)["url"]; leaked {
		t.Fatal("the API must never expose an Output's URL: it carries the stream key")
	}
}

func TestViewersCannotBrowseTheLibraryOrChangePlaylists(t *testing.T) {
	r := newRig(t, nil)
	viewer := r.token("viewer")
	for _, path := range []string{"/library", "/playlists"} {
		if code, _ := call(t, r.remote, "GET", path, viewer, nil); code != http.StatusForbidden {
			t.Errorf("viewer GET %s = %d, want 403", path, code)
		}
	}
}

func TestMarkCreditsStartAndEnd(t *testing.T) {
	r := newRig(t, nil)
	id := library.ItemID("a.mkv")
	if code, _ := call(t, r.local, "POST", "/credits", "", map[string]string{"kind": "start"}); code != http.StatusConflict {
		t.Fatalf("nothing playing = %d, want 409", code)
	}
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: engine.Item{ID: id, Title: "a"}})
	r.playing(id)

	r.eng.SetStatus(engine.Status{Position: 100 * time.Second})
	if code, out := call(t, r.local, "POST", "/credits", "", map[string]string{"kind": "start"}); code != http.StatusOK {
		t.Fatalf("start = %d %v", code, out)
	}
	r.eng.SetStatus(engine.Status{Position: 130 * time.Second})
	if code, _ := call(t, r.local, "POST", "/credits", "", map[string]string{"kind": "end"}); code != http.StatusOK {
		t.Fatalf("end = %d", code)
	}
	if code, _ := call(t, r.local, "POST", "/credits", "", map[string]string{"kind": "end"}); code != http.StatusConflict {
		t.Fatalf("second end = %d, want 409 (no open segment)", code)
	}
	if code, _ := call(t, r.local, "POST", "/credits", "", map[string]string{"kind": "middle"}); code != http.StatusBadRequest {
		t.Fatalf("bad kind = %d, want 400", code)
	}

	it, err := r.lib.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(it.Credits) != 1 || it.Credits[0].Start != 100 || it.Credits[0].End == nil || *it.Credits[0].End != 130 {
		t.Fatalf("credits = %+v, want one segment 100..130", it.Credits)
	}
}

func TestEventsStreamSnapshotThenChanges(t *testing.T) {
	r := newRig(t, nil)
	req, _ := http.NewRequest("GET", r.remote.URL+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+r.token("viewer"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	events := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if name, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				events <- name
			}
		}
		close(events)
	}()
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("event %q, want %q", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no %q event", want)
		}
	}
	expect("snapshot")
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item("x")})
	expect("state")
	expect("started")
}

func TestSkipVoteOverHTTP(t *testing.T) {
	r := newRig(t, nil, "a.mkv", "b.mkv")
	viewer := r.token("viewer")
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item("x")})
	r.playing("x")

	vote := func(user, choice string) (int, map[string]any) {
		return call(t, r.remote, "POST", "/votes/skip", viewer, map[string]string{"platform": "twitch", "user": user, "choice": choice})
	}
	if code, _ := vote("", "for"); code != http.StatusBadRequest {
		t.Fatalf("no user = %d, want 400", code)
	}
	if code, _ := vote("u1", "maybe"); code != http.StatusBadRequest {
		t.Fatalf("bad choice = %d, want 400", code)
	}
	for _, u := range []string{"u1", "u2"} {
		if code, out := vote(u, "for"); code != http.StatusOK || out["passed"] != false {
			t.Fatalf("%s = %d %v", u, code, out)
		}
	}
	code, out := vote("u3", "for")
	if code != http.StatusOK || out["passed"] != true || out["skipped"] != true || out["for"].(float64) != 3 {
		t.Fatalf("third vote = %d %v", code, out)
	}
	if r.eng.Skips() != 1 {
		t.Fatalf("engine skips = %d, want 1", r.eng.Skips())
	}
	if code, _ := vote("u4", "for"); code != http.StatusConflict {
		t.Fatalf("after the decision = %d, want 409 (closed)", code)
	}

	_, st := call(t, r.remote, "GET", "/votes", viewer, nil)
	skip := st["skip"].(map[string]any)
	if skip["open"] != false || skip["chance"].(float64) != 0.8 || st["notice"] == "" {
		t.Fatalf("votes = %v", st)
	}
}

func TestVotingFlagOffIsForbidden(t *testing.T) {
	r := newRig(t, nil, "a.mkv", "b.mkv")
	r.playing("x")
	if code, _ := call(t, r.local, "PUT", "/settings", "", map[string]any{"skip": map[string]any{"enabled": false}}); code != http.StatusOK {
		t.Fatalf("settings = %d", code)
	}
	code, _ := call(t, r.local, "POST", "/votes/skip", "", map[string]string{"platform": "t", "user": "u", "choice": "for"})
	if code != http.StatusForbidden {
		t.Fatalf("vote with the flag off = %d, want 403", code)
	}
}

func TestNextVoteOverHTTPByNumberIdOrTitle(t *testing.T) {
	r := newRig(t, nil, "a.mkv", "b.mkv", "c.mkv", "d.mkv")
	// a short Item keeps its skip vote and gets no next vote; switch the skip vote off for this one
	if code, _ := call(t, r.local, "POST", "/votes/flags", "", map[string]any{"skip": false}); code != http.StatusOK {
		t.Fatalf("flags = %d", code)
	}
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: engine.Item{ID: library.ItemID("a.mkv"), Title: "a.mkv", Duration: 100 * time.Second}})
	r.waitPlaying()

	_, st := call(t, r.local, "GET", "/votes", "", nil)
	next := st["next"].(map[string]any)
	cands := next["candidates"].([]any)
	if next["open"] != true || len(cands) != 3 || cands[0].(map[string]any)["n"].(float64) != 1 {
		t.Fatalf("next vote = %v", next)
	}
	if code, _ := call(t, r.local, "POST", "/votes/next", "", map[string]string{"platform": "t", "user": "u1", "candidate": "3"}); code != http.StatusOK {
		t.Fatalf("by number = %d", code)
	}
	if code, _ := call(t, r.local, "POST", "/votes/next", "", map[string]string{"platform": "t", "user": "u2", "candidate": library.ItemID("d.mkv")}); code != http.StatusOK {
		t.Fatalf("by id = %d", code)
	}
	if code, _ := call(t, r.local, "POST", "/votes/next", "", map[string]string{"platform": "t", "user": "u3", "candidate": "C.MKV"}); code != http.StatusOK {
		t.Fatalf("by title = %d", code)
	}
	for _, bad := range []string{"0", "9", "nope"} {
		if code, _ := call(t, r.local, "POST", "/votes/next", "", map[string]string{"platform": "t", "user": "u9", "candidate": bad}); code != http.StatusNotFound {
			t.Errorf("candidate %q = %d, want 404", bad, code)
		}
	}
	_, st = call(t, r.local, "GET", "/votes", "", nil)
	cands = st["next"].(map[string]any)["candidates"].([]any)
	// c got one vote (by title), d two (by number and by id)
	if cands[1].(map[string]any)["votes"].(float64) != 1 || cands[2].(map[string]any)["votes"].(float64) != 2 {
		t.Fatalf("tally = %v", cands)
	}
}

func TestPlaylistVoteOverHTTP(t *testing.T) {
	r := newRig(t, nil, "a.mkv")
	for _, p := range []string{"night", "kids"} {
		if code, _ := call(t, r.local, "PUT", "/playlists/"+p, "", map[string]any{"items": []string{"b.mkv"}}); code != http.StatusOK {
			t.Fatalf("create %s = %d", p, code)
		}
	}
	if code, _ := call(t, r.remote, "POST", "/votes/playlist/open", r.token("viewer"), map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("a viewer opening a vote = %d, want 403", code)
	}
	if code, _ := call(t, r.local, "POST", "/votes/playlist/open", "", map[string]any{"duration": "soon"}); code != http.StatusBadRequest {
		t.Fatalf("bad duration = %d, want 400", code)
	}
	code, out := call(t, r.local, "POST", "/votes/playlist/open", "", map[string]any{"duration": "2h"})
	if code != http.StatusOK || len(out["playlists"].([]any)) != 2 {
		t.Fatalf("open = %d %v, want the two inactive playlists", code, out)
	}
	if code, _ := call(t, r.local, "POST", "/votes/playlist", "", map[string]string{"platform": "t", "user": "u1", "candidate": "night"}); code != http.StatusOK {
		t.Fatalf("vote by name = %d", code)
	}
	if code, _ := call(t, r.local, "POST", "/votes/playlist/close", "", nil); code != http.StatusOK {
		t.Fatalf("close = %d", code)
	}
	if code, _ := call(t, r.local, "POST", "/votes/playlist", "", map[string]string{"platform": "t", "user": "u2", "candidate": "1"}); code != http.StatusConflict && code != http.StatusNotFound {
		t.Fatalf("vote after closing = %d, want it refused", code)
	}
}

func TestSettingsAreAdminOnlyAndPartialUpdatesKeepTheRest(t *testing.T) {
	r := newRig(t, nil)
	if code, _ := call(t, r.remote, "GET", "/settings", r.token("moderator"), nil); code != http.StatusForbidden {
		t.Fatalf("moderator reading settings = %d, want 403", code)
	}
	code, out := call(t, r.local, "PUT", "/settings", "", map[string]any{"skip": map[string]any{"min_votes": 5, "window": "3m"}})
	if code != http.StatusOK {
		t.Fatalf("put = %d %v", code, out)
	}
	skip := out["skip"].(map[string]any)
	if skip["min_votes"].(float64) != 5 || skip["window"] != "3m0s" || skip["ratio"].(float64) != 0.6 || skip["enabled"] != true {
		t.Fatalf("skip settings = %v, want min_votes and window changed, the rest kept", skip)
	}
	if code, _ := call(t, r.local, "PUT", "/settings", "", map[string]any{"skip": map[string]any{"ratio": 9}}); code != http.StatusBadRequest {
		t.Fatalf("invalid = %d, want 400", code)
	}
}

func TestSkipCreditsOverHTTP(t *testing.T) {
	r := newRig(t, nil)
	if code, _ := call(t, r.local, "POST", "/credits/skip", "", nil); code != http.StatusConflict {
		t.Fatalf("nothing playing = %d, want 409", code)
	}
	it := item("x")
	it.Credits = []engine.Segment{{Start: 40 * time.Second, End: 50 * time.Second}}
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: it})
	r.waitPlaying()
	if code, _ := call(t, r.local, "POST", "/credits/skip", "", nil); code != http.StatusConflict {
		t.Fatalf("outside the credits = %d, want 409", code)
	}
	r.eng.SetStatus(engine.Status{Position: 45 * time.Second})
	if code, _ := call(t, r.remote, "POST", "/credits/skip", r.token("viewer"), nil); code != http.StatusForbidden {
		t.Fatalf("viewer = %d, want 403", code)
	}
	if code, _ := call(t, r.remote, "POST", "/credits/skip", r.token("moderator"), nil); code != http.StatusOK {
		t.Fatalf("moderator = %d, want 200", code)
	}
	if loaded := r.eng.Loaded(); loaded[len(loaded)-1].Offset != 50*time.Second {
		t.Fatalf("loaded %+v, want the Item again at 50 s", loaded[len(loaded)-1])
	}
}

func TestVoteFlagsAreForAdminsAndModeratorsAndKeepTheOtherSettings(t *testing.T) {
	r := newRig(t, nil)
	if code, _ := call(t, r.remote, "POST", "/votes/flags", r.token("viewer"), map[string]any{"skip": false}); code != http.StatusForbidden {
		t.Fatalf("viewer = %d, want 403", code)
	}
	code, out := call(t, r.remote, "POST", "/votes/flags", r.token("moderator"), map[string]any{"skip": false})
	if code != http.StatusOK || out["skip"] != false || out["next"] != true {
		t.Fatalf("moderator = %d %v, want skip off and next left on", code, out)
	}
	_, set := call(t, r.local, "GET", "/settings", "", nil)
	if set["skip"].(map[string]any)["min_votes"].(float64) != 3 {
		t.Fatalf("other settings changed: %v", set)
	}
	code, out = call(t, r.local, "POST", "/votes/flags", "", map[string]any{"skip": true, "next": false})
	if code != http.StatusOK || out["skip"] != true || out["next"] != false {
		t.Fatalf("both = %d %v", code, out)
	}
}

func TestPlaylistOptionsSwitchVotesOffForTheActivePlaylist(t *testing.T) {
	r := newRig(t, nil, "a.mkv", "b.mkv")
	for _, p := range []string{"anime", "films"} {
		call(t, r.local, "PUT", "/playlists/"+p, "", map[string]any{"items": []string{"c.mkv", "d.mkv"}})
	}
	code, out := call(t, r.local, "PUT", "/playlists/anime/options", "", map[string]any{"no_skip_vote": true})
	if code != http.StatusOK || out["no_skip_vote"] != true || out["no_next_vote"] != false {
		t.Fatalf("options = %d %v", code, out)
	}
	// a partial update keeps the other option
	call(t, r.local, "PUT", "/playlists/anime/options", "", map[string]any{"no_next_vote": true})
	_, list := call(t, r.local, "GET", "/playlists", "", nil)
	for _, p := range list["playlists"].([]any) {
		pl := p.(map[string]any)
		switch pl["name"] {
		case "anime":
			if pl["no_skip_vote"] != true || pl["no_next_vote"] != true {
				t.Fatalf("anime = %v", pl)
			}
		case "films":
			if pl["no_skip_vote"] != false {
				t.Fatalf("films must be unrestricted: %v", pl)
			}
		}
	}

	// activating the restricted playlist closes the votes from the next Item
	if code, _ := call(t, r.local, "POST", "/playlists/anime/activate", "", nil); code != http.StatusOK {
		t.Fatalf("activate = %d", code)
	}
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item("x")})
	r.waitPlaying()
	_, votes := call(t, r.local, "GET", "/votes", "", nil)
	if votes["skip"].(map[string]any)["enabled"] != false || votes["next"].(map[string]any)["enabled"] != false {
		t.Fatalf("votes = %v, want both off on a restricted playlist", votes)
	}
	if code, _ := call(t, r.local, "PUT", "/playlists/nope/options", "", map[string]any{"no_skip_vote": true}); code != http.StatusNotFound {
		t.Fatalf("unknown playlist = %d, want 404", code)
	}
}

func TestQueueFromPlaylistPositionRemoveAndClear(t *testing.T) {
	r := newRig(t, nil, "a.mkv", "b.mkv", "c.mkv")
	if code, out := call(t, r.local, "POST", "/queue", "", map[string]any{"playlist_pos": 3}); code != http.StatusOK || out["id"] != library.ItemID("c.mkv") {
		t.Fatalf("queue pos 3 = %d %v", code, out)
	}
	if code, _ := call(t, r.local, "POST", "/queue", "", map[string]any{"playlist_pos": 9}); code != http.StatusNotFound {
		t.Fatalf("queue pos 9 = %d, want 404", code)
	}
	if code, _ := call(t, r.local, "DELETE", "/queue/7", "", nil); code != http.StatusNotFound {
		t.Fatalf("remove 7 = %d, want 404", code)
	}
	if code, _ := call(t, r.local, "DELETE", "/queue/x", "", nil); code != http.StatusBadRequest {
		t.Fatalf("remove x = %d, want 400", code)
	}
	if code, _ := call(t, r.local, "POST", "/queue/clear", "", nil); code != http.StatusOK {
		t.Fatalf("clear = %d", code)
	}
}

func TestGotoPlaylist(t *testing.T) {
	r := newRig(t, nil, "a.mkv", "b.mkv", "c.mkv")
	if code, out := call(t, r.local, "POST", "/playlist/goto", "", map[string]any{"n": 2}); code != http.StatusOK || out["id"] != library.ItemID("b.mkv") {
		t.Fatalf("goto 2 = %d %v", code, out)
	}
	if code, _ := call(t, r.local, "POST", "/playlist/goto", "", map[string]any{"n": 8}); code != http.StatusNotFound {
		t.Fatalf("goto 8 = %d, want 404", code)
	}
}
