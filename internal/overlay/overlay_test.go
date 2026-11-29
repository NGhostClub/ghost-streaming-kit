package overlay_test

import (
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/overlay"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

func TestNowPlaying(t *testing.T) {
	cur := &engine.Item{Title: "Friends S01E01", Duration: 22*time.Minute + 5*time.Second}
	for _, tc := range []struct {
		name string
		st   core.Status
		want string
	}{
		{"slate", core.Status{}, ""},
		{"playing", core.Status{Current: cur, Position: 95 * time.Second}, "Friends S01E01  |  1:35 / 22:05"},
		{"with next", core.Status{Current: cur, Position: time.Second, Next: &engine.Item{Title: "Alien"}},
			"Friends S01E01  |  0:01 / 22:05  |  next: Alien"},
		{"over an hour", core.Status{Current: &engine.Item{Title: "Film", Duration: 2*time.Hour + 3*time.Minute}, Position: 3725 * time.Second},
			"Film  |  1:02:05 / 2:03:00"},
	} {
		if got := overlay.NowPlaying(tc.st); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLongAndMessyTitlesAreCleaned(t *testing.T) {
	long := strings.Repeat("ж", 80)
	got := overlay.NowPlaying(core.Status{Current: &engine.Item{Title: long, Duration: time.Minute}})
	if title, _, _ := strings.Cut(got, "  |  "); len([]rune(title)) != 50 || !strings.HasSuffix(title, "…") {
		t.Fatalf("title = %q, want 50 runes ending in an ellipsis", title)
	}
	got = overlay.NowPlaying(core.Status{Current: &engine.Item{Title: "two\nlines\t here", Duration: time.Minute}})
	if strings.ContainsAny(got, "\n\t") || !strings.HasPrefix(got, "two lines here") {
		t.Fatalf("got %q, want whitespace collapsed into single spaces", got)
	}
}

func TestVotesAppearInTheOverlay(t *testing.T) {
	cur := &engine.Item{Title: "Film", Duration: time.Hour}
	open := core.Status{Current: cur, Position: time.Minute, Votes: core.VoteStatus{
		Skip: voting.SkipStatus{Open: true, For: 2, Against: 1, MinVotes: 3, Chance: 0.64},
		Next: voting.ChoiceStatus{Open: true, Candidates: []voting.Candidate{{Title: "Alien", Votes: 4}, {Title: "A very long title indeed", Votes: 0}}},
	}}
	got := overlay.NowPlaying(open)
	for _, want := range []string{"Film  |  1:00 / 1:00:00", "skip vote 2/3 for, 1 against, chance 64%", "vote next: 1 Alien (4)  2 A very long t… (0)"} {
		if !strings.Contains(got, want) {
			t.Errorf("overlay %q lacks %q", got, want)
		}
	}

	open.Votes.Notice = "skip passed (64% chance): skipped"
	if got := overlay.NowPlaying(open); !strings.HasSuffix(got, "skip passed (64% chance): skipped") || strings.Contains(got, "vote next") {
		t.Errorf("a fresh result replaces the open votes: %q", got)
	}

	// a vote can be on while the Slate is up (a long playlist vote)
	slate := core.Status{Votes: core.VoteStatus{Playlist: voting.ChoiceStatus{Open: true, Candidates: []voting.Candidate{{Title: "horror", Votes: 3}, {Title: "anime", Votes: 5}}}}}
	if got := overlay.NowPlaying(slate); got != "vote playlist: 1 horror (3)  2 anime (5)" {
		t.Errorf("slate with a vote: %q", got)
	}

	long := core.Status{Current: cur, Votes: core.VoteStatus{Notice: strings.Repeat("x", 300)}}
	if got := []rune(overlay.NowPlaying(long)); len(got) != 120 {
		t.Errorf("a long line is cut to 120 runes, got %d", len(got))
	}
}
