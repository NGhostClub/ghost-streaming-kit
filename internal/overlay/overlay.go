// Package overlay renders the text drawn over the stream, as two single lines: the engine's text
// renderer shows a line break as a missing-glyph box, so each line has its own text file.
package overlay

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

const (
	maxTitle = 50
	// maxLine is what fits the frame: the engine sizes the font at a fiftieth of the width, which
	// gives room for about this many characters at any resolution.
	maxLine  = 80
	minTitle = 22
)

// NowPlaying makes the two overlay lines. The top one is what is playing: title, position and
// length, and the Item after it. The bottom one is what viewers can vote on right now or the
// result of a vote that just ended. A line that has nothing to say is empty.
func NowPlaying(s core.Status) engine.Overlay {
	return engine.Overlay{Text: top(s), Bottom: cut(strings.Join(votes(s.Votes), "  |  "))}
}

func top(s core.Status) string {
	if s.Current == nil {
		return ""
	}
	timing := clock(s.Position) + " / " + clock(s.Current.Duration)
	next := ""
	if s.Next != nil {
		next = "next: " + clip(s.Next.Title)
	}
	// what does not fit goes in this order: the next title, then the length of the playing title
	place := ""
	if s.PlaylistIndex > 0 {
		place = fmt.Sprintf(" (%d/%d)", s.PlaylistIndex, s.PlaylistLen)
	}
	for _, title := range []int{maxTitle, 36, minTitle} {
		for _, withNext := range []bool{true, false} {
			parts := []string{clipTo(s.Current.Title, title) + place, timing}
			if withNext && next != "" {
				parts = append(parts, next)
			}
			if line := strings.Join(parts, "  |  "); len([]rune(line)) <= maxLine {
				return line
			}
		}
	}
	return cut(strings.Join([]string{clipTo(s.Current.Title, minTitle) + place, timing}, "  |  "))
}

// cut shortens a line to maxLine characters.
func cut(line string) string {
	if r := []rune(line); len(r) > maxLine {
		return string(r[:maxLine-1]) + "…"
	}
	return line
}

// votes describes what viewers can vote on right now, or the result of a vote that just ended.
func votes(v core.VoteStatus) []string {
	if v.Notice != "" {
		return []string{v.Notice}
	}
	var out []string
	if k := v.Skip; k.Open {
		out = append(out, fmt.Sprintf("skip vote %d/%d for, %d against, chance %.0f%%", k.For, k.MinVotes, k.Against, k.Chance*100))
	}
	if v.Next.Open {
		out = append(out, "vote next: "+choices(v.Next))
	}
	if v.Playlist.Open {
		out = append(out, "vote playlist: "+choices(v.Playlist))
	}
	return out
}

func choices(c voting.ChoiceStatus) string {
	var parts []string
	for i, cand := range c.Candidates {
		title := []rune(strings.Join(strings.Fields(cand.Title), " "))
		if len(title) > 14 {
			title = append(title[:13], '…')
		}
		parts = append(parts, fmt.Sprintf("%d %s (%d)", i+1, string(title), cand.Votes))
	}
	return strings.Join(parts, "  ")
}

func clip(title string) string { return clipTo(title, maxTitle) }

func clipTo(title string, max int) string {
	title = strings.Join(strings.Fields(title), " ") // no stray line breaks or runs of spaces
	if utf8.RuneCountInString(title) <= max {
		return title
	}
	return string([]rune(title)[:max-1]) + "…"
}

func clock(d time.Duration) string {
	s := int(d.Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
