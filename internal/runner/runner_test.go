package runner

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/config"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

func TestItemFromLibrary(t *testing.T) {
	gain := -3.5
	it := ItemFromLibrary("/mnt/archive", library.Item{
		ID: "abc", Path: "films/a.mkv", Title: "A", Duration: 1300.5, GainDB: &gain,
		Subtitles: []library.Subtitle{
			{Index: 0, Codec: "hdmv_pgs_subtitle", Forced: true}, // image subtitles cannot be burnt by the text filter
			{Index: 1, Codec: "subrip", Forced: false},
			{Index: 2, Codec: "subrip", Forced: true},
		},
	})
	if it.Path != "/mnt/archive/films/a.mkv" || it.Duration != 1300500*time.Millisecond || it.GainDB != -3.5 {
		t.Fatalf("item = %+v", it)
	}
	if !it.BurnSubtitle || it.SubtitleIndex != 2 {
		t.Fatalf("burn = %v index %d, want the forced text subtitle 2", it.BurnSubtitle, it.SubtitleIndex)
	}
	if plain := ItemFromLibrary("/a", library.Item{Path: "x.mkv"}); plain.BurnSubtitle || plain.GainDB != 0 {
		t.Fatalf("plain = %+v", plain)
	}
}

func TestEncodeFromKeepsDefaultsForZeroFields(t *testing.T) {
	e := encodeFrom(config.Encode{Width: 1280, Height: 720, VideoKbps: 3000})
	if e.Width != 1280 || e.Height != 720 || e.VideoKbps != 3000 || e.FPS != 30 || e.Preset != "p4" || e.SampleRate != 48000 {
		t.Fatalf("encode = %+v", e)
	}
}

func openLib(t *testing.T) *library.Library {
	t.Helper()
	lib, err := library.Open(filepath.Join(t.TempDir(), "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	return lib
}

func TestResolvePlaylistNamesEveryMissingPath(t *testing.T) {
	lib, ctx := openLib(t), context.Background()
	if err := lib.Upsert(ctx, library.Item{Path: "a.mkv", Title: "a", Duration: 10}); err != nil {
		t.Fatal(err)
	}
	items, err := resolvePlaylist(ctx, lib, "/arc", []string{"a.mkv"})
	if err != nil || len(items) != 1 || items[0].Path != "/arc/a.mkv" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	_, err = resolvePlaylist(ctx, lib, "/arc", []string{"a.mkv", "nope1.mkv", "nope2.mkv"})
	if err == nil || !strings.Contains(err.Error(), "nope1.mkv, nope2.mkv") {
		t.Fatalf("err = %v, want both missing paths named", err)
	}
}

func TestCheckpointsRoundTripAndDropItemsGoneFromTheLibrary(t *testing.T) {
	lib, ctx := openLib(t), context.Background()
	for _, p := range []string{"a.mkv", "b.mkv"} {
		if err := lib.Upsert(ctx, library.Item{Path: p, Title: p, Duration: 10}); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cps := &checkpoints{store: st, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		resolve: func(ctx context.Context, id string) (engine.Item, error) {
			it, err := lib.Get(ctx, id)
			return ItemFromLibrary("/arc", it), err
		}}

	if _, ok, err := cps.Load(ctx); ok || err != nil {
		t.Fatalf("empty store: ok=%v err=%v", ok, err)
	}
	a, b := library.ItemID("a.mkv"), library.ItemID("b.mkv")
	if err := cps.Save(ctx, core.Checkpoint{
		Current: &engine.Item{ID: a}, Offset: 95500 * time.Millisecond, PlaylistPos: 3,
		Queue: []engine.Item{{ID: b}, {ID: "gone"}},
	}); err != nil {
		t.Fatal(err)
	}
	cp, ok, err := cps.Load(ctx)
	if !ok || err != nil {
		t.Fatalf("load: ok=%v err=%v", ok, err)
	}
	if cp.Current == nil || cp.Current.Path != "/arc/a.mkv" || cp.Offset != 95500*time.Millisecond || cp.PlaylistPos != 3 {
		t.Fatalf("checkpoint = %+v", cp)
	}
	if len(cp.Queue) != 1 || cp.Queue[0].Path != "/arc/b.mkv" {
		t.Fatalf("queue = %+v, want only b (the other id is gone)", cp.Queue)
	}
	if cp.Playlist != nil {
		t.Fatalf("playlist = %+v, want nil (never changed at runtime)", cp.Playlist)
	}

	// a Playlist changed at runtime is saved whole, ids that vanished are dropped
	if err := cps.Save(ctx, core.Checkpoint{Playlist: []engine.Item{{ID: b}, {ID: "gone"}, {ID: a}}}); err != nil {
		t.Fatal(err)
	}
	cp, _, _ = cps.Load(ctx)
	if len(cp.Playlist) != 2 || cp.Playlist[0].Path != "/arc/b.mkv" || cp.Playlist[1].Path != "/arc/a.mkv" {
		t.Fatalf("playlist = %+v, want b then a", cp.Playlist)
	}
	if err := cps.Save(ctx, core.Checkpoint{Playlist: []engine.Item{}}); err != nil {
		t.Fatal(err)
	}
	if cp, _, _ = cps.Load(ctx); cp.Playlist == nil || len(cp.Playlist) != 0 {
		t.Fatalf("an emptied playlist must stay empty (not fall back to the config): %+v", cp.Playlist)
	}
}
