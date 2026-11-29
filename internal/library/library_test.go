package library_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
)

func open(t *testing.T) *library.Library {
	t.Helper()
	lib, err := library.Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	return lib
}

func sample() library.Item {
	end := 1200.5
	return library.Item{
		Path: "films/a.mkv", Size: 100, ModTime: 1700000000, Title: "A", Duration: 1300.25,
		Container: "matroska", VideoCodec: "h264", Width: 1920, Height: 1080, FPS: 23.976,
		Audio:     []library.AudioTrack{{Index: 0, Codec: "aac", Channels: 6, Language: "eng"}},
		Subtitles: []library.Subtitle{{Index: 0, Codec: "subrip", Forced: true}},
		Flags:     []string{library.FlagLegacy, library.FlagVFR},
		Credits:   []library.Segment{{Start: 1100, End: &end}, {Start: 1250}},
	}
}

func TestUpsertRoundTrip(t *testing.T) {
	lib, ctx := open(t), context.Background()
	in := sample()
	if err := lib.Upsert(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := lib.ByPath(ctx, in.Path)
	if err != nil {
		t.Fatal(err)
	}
	in.ID = library.ItemID(in.Path)
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, in)
	}
}

func TestReUpsertKeepsCreditsAndKeepsGainOnlyWhileTheFileIsUnchanged(t *testing.T) {
	lib, ctx := open(t), context.Background()
	it := sample()
	it.Credits = nil
	if err := lib.Upsert(ctx, it); err != nil {
		t.Fatal(err)
	}
	id := library.ItemID(it.Path)
	if err := lib.SetCredits(ctx, id, []library.Segment{{Start: 99}}); err != nil {
		t.Fatal(err)
	}
	if err := lib.SetGain(ctx, id, -3.5); err != nil {
		t.Fatal(err)
	}

	it.Width = 3840 // re-probed, same file on disk
	if err := lib.Upsert(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, _ := lib.Get(ctx, id)
	if got.Width != 3840 || got.GainDB == nil || *got.GainDB != -3.5 || len(got.Credits) != 1 {
		t.Fatalf("unchanged file: %+v gain=%v", got, got.GainDB)
	}

	it.Size = 200 // the file changed on disk
	if err := lib.Upsert(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, _ = lib.Get(ctx, id)
	if got.Size != 200 || got.GainDB != nil {
		t.Fatalf("changed file: size=%d gain=%v, want gain cleared", got.Size, got.GainDB)
	}
	if len(got.Credits) != 1 || got.Credits[0].Start != 99 {
		t.Fatalf("credits lost: %+v", got.Credits)
	}
}

func TestNotFound(t *testing.T) {
	lib, ctx := open(t), context.Background()
	if _, err := lib.Get(ctx, "nope"); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}
	if err := lib.SetCredits(ctx, "nope", nil); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("SetCredits = %v, want ErrNotFound", err)
	}
}

func TestAllSortedByPath(t *testing.T) {
	lib, ctx := open(t), context.Background()
	for _, p := range []string{"b.mkv", "a.mkv", "c/d.mkv"} {
		it := sample()
		it.Path = p
		if err := lib.Upsert(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	all, err := lib.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range all {
		got = append(got, it.Path)
	}
	if want := []string{"a.mkv", "b.mkv", "c/d.mkv"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestSearchByTextFlagAndPage(t *testing.T) {
	lib, ctx := open(t), context.Background()
	for _, c := range []struct {
		path, title string
		flags       []string
	}{
		{"tv/Friends/S01E01.mkv", "Friends S01E01", nil},
		{"tv/Friends/S01E02.mkv", "Friends S01E02", []string{library.FlagLegacy}},
		{"films/Alien.mkv", "Alien", []string{library.FlagHDR, library.FlagVFR}},
		{"films/100%_sure.mkv", "100%_sure", nil},
	} {
		it := sample()
		it.Path, it.Title, it.Flags = c.path, c.title, c.flags
		if err := lib.Upsert(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	paths := func(q library.Query) (got []string, total int) {
		items, total, err := lib.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			got = append(got, it.Path)
		}
		return got, total
	}

	if got, total := paths(library.Query{Text: "FRIENDS"}); total != 2 || len(got) != 2 {
		t.Fatalf("text search = %v (%d), want both Friends episodes", got, total)
	}
	if got, _ := paths(library.Query{Flag: library.FlagHDR}); len(got) != 1 || got[0] != "films/Alien.mkv" {
		t.Fatalf("flag hdr = %v", got)
	}
	if got, _ := paths(library.Query{Flag: "legacy", Text: "s01e02"}); len(got) != 1 {
		t.Fatalf("flag + text = %v", got)
	}
	if got, _ := paths(library.Query{Flag: "leg"}); len(got) != 0 {
		t.Fatalf("a flag matches whole words only, got %v", got)
	}
	if got, _ := paths(library.Query{Text: "100%_"}); len(got) != 1 {
		t.Fatalf("LIKE wildcards in the text must be literal, got %v", got)
	}
	if got, total := paths(library.Query{Limit: 2, Offset: 1}); total != 4 || len(got) != 2 || got[0] != "films/Alien.mkv" {
		t.Fatalf("page = %v of %d, want 2 items from the second", got, total)
	}
}
