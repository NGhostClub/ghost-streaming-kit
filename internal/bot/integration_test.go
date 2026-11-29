package bot_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/api"
	"github.com/NGhostClub/ghost-streaming-kit/internal/bot"
	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine/fake"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/runner"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

// The bot against the real Control API (core with a fake engine): the JSON contract both sides
// agree on, from a chat line to what the Channel does.
func TestBotDrivesTheRealControlAPI(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	lib, _ := library.Open(filepath.Join(dir, "lib.db"))
	st, _ := store.Open(filepath.Join(dir, "state.db"))
	t.Cleanup(func() { lib.Close(); st.Close() })
	for _, p := range []string{"alien.mkv", "heat.mkv", "dune.mkv"} {
		lib.Upsert(ctx, library.Item{Path: p, Title: p, Duration: 7000})
	}
	plays := &runner.Playlists{Store: st, Library: lib, Archive: "/arc"}
	items, err := plays.Seed(ctx, []string{"alien.mkv", "heat.mkv", "dune.mkv"})
	if err != nil {
		t.Fatal(err)
	}

	set := voting.DefaultSettings()
	set.Skip.Enabled, set.Next.Enabled = true, true
	eng := fake.New()
	ch := core.New(core.Config{Playlist: items, Voting: &core.VotingConfig{Settings: set, Rand: func() float64 { return 0 }}},
		eng, clock.NewFake(time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)))
	plays.Channel = ch
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- ch.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })

	srv := httptest.NewServer(api.New(api.Options{Channel: ch, Library: lib, Catalog: lib, Playlists: plays, Tokens: st}).Handler(api.LocalSocket()))
	defer srv.Close()
	now := time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)
	b := bot.New(bot.Config{Platform: "goodgame", Now: func() time.Time { return now }}, &bot.API{Base: srv.URL, Token: "x"}, &fakeChat{})
	say := func(user, text string, mod bool) string {
		now = now.Add(time.Minute)
		m := msg(user, text)
		m.Moderator = mod
		return b.Handle(ctx, m)
	}

	if reply := say("1", "!skip", false); !strings.Contains(reply, "закрыто") {
		t.Fatalf("nothing playing yet: %q, want the vote reported closed", reply)
	}
	started := items[0]
	started.Duration = 100 * time.Second
	eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: started})
	deadline := time.Now().Add(2 * time.Second)
	for {
		if line, _ := (&bot.API{Base: srv.URL, Token: "x"}).NowLine(ctx); strings.Contains(line, "alien") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never playing")
		}
		time.Sleep(2 * time.Millisecond)
	}

	if reply := say("2", "!сейчас", false); !strings.HasPrefix(reply, "сейчас: alien.mkv") || !strings.Contains(reply, "дальше: heat.mkv") {
		t.Fatalf("now: %q", reply)
	}
	if reply := say("3", "!votes", false); !strings.Contains(reply, "пропуск: 0/3 за") || !strings.Contains(reply, "следующий (!next N): 1) heat.mkv (0)  2) dune.mkv (0)") {
		t.Fatalf("votes: %q", reply)
	}
	if reply := say("4", "!next 2", false); reply != "" {
		t.Fatalf("next ballot: %q", reply)
	}
	if reply := say("5", "!next 9", false); !strings.Contains(reply, "нет такого варианта") {
		t.Fatalf("bad candidate: %q", reply)
	}
	if reply := say("6", "!votes", false); !strings.Contains(reply, "2) dune.mkv (1)") {
		t.Fatalf("tally: %q", reply)
	}

	for _, u := range []string{"10", "11", "12"} {
		say(u, "!skip", false)
	}
	if eng.Skips() != 1 {
		t.Fatalf("engine skips = %d, want the three ballots to skip the Item", eng.Skips())
	}
	if reply := say("13", "!skip", false); !strings.Contains(reply, "голосование закрыто") {
		t.Fatalf("after the decision: %q", reply)
	}

	if reply := say("20", "!forceskip", false); !strings.Contains(reply, "стримера") {
		t.Fatalf("a viewer: %q", reply)
	}
	say("21", "!forceskip", true)
	if eng.Skips() != 2 {
		t.Fatalf("engine skips = %d, want the moderator's skip too", eng.Skips())
	}
}
