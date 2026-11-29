package runner

import (
	"context"
	"log/slog"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

const checkpointKey = "checkpoint"

// saved holds Item ids, not paths, so a checkpoint survives the archive being moved.
type saved struct {
	Current     string   `json:"current,omitempty"`
	OffsetMS    int64    `json:"offset_ms"`
	PlaylistPos int      `json:"playlist_pos"`
	Queue       []string `json:"queue"`
	// Playlist is set once the Playlist was changed at runtime; nil keeps the configured one.
	Playlist *[]string `json:"playlist,omitempty"`
}

type checkpoints struct {
	store   *store.Store
	resolve func(ctx context.Context, id string) (engine.Item, error)
	log     *slog.Logger
}

var _ core.Checkpointer = (*checkpoints)(nil)

func (c *checkpoints) Save(ctx context.Context, cp core.Checkpoint) error {
	s := saved{OffsetMS: cp.Offset.Milliseconds(), PlaylistPos: cp.PlaylistPos, Queue: []string{}}
	if cp.Current != nil {
		s.Current = cp.Current.ID
	}
	for _, it := range cp.Queue {
		s.Queue = append(s.Queue, it.ID)
	}
	if cp.Playlist != nil {
		ids := make([]string, 0, len(cp.Playlist))
		for _, it := range cp.Playlist {
			ids = append(ids, it.ID)
		}
		s.Playlist = &ids
	}
	return c.store.Put(ctx, checkpointKey, s)
}

func (c *checkpoints) Load(ctx context.Context) (core.Checkpoint, bool, error) {
	var s saved
	ok, err := c.store.Get(ctx, checkpointKey, &s)
	if err != nil || !ok {
		return core.Checkpoint{}, false, err
	}
	cp := core.Checkpoint{Offset: time.Duration(s.OffsetMS) * time.Millisecond, PlaylistPos: s.PlaylistPos}
	if s.Current != "" {
		if it, err := c.resolve(ctx, s.Current); err != nil {
			c.log.Warn("checkpoint item is gone from the Library", "item", s.Current, "err", err)
			cp.Offset = 0
		} else {
			cp.Current = &it
		}
	}
	for _, id := range s.Queue {
		if it, err := c.resolve(ctx, id); err != nil {
			c.log.Warn("queued item is gone from the Library", "item", id, "err", err)
		} else {
			cp.Queue = append(cp.Queue, it)
		}
	}
	if s.Playlist != nil {
		cp.Playlist = []engine.Item{}
		for _, id := range *s.Playlist {
			if it, err := c.resolve(ctx, id); err != nil {
				c.log.Warn("playlist item is gone from the Library", "item", id, "err", err)
			} else {
				cp.Playlist = append(cp.Playlist, it)
			}
		}
	}
	return cp, true, nil
}
