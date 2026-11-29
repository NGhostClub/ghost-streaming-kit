// Package overlay renders the text drawn over the stream. One line only: the engine's text
// renderer shows a line break as a missing-glyph box.
package overlay

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

const (
	maxTitle = 50
	maxLine  = 120
)

// NowPlaying shows the current Item with its position and length, and the one after it, then
// whatever is being voted on. It is empty while the Slate is up and nothing is going on.
func NowPlaying(s core.Status) string {
	var parts []string
	if s.Current != nil {
		parts = append(parts, clip(s.Current.Title), clock(s.Position)+" / "+clock(s.Current.Duration))
		if s.Next != nil {
			parts = append(parts, "next: "+clip(s.Next.Title))
		}
	}
	parts = append(parts, votes(s.Votes)...)
	line := strings.Join(parts, "  |  ")
	if r := []rune(line); len(r) > maxLine {
		line = string(r[:maxLine-1]) + "…"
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

func clip(title string) string {
	title = strings.Join(strings.Fields(title), " ") // no stray line breaks or runs of spaces
	if utf8.RuneCountInString(title) <= maxTitle {
		return title
	}
	return string([]rune(title)[:maxTitle-1]) + "…"
}

func clock(d time.Duration) string {
	s := int(d.Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
