package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

func TestViewersArePerPlatformAndCountVotes(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, v := range [][2]string{{"twitch", "42"}, {"twitch", "42"}, {"discord", "42"}, {"twitch", "7"}, {"twitch", "42"}} {
		if err := s.RecordVote(ctx, v[0], v[1]); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.Viewers(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("viewers = %+v err %v, want twitch 42, discord 42 and twitch 7 as three Viewers", list, err)
	}
	if list[0].Platform != "twitch" || list[0].ID != "42" || list[0].Votes != 3 {
		t.Fatalf("top viewer = %+v, want twitch 42 with 3 votes", list[0])
	}
	if list[0].FirstSeen.After(list[0].LastSeen) {
		t.Fatal("first seen is after last seen")
	}
}
