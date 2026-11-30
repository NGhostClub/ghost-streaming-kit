package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type call struct {
	Method, Path, Auth, Body string
}

// ctlRun runs the CLI against a stub server that answers every request with reply.
func ctlRun(t *testing.T, code int, reply string, stdin string, args ...string) (calls []call, out, errOut string, rc int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)})
		w.WriteHeader(code)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	rc = run(append([]string{"-url", srv.URL, "-token", "cs_x"}, args...), strings.NewReader(stdin), &so, &se)
	return calls, so.String(), se.String(), rc
}

func TestStatusIsReadable(t *testing.T) {
	calls, out, _, rc := ctlRun(t, 200, `{"state":"playing","current":{"id":"1","title":"Film","duration_sec":5400},
		"position_sec":3725,"next":{"id":"2","title":"Next"},"queue":[{"title":"Q1"},{"title":"Q2"}]}`, "", "status")
	if rc != 0 || calls[0].Method != "GET" || calls[0].Path != "/status" || calls[0].Auth != "Bearer cs_x" {
		t.Fatalf("rc=%d calls=%+v", rc, calls)
	}
	for _, want := range []string{"state:   playing", "playing: Film  1:02:05 / 1:30:00", "next:    Next", "queue:   Q1, Q2"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestCommandsMapToRequests(t *testing.T) {
	for _, tc := range []struct {
		args         []string
		stdin        string
		method, path string
		body         string
	}{
		{[]string{"skip"}, "", "POST", "/skip", ""},
		{[]string{"queue"}, "", "GET", "/queue", ""},
		{[]string{"queue", "add", "films/a.mkv"}, "", "POST", "/queue", `{"item":"films/a.mkv"}`},
		{[]string{"queue", "pick", "7"}, "", "POST", "/queue", `{"playlist_pos":7}`},
		{[]string{"queue", "remove", "2"}, "", "DELETE", "/queue/2", ""},
		{[]string{"queue", "clear"}, "", "POST", "/queue/clear", ""},
		{[]string{"playlist", "goto", "12"}, "", "POST", "/playlist/goto", `{"n":12,"now":true}`},
		{[]string{"playlist", "goto", "12", "next"}, "", "POST", "/playlist/goto", `{"n":12,"now":false}`},
		{[]string{"playlist"}, "", "GET", "/playlist", ""},
		{[]string{"playlist", "set", "a.mkv", "b.mkv"}, "", "PUT", "/playlist", `{"items":["a.mkv","b.mkv"]}`},
		{[]string{"playlist", "set", "-"}, "a.mkv\n\n b.mkv \n", "PUT", "/playlist", `{"items":["a.mkv","b.mkv"]}`},
		{[]string{"credits", "start"}, "", "POST", "/credits", `{"kind":"start"}`},
		{[]string{"credits", "skip"}, "", "POST", "/credits/skip", ""},
		{[]string{"vote", "skip", "for", "twitch", "u1"}, "", "POST", "/votes/skip", `{"choice":"for","platform":"twitch","user":"u1"}`},
		{[]string{"vote", "next", "2", "discord", "u2"}, "", "POST", "/votes/next", `{"candidate":"2","platform":"discord","user":"u2"}`},
		{[]string{"vote", "playlist", "anime", "twitch", "u3"}, "", "POST", "/votes/playlist", `{"candidate":"anime","platform":"twitch","user":"u3"}`},
		{[]string{"vote", "playlist", "open", "-d", "2h", "horror", "anime"}, "", "POST", "/votes/playlist/open", `{"duration":"2h","playlists":["horror","anime"]}`},
		{[]string{"vote", "playlist", "close"}, "", "POST", "/votes/playlist/close", ""},
		{[]string{"library", "show", "films/a b.mkv"}, "", "GET", "/library/item", ""},
		{[]string{"playlists", "set", "night", "a.mkv", "b.mkv"}, "", "PUT", "/playlists/night", `{"items":["a.mkv","b.mkv"]}`},
		{[]string{"playlists", "set", "Friday night", "-"}, "a.mkv\nb.mkv\n", "PUT", "/playlists/Friday night", `{"items":["a.mkv","b.mkv"]}`},
		{[]string{"playlists", "add", "night", "c.mkv"}, "", "POST", "/playlists/night/items", `{"items":["c.mkv"]}`},
		{[]string{"playlists", "remove", "night", "c.mkv"}, "", "POST", "/playlists/night/remove", `{"items":["c.mkv"]}`},
		{[]string{"playlists", "delete", "night"}, "", "DELETE", "/playlists/night", ""},
		{[]string{"playlists", "activate", "night"}, "", "POST", "/playlists/night/activate", ""},
		{[]string{"playlists", "options", "anime", "skip=off", "next=off"}, "", "PUT", "/playlists/anime/options", `{"no_skip_vote":true,"no_next_vote":true}`},
		{[]string{"playlists", "options", "films", "skip=on"}, "", "PUT", "/playlists/films/options", `{"no_skip_vote":false}`},
		{[]string{"vote", "flags", "skip=off", "next=on"}, "", "POST", "/votes/flags", `{"skip":false,"next":true}`},
		{[]string{"token", "list"}, "", "GET", "/tokens", ""},
		{[]string{"token", "create", "bot", "moderator"}, "", "POST", "/tokens", `{"name":"bot","role":"moderator"}`},
		{[]string{"token", "revoke", "bot"}, "", "DELETE", "/tokens/bot", ""},
	} {
		calls, _, errOut, rc := ctlRun(t, 200, `{"ok":true}`, tc.stdin, tc.args...)
		if rc != 0 || len(calls) != 1 {
			t.Errorf("%v: rc=%d calls=%d err=%s", tc.args, rc, len(calls), errOut)
			continue
		}
		c := calls[0]
		if c.Method != tc.method || c.Path != tc.path || (tc.body != "" && !jsonEqual(c.Body, tc.body)) {
			t.Errorf("%v: got %+v, want %s %s %s", tc.args, c, tc.method, tc.path, tc.body)
		}
	}
}

func jsonEqual(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && jsonString(x) == jsonString(y)
}

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestServerErrorsBecomeExitCode1(t *testing.T) {
	_, _, errOut, rc := ctlRun(t, 409, `{"error":"nothing is playing"}`, "", "skip")
	if rc != 1 || !strings.Contains(errOut, "nothing is playing (409)") {
		t.Fatalf("rc=%d err=%q", rc, errOut)
	}
}

func TestUsageErrors(t *testing.T) {
	var so, se bytes.Buffer
	if rc := run(nil, strings.NewReader(""), &so, &se); rc != 2 {
		t.Fatalf("no args: rc=%d", rc)
	}
	if rc := run([]string{"-url", "http://x", "frobnicate"}, strings.NewReader(""), &so, &se); rc != 1 || !strings.Contains(se.String(), "unknown command") {
		t.Fatalf("unknown command: rc=%d err=%q", rc, se.String())
	}
	if rc := run([]string{"status"}, strings.NewReader(""), &so, &se); rc != 2 {
		t.Fatalf("no socket or url: rc=%d", rc)
	}
}

func TestEventsPrintsEachDataLine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "event: snapshot\ndata: {\"state\":\"slate\"}\n\n: keep-alive\n\nevent: state\ndata: {\"type\":\"state\"}\n\n")
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	if rc := run([]string{"-url", srv.URL, "events"}, strings.NewReader(""), &so, &se); rc != 0 {
		t.Fatalf("rc=%d err=%s", rc, se.String())
	}
	if got := strings.TrimSpace(so.String()); got != "{\"state\":\"slate\"}\n{\"type\":\"state\"}" {
		t.Fatalf("output = %q", got)
	}
}

func TestExplicitURLBeatsSocketFromTheEnvironment(t *testing.T) {
	t.Setenv("CINEMA_SOCKET", "/nonexistent/control.sock")
	calls, _, errOut, rc := ctlRun(t, 200, `{"ok":true}`, "", "skip")
	if rc != 0 || len(calls) != 1 {
		t.Fatalf("rc=%d calls=%d err=%s: the -url flag must win over $CINEMA_SOCKET", rc, len(calls), errOut)
	}
}

func TestLibraryListingSendsTheFiltersAndPrintsATable(t *testing.T) {
	var q string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		io.WriteString(w, `{"items":[{"path":"tv/a.mkv","duration_sec":1325,"flags":["legacy","vfr"]},{"path":"b.mkv","duration_sec":7325,"flags":[]}],"total":9}`)
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	rc := run([]string{"-url", srv.URL, "library", "-q", "friends s01", "-flag", "legacy", "-limit", "2", "-offset", "4"}, strings.NewReader(""), &so, &se)
	if rc != 0 {
		t.Fatalf("rc=%d err=%s", rc, se.String())
	}
	for _, want := range []string{"q=friends+s01", "flag=legacy", "limit=2", "offset=4"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q lacks %s", q, want)
		}
	}
	for _, want := range []string{"0:22:05  tv/a.mkv  [legacy,vfr]", "2:02:05  b.mkv\n", "2 of 9"} {
		if !strings.Contains(so.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, so.String())
		}
	}
	if rc := run([]string{"-url", srv.URL, "library", "stray"}, strings.NewReader(""), &so, &se); rc != 1 {
		t.Fatalf("stray argument: rc=%d", rc)
	}
}

func TestPlaylistsListAndShow(t *testing.T) {
	_, out, _, _ := ctlRun(t, 200, `{"playlists":[{"name":"main","items":3,"active":true},{"name":"anime","items":9,"active":false,"no_skip_vote":true,"no_next_vote":true},{"name":"night","items":0,"active":false,"no_skip_vote":true}]}`, "", "playlists")
	if out != "* main (3 items)\n  anime (9 items)  [no skip/next vote]\n  night (0 items)  [no skip vote]\n" {
		t.Fatalf("list = %q", out)
	}
	_, out, _, _ = ctlRun(t, 200, `{"name":"main","active":true,"items":[{"title":"A","duration_sec":65},{"title":"B","duration_sec":3600}]}`, "", "playlists", "show", "main")
	if !strings.HasPrefix(out, "main (active)\n") || !strings.Contains(out, "   1   0:01:05  A\n") || !strings.Contains(out, "   2   1:00:00  B\n") {
		t.Fatalf("show = %q", out)
	}
}

func TestOutputsTable(t *testing.T) {
	_, out, _, rc := ctlRun(t, 200, `{"outputs":[{"name":"twitch","rendition":0,"state":"running","restarts":0,"dropped":0},
		{"name":"low","rendition":1,"state":"backoff","restarts":3,"dropped":40,"last_error":"Connection refused"}]}`, "", "outputs")
	if rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	for _, want := range []string{"twitch           running  rendition 0  restarts 0  dropped 0", "low              backoff  rendition 1  restarts 3  dropped 40", "last error: Connection refused"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestVotesAreReadable(t *testing.T) {
	_, out, _, rc := ctlRun(t, 200, `{"skip":{"enabled":true,"open":true,"for":2,"against":1,"min_votes":3,"chance":0.64},
		"next":{"open":true,"candidates":[{"n":1,"title":"Alien","votes":4},{"n":2,"title":"Heat","votes":1}]},
		"playlist":{"open":false,"candidates":[]},"notice":"skip passed"}`, "", "votes")
	if rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	for _, want := range []string{"skip vote:     open, 2/3 for, 1 against, chance 64%", "next vote:     open", "  1  Alien", "playlist vote: closed", "notice:        skip passed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestSettingsSetEditsTypedFieldsAndSendsTheWholeDocument(t *testing.T) {
	var put string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			b, _ := io.ReadAll(r.Body)
			put = string(b)
		}
		io.WriteString(w, `{"skip":{"enabled":false,"window":"10m0s","min_votes":3,"ratio":0.6},"next":{"enabled":false,"candidates":5}}`)
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	rc := run([]string{"-url", srv.URL, "settings", "set", "skip.enabled=true", "skip.window=5m", "skip.min_votes=4", "next.candidates=7"}, strings.NewReader(""), &so, &se)
	if rc != 0 {
		t.Fatalf("rc=%d err=%s", rc, se.String())
	}
	var got struct {
		Skip struct {
			Enabled  bool
			Window   string
			MinVotes float64 `json:"min_votes"`
			Ratio    float64
		}
		Next struct{ Candidates float64 }
	}
	if err := json.Unmarshal([]byte(put), &got); err != nil {
		t.Fatalf("put body %q: %v", put, err)
	}
	if !got.Skip.Enabled || got.Skip.Window != "5m" || got.Skip.MinVotes != 4 || got.Skip.Ratio != 0.6 || got.Next.Candidates != 7 {
		t.Fatalf("put = %s", put)
	}

	for _, bad := range []string{"skip.nope=1", "nope=1", "skip.enabled=maybe", "skip.min_votes=many", "skip=1", "novalue"} {
		so.Reset()
		se.Reset()
		if rc := run([]string{"-url", srv.URL, "settings", "set", bad}, strings.NewReader(""), &so, &se); rc != 1 {
			t.Errorf("%q: rc=%d, want 1 (stderr %q)", bad, rc, se.String())
		}
	}
}

func TestLibraryPathsPrintsOnlyPathsOfEveryMatch(t *testing.T) {
	var q string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		io.WriteString(w, `{"items":[{"path":"Shows/A/S01E01.m4v","duration_sec":1300,"flags":[]},{"path":"Shows/A/S01E02.m4v","duration_sec":1300,"flags":["legacy"]}],"total":2}`)
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	if rc := run([]string{"-url", srv.URL, "library", "-q", "Season 01", "-paths"}, strings.NewReader(""), &so, &se); rc != 0 {
		t.Fatalf("rc=%d err=%s", rc, se.String())
	}
	if so.String() != "Shows/A/S01E01.m4v\nShows/A/S01E02.m4v\n" {
		t.Fatalf("output = %q, want one path per line and nothing else", so.String())
	}
	if !strings.Contains(q, "limit=100000") {
		t.Fatalf("query %q: -paths must ask for every match, not the first 50", q)
	}
}

func TestMasterShowsTheRotation(t *testing.T) {
	_, out, _, _ := ctlRun(t, 200, `{"playlists":["tbbt","movies","anime"],"current":1,"one_off":["horror"]}`, "", "master")
	if out != "  1. tbbt\n* 2. movies\n  3. anime\nnext, once: horror\n" {
		t.Fatalf("master = %q", out)
	}
	_, out, _, _ = ctlRun(t, 200, `{"playlists":[],"current":0,"one_off":[]}`, "", "master")
	if !strings.HasPrefix(out, "no rotation yet") {
		t.Fatalf("empty master = %q", out)
	}
}

// queueAddRun runs "queue add text" against a server whose /queue knows only the exact path "p.mkv"
// and whose /library answers with the given search result.
func queueAddRun(t *testing.T, search, text string) (posted []string, out, errOut string, rc int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/queue":
			posted = append(posted, string(b))
			if strings.Contains(string(b), `"p.mkv"`) || strings.Contains(string(b), `"id1"`) {
				io.WriteString(w, `{"title":"ok"}`)
				return
			}
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"not found"}`)
		case "/library":
			io.WriteString(w, search)
		}
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	rc = run([]string{"-url", srv.URL, "-token", "cs_x", "queue", "add", text}, strings.NewReader(""), &so, &se)
	return posted, so.String(), se.String(), rc
}

func TestQueueAddSearchesWhenThePathIsNotExact(t *testing.T) {
	posted, _, _, rc := queueAddRun(t, `{"items":[{"id":"id1","path":"Movies/Clue (1985)/Clue (1985).avi"}],"total":1}`, "clue")
	if rc != 0 || len(posted) != 2 || !strings.Contains(posted[1], `"id1"`) {
		t.Fatalf("one match: rc=%d posted=%v", rc, posted)
	}

	posted, out, _, rc := queueAddRun(t, `{"items":[{"id":"1","path":"Movies/Dune (1984)/Dune (1984).avi"},{"id":"2","path":"Movies/Dune (2021)/Dune (2021).mkv"}],"total":2}`, "dune")
	if rc != 0 || len(posted) != 1 || !strings.Contains(out, "2 matches") || !strings.Contains(out, "Dune (2021)") {
		t.Fatalf("several: rc=%d posted=%v out=%q", rc, posted, out)
	}

	posted, _, errOut, rc := queueAddRun(t, `{"items":[],"total":0}`, "zzz")
	if rc == 0 || len(posted) != 1 || !strings.Contains(errOut, "nothing in the Library matches") {
		t.Fatalf("none: rc=%d posted=%v err=%q", rc, posted, errOut)
	}

	posted, _, _, rc = queueAddRun(t, `{}`, "p.mkv")
	if rc != 0 || len(posted) != 1 {
		t.Fatalf("exact path: rc=%d posted=%v", rc, posted)
	}
}
