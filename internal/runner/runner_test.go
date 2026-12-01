package runner

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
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
	it := ItemFromLibrary("/mnt/archive", "", library.Item{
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
	end := 130.5
	withCredits := ItemFromLibrary("/a", "", library.Item{Path: "x.mkv", Duration: 200, Credits: []library.Segment{{Start: 100, End: &end}, {Start: 190}}})
	if len(withCredits.Credits) != 2 || withCredits.Credits[0].End != 130500*time.Millisecond || withCredits.Credits[0].OpenEnd ||
		!withCredits.Credits[1].OpenEnd || withCredits.Credits[1].End != 200*time.Second {
		t.Fatalf("credits = %+v", withCredits.Credits)
	}
	if plain := ItemFromLibrary("/a", "", library.Item{Path: "x.mkv"}); plain.BurnSubtitle || plain.GainDB != 0 {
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
			return ItemFromLibrary("/arc", "", it), err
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
}

func TestRenditionsShareAnEncodeWhenOutputsAgree(t *testing.T) {
	cfg := config.Config{
		Encode: config.Encode{VideoKbps: 5000},
		Outputs: []config.Output{
			{Name: "twitch", URL: "rtmp://t/app/k"},
			{Name: "youtube", URL: "rtmps://y/live2/k", Encode: &config.Encode{}}, // an empty override is no override
			{Name: "low", URL: "srt://h:1", Encode: &config.Encode{Width: 1280, Height: 720, VideoKbps: 3000}},
			{Name: "low2", URL: "srt://h:2", Encode: &config.Encode{Width: 1280, Height: 720, VideoKbps: 3000}},
			{Name: "tiny", URL: "srt://h:3", Encode: &config.Encode{Width: 640, Height: 360, VideoKbps: 800}},
			{Name: "same-as-main", URL: "srt://h:4", Encode: &config.Encode{VideoKbps: 5000}},
		},
	}
	canonical, extra, specs := renditions(cfg)
	if canonical.Width != 1920 || canonical.VideoKbps != 5000 {
		t.Fatalf("canonical = %+v", canonical)
	}
	if len(extra) != 2 || extra[0].Width != 1280 || extra[0].VideoKbps != 3000 || extra[0].FPS != 30 || extra[1].Width != 640 {
		t.Fatalf("extra = %+v, want the 720p and 360p renditions once each", extra)
	}
	got := map[string]int{}
	for _, s := range specs {
		got[s.Name] = s.Rendition
	}
	want := map[string]int{"twitch": 0, "youtube": 0, "low": 1, "low2": 1, "tiny": 2, "same-as-main": 0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("renditions = %v, want %v", got, want)
	}
}

func TestSingleOutputShorthandBecomesMain(t *testing.T) {
	_, extra, specs := renditions(config.Config{Output: "/o.ts"})
	if len(extra) != 0 || len(specs) != 1 || specs[0].Name != "main" || specs[0].URL != "/o.ts" || specs[0].Rendition != 0 {
		t.Fatalf("extra=%v specs=%+v", extra, specs)
	}
}

func TestItemTitleGetsTheEpisodeCodeFromTheFileName(t *testing.T) {
	for _, c := range []struct{ path, title, want string }{
		{"Shows/TBBT/Season 01/TBBT S01E05.m4v", "The Hamburger Postulate", "S01E05 - The Hamburger Postulate"},
		{"Shows/TBBT/TBBT s2e10.mkv", "Title", "S02E10 - Title"},
		{"Shows/TBBT/TBBT S01E02.m4v", "TBBT S01E02", "TBBT S01E02"},
		{"Movies/Clue (1985)/Clue (1985).avi", "Clue", "Clue"},
		{"Shows/Dir S01E01/movie.mkv", "Name", "Name"},
	} {
		got := ItemFromLibrary("/arc", "", library.Item{Path: c.path, Title: c.title}).Title
		if got != c.want {
			t.Errorf("%s: title %q, want %q", c.path, got, c.want)
		}
	}
}

func TestItemFromLibraryPicksAudioByLanguage(t *testing.T) {
	it := library.Item{Path: "x.mkv", Audio: []library.AudioTrack{{Index: 0, Language: "eng"}, {Index: 1, Language: "rus"}}}
	if got := ItemFromLibrary("/a", "rus", it).AudioTrack; got != 1 {
		t.Errorf("rus: track %d, want 1", got)
	}
	if got := ItemFromLibrary("/a", "fra", it).AudioTrack; got != 0 {
		t.Errorf("no such language: track %d, want 0", got)
	}
	if got := ItemFromLibrary("/a", "", it).AudioTrack; got != 0 {
		t.Errorf("no preference: track %d, want 0", got)
	}
}
