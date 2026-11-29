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
	clk := clock.NewFake(time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC))
	ch := core.New(core.Config{Playlist: items, Voting: &core.VotingConfig{Settings: set, Rand: func() float64 { return 0 }}}, eng, clk)
	plays.Channel = ch
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- ch.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })

	srv := httptest.NewServer(api.New(api.Options{Channel: ch, Library: lib, Catalog: lib, Playlists: plays, Tokens: st}).Handler(api.LocalSocket()))
	defer srv.Close()
	now := time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)
	b := bot.New(bot.Config{Platform: "goodgame", Now: func() time.Time { return now }}, &bot.API{Base: srv.URL, Token: "x"}, &fakeChat{})
	say := func(user, text string, role string) string {
		now = now.Add(time.Minute)
		m := msg(user, text)
		m.Moderator, m.Streamer = role == "mod", role == "streamer"
		return b.Handle(ctx, m)
	}
	api := &bot.API{Base: srv.URL, Token: "x"}
	waitPlaying := func(title string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			if line, _ := api.NowLine(ctx); strings.Contains(line, "сейчас: "+title) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("never playing %s", title)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	start := func(it engine.Item) {
		it.Duration = 2000 * time.Second
		eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: it})
		waitPlaying(it.Title)
	}

	if reply := say("1", "!skip", ""); !strings.Contains(reply, "закрыто") {
		t.Fatalf("nothing playing yet: %q, want the vote reported closed", reply)
	}
	start(items[0])
	if reply := say("2", "!сейчас", ""); !strings.HasPrefix(reply, "сейчас: alien.mkv") || !strings.Contains(reply, "дальше: heat.mkv") {
		t.Fatalf("now: %q", reply)
	}

	// at the start only the skip vote is open; the choice of the next film comes later
	reply := say("3", "!votes", "")
	if !strings.Contains(reply, "пропуск: 0/3 за") || strings.Contains(reply, "следующий") {
		t.Fatalf("votes at the start: %q", reply)
	}
	for _, u := range []string{"10", "11", "12"} {
		say(u, "!skip", "")
	}
	if eng.Skips() != 1 {
		t.Fatalf("engine skips = %d, want the three ballots to skip the Item", eng.Skips())
	}
	if reply := say("13", "!skip", ""); !strings.Contains(reply, "голосование закрыто") {
		t.Fatalf("after the decision: %q", reply)
	}

	// the next Item: after its skip window the choice of the next film opens
	eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: items[0]})
	start(items[1])
	clk.Advance(23 * time.Minute) // opens ten minutes before it closes, 30 s before the end
	deadline := time.Now().Add(2 * time.Second)
	for {
		if reply := say("14", "!votes", ""); strings.Contains(reply, "следующий (!vote N): 1) dune.mkv (0)  2) alien.mkv (0)") {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the next vote never opened: %q", reply)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if reply := say("4", "!vote 2", ""); reply != "" {
		t.Fatalf("a ballot: %q", reply)
	}
	if reply := say("5", "!vote 9", ""); !strings.Contains(reply, "нет такого варианта") {
		t.Fatalf("bad candidate: %q", reply)
	}
	if reply := say("6", "!votes", ""); !strings.Contains(reply, "2) alien.mkv (1)") {
		t.Fatalf("tally: %q", reply)
	}

	if reply := say("20", "!forceskip", ""); !strings.Contains(reply, "стримера") {
		t.Fatalf("a viewer: %q", reply)
	}
	say("21", "!forceskip", "mod")
	if eng.Skips() != 2 {
		t.Fatalf("engine skips = %d, want the moderator's skip too", eng.Skips())
	}

	// the streamer can switch the votes off from the chat; a moderator cannot
	if reply := say("21", "!голосования выкл", "mod"); !strings.Contains(reply, "только стример") {
		t.Fatalf("moderator switching: %q", reply)
	}
	if reply := say("9", "!голосования выкл пропуск", "streamer"); !strings.Contains(reply, "пропуск выкл, следующий фильм вкл") {
		t.Fatalf("streamer switching: %q", reply)
	}
}
