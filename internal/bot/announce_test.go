package bot

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLineFor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"skip":{"enabled":false},"next":{"open":true,"candidates":[{"n":1,"title":"A","votes":0},{"n":2,"title":"B","votes":0}]},"playlist":{"open":false}}`))
	}))
	defer srv.Close()
	b := New(Config{}, &API{Base: srv.URL, Token: "t"}, nil)
	ctx := context.Background()

	title := &struct{ ID, Title string }{"", "Alien"}
	vote := func(kind, action string, mod func(*Event)) Event {
		ev := Event{Type: "vote", Vote: &struct {
			Kind, Action string
			For, Against int
			Passed       bool
			Skipped      bool
			Chance       float64
			Winner       string
		}{Kind: kind, Action: action}}
		if mod != nil {
			mod(&ev)
		}
		return ev
	}
	for name, tc := range map[string]struct {
		ev   Event
		want string
	}{
		"started":            {Event{Type: "started", Item: title}, "Сейчас играет: Alien"},
		"credits":            {Event{Type: "credits_skipped"}, "Титры пропущены"},
		"skip passed":        {vote("skip", "passed", func(e *Event) { e.Vote.Passed, e.Vote.Skipped, e.Vote.For, e.Vote.Chance = true, true, 3, 0.8 }), "прошло (3 за, шанс 80%): пропускаем"},
		"skip roll failed":   {vote("skip", "passed", func(e *Event) { e.Vote.Passed, e.Vote.For, e.Vote.Chance = true, 3, 0.5 }), "шанс 50% не сработал"},
		"skip cast":          {vote("skip", "cast", nil), ""},
		"next opened":        {vote("next", "opened", nil), "Выбираем следующий фильм. следующий (!vote N): 1) A (0)  2) B (0)"},
		"next winner":        {vote("next", "winner", func(e *Event) { e.Vote.Winner = "Heat" }), "Следующим будет: Heat"},
		"playlist winner":    {vote("playlist", "winner", func(e *Event) { e.Vote.Winner = "horror" }), "Выбран плейлист: horror"},
		"playlist no winner": {vote("playlist", "winner", nil), ""},
		"queue":              {Event{Type: "queue"}, ""},
	} {
		if got := b.lineFor(ctx, tc.ev); !strings.Contains(got, tc.want) || (tc.want == "" && got != "") {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestStartedAnnouncesMoviesAndPlaylistChangesOnly(t *testing.T) {
	current := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master":
			fmt.Fprintf(w, `{"playlists":["tbbt","south-park"],"current":%d}`, current)
		case "/playlists/tbbt":
			w.Write([]byte(`{"items":[{"id":"t1"},{"id":"t2"}]}`))
		case "/playlists/south-park":
			w.Write([]byte(`{"items":[{"id":"s1"},{"id":"s2"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	b := New(Config{}, &API{Base: srv.URL, Token: "t"}, nil)
	ctx := context.Background()
	started := func(id, title string) string {
		return b.lineFor(ctx, Event{Type: "started", Item: &struct{ ID, Title string }{id, title}})
	}

	b.playlist = b.api.CurrentPlaylist(ctx)
	if got := started("t1", "The Big Bang Theory (2007) S09E02"); got != "" {
		t.Errorf("next episode of the same playlist: %q, want nothing", got)
	}
	if got := started("", "Alien (1979)"); got != "Сейчас играет: Alien (1979)" {
		t.Errorf("movie: %q", got)
	}
	// the rotation moves on when the last Item of a playlist is taken, before that Item starts
	current = 1
	if got := started("t2", "The Big Bang Theory (2007) S12E24"); got != "" {
		t.Errorf("last episode of the old playlist: %q, want nothing", got)
	}
	if got := started("s1", "South Park (1997) S01E01"); got != "Плейлист south-park. Сейчас играет: South Park (1997) S01E01" {
		t.Errorf("first episode of a new playlist: %q", got)
	}
	if got := started("s2", "South Park (1997) S01E02"); got != "" {
		t.Errorf("second episode: %q, want nothing", got)
	}

	lost := New(Config{}, &API{Base: "http://127.0.0.1:1", Token: "t"}, nil)
	if got := lost.lineFor(ctx, Event{Type: "started", Item: &struct{ ID, Title string }{"", "X S01E01"}}); got != "Сейчас играет: X S01E01" {
		t.Errorf("playlist unknown: %q, want the plain line", got)
	}
}
