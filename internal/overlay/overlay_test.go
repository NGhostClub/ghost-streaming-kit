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
	// the two votes are never open together on a Channel, so each is shown on its own
	skip := core.Status{Current: cur, Position: time.Minute, Votes: core.VoteStatus{
		Skip: voting.SkipStatus{Open: true, For: 2, Against: 1, MinVotes: 3, Chance: 0.64},
	}}
	got := overlay.NowPlaying(skip)
	for _, want := range []string{"Film  |  1:00 / 1:00:00", "skip vote 2/3 for, 1 against, chance 64%"} {
		if !strings.Contains(got, want) {
			t.Errorf("overlay %q lacks %q", got, want)
		}
	}
	next := core.Status{Current: cur, Position: time.Minute, Votes: core.VoteStatus{
		Next: voting.ChoiceStatus{Open: true, Candidates: []voting.Candidate{{Title: "Alien", Votes: 4}, {Title: "A very long title indeed", Votes: 0}}},
	}}
	if got := overlay.NowPlaying(next); !strings.Contains(got, "vote next: 1 Alien (4)  2 A very long t… (0)") {
		t.Errorf("overlay %q lacks the candidates", got)
	}

	skip.Votes.Notice = "skip passed (64% chance): skipped"
	if got := overlay.NowPlaying(skip); !strings.HasSuffix(got, "skip passed (64% chance): skipped") || strings.Contains(got, "skip vote") {
		t.Errorf("a fresh result replaces the open vote: %q", got)
	}

	// a vote can be on while the Slate is up (a long playlist vote)
	slate := core.Status{Votes: core.VoteStatus{Playlist: voting.ChoiceStatus{Open: true, Candidates: []voting.Candidate{{Title: "horror", Votes: 3}, {Title: "anime", Votes: 5}}}}}
	if got := overlay.NowPlaying(slate); got != "vote playlist: 1 horror (3)  2 anime (5)" {
		t.Errorf("slate with a vote: %q", got)
	}

	long := core.Status{Current: cur, Votes: core.VoteStatus{Notice: strings.Repeat("x", 300)}}
	if got := []rune(overlay.NowPlaying(long)); len(got) != 80 {
		t.Errorf("a long line is cut to 80 runes (what fits the frame), got %d", len(got))
	}
}
func TestTheLineAlwaysFitsAndKeepsWhatMatters(t *testing.T) {
	cur := &engine.Item{Title: "The Hunger Games - Catching Fire (2013)", Duration: 2*time.Hour + 26*time.Minute}
	next := &engine.Item{Title: "The Man from U.N.C.L.E. (2015)"}
	st := core.Status{Current: cur, Position: 95 * time.Second, Next: next, Votes: core.VoteStatus{
		Skip: voting.SkipStatus{Open: true, For: 2, Against: 1, MinVotes: 3, Chance: 0.64},
	}}
	got := overlay.NowPlaying(st)
	if n := len([]rune(got)); n > 80 {
		t.Fatalf("%d characters, want at most 80: %q", n, got)
	}
	for _, want := range []string{"The Hunger Games", "1:35 / 2:26:00", "skip vote 2/3"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lost %q: the title, the position and the open vote matter more than the next title", got, want)
		}
	}
	// with room to spare nothing is dropped
	short := core.Status{Current: &engine.Item{Title: "Alien", Duration: time.Hour}, Next: &engine.Item{Title: "Heat"}}
	if got := overlay.NowPlaying(short); got != "Alien  |  0:00 / 1:00:00  |  next: Heat" {
		t.Errorf("short line = %q", got)
	}
}
