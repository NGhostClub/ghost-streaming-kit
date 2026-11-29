package overlay_test

import (
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/overlay"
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
