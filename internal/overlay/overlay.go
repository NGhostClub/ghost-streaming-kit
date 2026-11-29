// Package overlay renders the text drawn over the stream. One line only: the engine's text
// renderer shows a line break as a missing-glyph box.
package overlay

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
)

const maxTitle = 50

// NowPlaying shows the current Item with its position and length, and the one after it.
// It is empty while the Slate is up.
func NowPlaying(s core.Status) string {
	if s.Current == nil {
		return ""
	}
	parts := []string{
		clip(s.Current.Title),
		clock(s.Position) + " / " + clock(s.Current.Duration),
	}
	if s.Next != nil {
		parts = append(parts, "next: "+clip(s.Next.Title))
	}
	return strings.Join(parts, "  |  ")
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
