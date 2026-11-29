package bot

import (
	"context"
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

	title := &struct{ Title string }{"Alien"}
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
