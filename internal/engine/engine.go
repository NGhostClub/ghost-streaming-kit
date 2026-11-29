// Package engine is the Playout Engine port. Queue and voting logic live above it, in core;
// implementations (ffmpeg, fakes) live in subpackages.
package engine

import (
	"context"
	"time"
)

// Segment is a stretch of an Item, counted in the file; OpenEnd means "to the end of the Item".
type Segment struct {
	Start, End time.Duration
	OpenEnd    bool
}

// Item is one playable entry handed to the engine.
type Item struct {
	ID         string
	Path       string // absolute path of the file
	Title      string
	Duration   time.Duration // full length of the file
	AudioTrack int
	Offset     time.Duration // start position inside the file
	GainDB     float64       // fixed loudness gain
	// BurnSubtitle burns the embedded subtitle stream SubtitleIndex into the picture (forced subs).
	BurnSubtitle  bool
	SubtitleIndex int
	// Credits are the credits segments, for Credits Skip and for when the next-vote closes.
	Credits []Segment
}

// Overlay is the data the engine renders over the stream: a line in the top left corner (what is
// playing) and one in the bottom left corner (votes and results). An empty line shows nothing.
type Overlay struct {
	Text   string
	Bottom string
}

type Status struct {
	Current  *Item
	Position time.Duration
}

type EventKind int

const (
	ItemStarted EventKind = iota + 1
	ItemEnded
	// ItemFailed means the item could not be played; the engine carries on exactly as after ItemEnded.
	ItemFailed
)

type Event struct {
	Kind EventKind
	Item Item
	Err  error // set for ItemFailed
}

// Engine plays one Item at a time. When the current Item ends it starts the Item given to
// Enqueue, or shows the Slate and keeps running if there is none, without a round trip to the
// caller (this is what keeps the stream gapless).
type Engine interface {
	// Load starts the Item at once, replacing whatever is playing.
	Load(ctx context.Context, it Item) error
	// Skip ends the current Item as if it had finished.
	Skip(ctx context.Context) error
	// Enqueue sets the Item to play after the current one, replacing any pending Item.
	Enqueue(ctx context.Context, it Item) error
	SetOverlay(ctx context.Context, o Overlay) error
	Status() Status
	// Events delivers ItemStarted, ItemEnded and ItemFailed in order.
	Events() <-chan Event
}
