package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

func TestPlaylists(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetPlaylist(ctx, "nope"); !errors.Is(err, store.ErrNoPlaylist) {
		t.Fatalf("unknown playlist: %v", err)
	}
	if err := s.PutPlaylist(ctx, "evening", []string{"a", "b", "a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPlaylist(ctx, "empty", nil); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = store.Open(path) // survives a reopen
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetPlaylist(ctx, "evening")
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b", "a"}) {
		t.Fatalf("evening = %v err %v, want order kept and repeats allowed", got, err)
	}
	if got, err := s.GetPlaylist(ctx, "empty"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty = %#v err %v, want an empty, existing playlist", got, err)
	}

	if err := s.PutPlaylist(ctx, "evening", []string{"c"}); err != nil { // replaces, does not append
		t.Fatal(err)
	}
	if got, _ := s.GetPlaylist(ctx, "evening"); !reflect.DeepEqual(got, []string{"c"}) {
		t.Fatalf("after replace = %v", got)
	}

	list, err := s.ListPlaylists(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "empty" || list[0].Items != 0 || list[1].Name != "evening" || list[1].Items != 1 {
		t.Fatalf("list = %+v err %v", list, err)
	}

	if err := s.DeletePlaylist(ctx, "evening"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePlaylist(ctx, "evening"); !errors.Is(err, store.ErrNoPlaylist) {
		t.Fatalf("second delete: %v", err)
	}
	if err := s.PutPlaylist(ctx, "evening", nil); err != nil { // the old items must not come back
		t.Fatal(err)
	}
	if got, _ := s.GetPlaylist(ctx, "evening"); len(got) != 0 {
		t.Fatalf("deleted playlist kept items: %v", got)
	}
}

func TestPlaylistOptionsSurviveReplacingTheItems(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, _ := store.Open(path)
	s.PutPlaylist(ctx, "anime", []string{"a"})
	if got, err := s.PlaylistOptions(ctx, "anime"); err != nil || len(got) != 0 {
		t.Fatalf("fresh options = %q err %v", got, err)
	}
	if err := s.SetPlaylistOptions(ctx, "anime", []byte(`{"no_skip_vote":true}`)); err != nil {
		t.Fatal(err)
	}
	s.PutPlaylist(ctx, "anime", []string{"a", "b"}) // editing the items must not reset the options
	s.Close()

	s, _ = store.Open(path)
	defer s.Close()
	if got, _ := s.PlaylistOptions(ctx, "anime"); string(got) != `{"no_skip_vote":true}` {
		t.Fatalf("options = %q", got)
	}
	list, _ := s.ListPlaylists(ctx)
	if len(list) != 1 || string(list[0].Options) != `{"no_skip_vote":true}` {
		t.Fatalf("list = %+v", list)
	}
	if err := s.SetPlaylistOptions(ctx, "nope", []byte(`{}`)); !errors.Is(err, store.ErrNoPlaylist) {
		t.Fatalf("unknown playlist: %v", err)
	}
	if _, err := s.PlaylistOptions(ctx, "nope"); !errors.Is(err, store.ErrNoPlaylist) {
		t.Fatalf("unknown playlist: %v", err)
	}
}
