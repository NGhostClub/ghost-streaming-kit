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
	// maxLine is what fits the frame: the engine sizes the font at a fiftieth of the width, which
	// gives room for about this many characters at any resolution.
	maxLine  = 80
	minTitle = 22
)

// NowPlaying shows the current Item with its position and length, and the one after it, then
// whatever is being voted on. It is empty while the Slate is up and nothing is going on.
func NowPlaying(s core.Status) string {
	extra := strings.Join(votes(s.Votes), "  |  ")
	if s.Current == nil {
		return fit(nil, extra)
	}
	timing := clock(s.Position) + " / " + clock(s.Current.Duration)
	next := ""
	if s.Next != nil {
		next = "next: " + clip(s.Next.Title)
	}
	// what does not fit goes in this order: the next title, then the length of the playing title
	for _, title := range []int{maxTitle, 36, minTitle} {
		parts := []string{clipTo(s.Current.Title, title), timing}
		if next != "" {
			parts = append(parts, next)
		}
		if line := fit(parts, extra); len([]rune(line)) <= maxLine && !strings.HasSuffix(line, "…") {
			return line
		}
		if next != "" { // try again without the next title before shortening the playing one
			if line := fit([]string{clipTo(s.Current.Title, title), timing}, extra); len([]rune(line)) <= maxLine && !strings.HasSuffix(line, "…") {
				return line
			}
		}
	}
	return fit([]string{clipTo(s.Current.Title, minTitle), timing}, extra)
}

// fit joins the parts and the votes text and cuts the result to maxLine.
func fit(parts []string, extra string) string {
	if extra != "" {
		parts = append(parts, extra)
	}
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
