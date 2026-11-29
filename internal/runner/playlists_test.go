package runner_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/api"
	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine/fake"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/runner"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

type plRig struct {
	t     *testing.T
	pl    *runner.Playlists
	eng   *fake.Engine
	ch    *core.Channel
	items []engine.Item // the Items of the active playlist at start
}

func newPlRig(t *testing.T, configured ...string) *plRig {
	t.Helper()
	ctx := context.Background()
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
	for _, p := range []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"} {
		if err := lib.Upsert(ctx, library.Item{Path: p, Title: p, Duration: 60}); err != nil {
			t.Fatal(err)
		}
	}
	pl := &runner.Playlists{Store: st, Library: lib, Archive: "/arc", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	items, err := pl.Seed(ctx, configured)
	if err != nil {
		t.Fatal(err)
	}
	eng := fake.New()
	ch := core.New(core.Config{Playlist: items}, eng, clock.NewFake(time.Time{}))
	pl.Channel = ch
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- ch.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	return &plRig{t: t, pl: pl, eng: eng, ch: ch, items: items}
}

func titles(items []engine.Item) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Title)
	}
	return out
}

func (r *plRig) names() []string {
	list, err := r.pl.List(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, p := range list {
		n := p.Name
		if p.Active {
			n += "*"
		}
		out = append(out, n)
	}
	return out
}

func TestSeedMakesMainActiveOnlyOnce(t *testing.T) {
	r := newPlRig(t, "b.mkv", "a.mkv")
	if got := titles(r.items); !reflect.DeepEqual(got, []string{"b.mkv", "a.mkv"}) {
		t.Fatalf("seeded = %v", got)
	}
	if got := r.names(); !reflect.DeepEqual(got, []string{"main*"}) {
		t.Fatalf("playlists = %v, want main active", got)
	}
	// a later start with a different config keeps what the state database says
	again, err := r.pl.Seed(context.Background(), []string{"c.mkv"})
	if err != nil || !reflect.DeepEqual(titles(again), []string{"b.mkv", "a.mkv"}) {
		t.Fatalf("second seed = %v err %v, want the stored playlist", titles(again), err)
	}
}

func TestSeedNamesEveryMissingPath(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	lib, _ := library.Open(filepath.Join(dir, "lib.db"))
	st, _ := store.Open(filepath.Join(dir, "state.db"))
	defer lib.Close()
	defer st.Close()
	pl := &runner.Playlists{Store: st, Library: lib, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	_, err := pl.Seed(ctx, []string{"nope1.mkv", "nope2.mkv"})
	if err == nil || !strings.Contains(err.Error(), "nope1.mkv") || !strings.Contains(err.Error(), "run ingest") {
		t.Fatalf("err = %v, want the first unknown path and a hint to run ingest", err)
	}
}

func TestPutAddRemoveAndTheRunningChannelFollows(t *testing.T) {
	ctx := context.Background()
	r := newPlRig(t, "a.mkv", "b.mkv")
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: r.items[0]})
	waitFor(t, func() bool { s, _ := r.ch.Status(ctx); return s.Next != nil && s.Next.Title == "b.mkv" })

	// adding to the active playlist keeps b next
	if err := r.pl.Add(ctx, "main", []string{"c.mkv", "d.mkv"}); err != nil {
		t.Fatal(err)
	}
	got, _ := r.pl.Get(ctx, "main")
	if !reflect.DeepEqual(titles(got), []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"}) {
		t.Fatalf("main = %v", titles(got))
	}
	if s, _ := r.ch.Status(ctx); s.Next == nil || s.Next.Title != "b.mkv" {
		t.Fatalf("next = %v, want b.mkv kept", s.Next)
	}

	if err := r.pl.Remove(ctx, "main", []string{"c.mkv"}); err != nil {
		t.Fatal(err)
	}
	got, _ = r.pl.Get(ctx, "main")
	if !reflect.DeepEqual(titles(got), []string{"a.mkv", "b.mkv", "d.mkv"}) {
		t.Fatalf("after remove = %v", titles(got))
	}

	// an unknown Item fails the whole request and changes nothing
	if err := r.pl.Add(ctx, "main", []string{"d.mkv", "nope.mkv"}); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("unknown item: %v", err)
	}
	if got, _ = r.pl.Get(ctx, "main"); len(got) != 3 {
		t.Fatalf("playlist changed by a failed request: %v", titles(got))
	}
}

func TestOtherPlaylistsDoNotTouchTheChannelUntilActivated(t *testing.T) {
	ctx := context.Background()
	r := newPlRig(t, "a.mkv", "b.mkv")
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: r.items[0]})
	waitFor(t, func() bool { s, _ := r.ch.Status(ctx); return s.Next != nil })

	if err := r.pl.Put(ctx, "night", []string{"d.mkv", "c.mkv"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := r.ch.Status(ctx); s.Next.Title != "b.mkv" {
		t.Fatalf("next = %v, an inactive playlist must not change the Channel", s.Next.Title)
	}
	if err := r.pl.Activate(ctx, "night"); err != nil {
		t.Fatal(err)
	}
	if got := r.names(); !reflect.DeepEqual(got, []string{"main", "night*"}) {
		t.Fatalf("playlists = %v", got)
	}
	if s, _ := r.ch.Status(ctx); s.Next == nil || s.Next.Title != "d.mkv" {
		t.Fatalf("next = %v, want the new playlist from its top", s.Next)
	}

	if err := r.pl.Delete(ctx, "night"); !errors.Is(err, api.ErrActive) {
		t.Fatalf("deleting the active playlist: %v", err)
	}
	if err := r.pl.Delete(ctx, "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.pl.Activate(ctx, "gone"); !errors.Is(err, store.ErrNoPlaylist) {
		t.Fatalf("activate unknown: %v", err)
	}
}

func TestPlaylistNamesAreValidated(t *testing.T) {
	r := newPlRig(t)
	for _, bad := range []string{"", "a/b", "../x", " lead", strings.Repeat("x", 65)} {
		if err := r.pl.Put(context.Background(), bad, nil); !errors.Is(err, api.ErrBadName) {
			t.Errorf("name %q: %v, want ErrBadName", bad, err)
		}
	}
	if err := r.pl.Put(context.Background(), "Friday night 2", nil); err != nil {
		t.Fatalf("a normal name was refused: %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPlaylistOptionsFollowTheActivePlaylist(t *testing.T) {
	ctx := context.Background()
	r := newPlRig(t, "a.mkv")
	if err := r.pl.Put(ctx, "anime", []string{"b.mkv"}); err != nil {
		t.Fatal(err)
	}
	if err := r.pl.SetOptions(ctx, "anime", voting.Restrictions{NoSkipVote: true}); err != nil {
		t.Fatal(err)
	}
	if got, err := r.pl.ActiveRestrictions(ctx); err != nil || got != (voting.Restrictions{}) {
		t.Fatalf("main is active: restrictions = %+v err %v, want none", got, err)
	}
	if err := r.pl.Activate(ctx, "anime"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.pl.ActiveRestrictions(ctx); !got.NoSkipVote || got.NoNextVote {
		t.Fatalf("anime is active: restrictions = %+v", got)
	}
	list, _ := r.pl.List(ctx)
	for _, p := range list {
		if p.Name == "anime" && !p.Restrictions.NoSkipVote {
			t.Fatalf("list = %+v, want the restriction shown", list)
		}
	}
	if err := r.pl.SetOptions(ctx, "nope", voting.Restrictions{}); !errors.Is(err, store.ErrNoPlaylist) {
		t.Fatalf("unknown playlist: %v", err)
	}
}
