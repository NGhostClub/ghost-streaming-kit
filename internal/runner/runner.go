// Package runner wires one Channel together: Library, state store, ffmpeg engine and core.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/config"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine/ffmpeg"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

// textSubtitles are the codecs the ffmpeg subtitles filter can burn in.
var textSubtitles = map[string]bool{"subrip": true, "ass": true, "ssa": true, "mov_text": true, "webvtt": true}

// ItemFromLibrary turns a Library row into what the engine plays: the first audio track, the
// loudness gain, and the first embedded forced subtitle burnt in (text subtitles only).
func ItemFromLibrary(archive string, it library.Item) engine.Item {
	out := engine.Item{
		ID:       it.ID,
		Path:     filepath.Join(archive, filepath.FromSlash(it.Path)),
		Title:    it.Title,
		Duration: time.Duration(it.Duration * float64(time.Second)),
	}
	if it.GainDB != nil {
		out.GainDB = *it.GainDB
	}
	for _, s := range it.Subtitles {
		if s.Forced && textSubtitles[s.Codec] {
			out.BurnSubtitle, out.SubtitleIndex = true, s.Index
			break
		}
	}
	return out
}

// resolvePlaylist maps Library paths to Items; it names every path that is not in the Library.
func resolvePlaylist(ctx context.Context, lib *library.Library, archive string, paths []string) ([]engine.Item, error) {
	var items []engine.Item
	var missing []string
	for _, p := range paths {
		it, err := lib.ByPath(ctx, p)
		if errors.Is(err, library.ErrNotFound) {
			missing = append(missing, p)
			continue
		}
		if err != nil {
			return nil, err
		}
		items = append(items, ItemFromLibrary(archive, it))
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("not in the Library (run ingest): %s", strings.Join(missing, ", "))
	}
	return items, nil
}

func encodeFrom(c config.Encode) ffmpeg.Encode {
	e := ffmpeg.DefaultEncode()
	for _, f := range []struct {
		from int
		to   *int
	}{{c.Width, &e.Width}, {c.Height, &e.Height}, {c.FPS, &e.FPS}, {c.VideoKbps, &e.VideoKbps},
		{c.AudioKbps, &e.AudioKbps}, {c.SampleRate, &e.SampleRate}} {
		if f.from != 0 {
			*f.to = f.from
		}
	}
	if c.Preset != "" {
		e.Preset = c.Preset
	}
	return e
}

// Run plays the Channel until ctx is cancelled (a clean stop, returns nil) or the encoder dies
// (returns the error so the supervisor restarts the process; the checkpoint resumes playback).
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	lib, err := library.Open(cfg.Library)
	if err != nil {
		return fmt.Errorf("library: %w", err)
	}
	defer lib.Close()
	st, err := store.Open(cfg.State)
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	defer st.Close()

	playlist, err := resolvePlaylist(ctx, lib, cfg.Archive, cfg.Playlist)
	if err != nil {
		return err
	}
	resolve := func(ctx context.Context, id string) (engine.Item, error) {
		it, err := lib.Get(ctx, id)
		if err != nil {
			return engine.Item{}, err
		}
		return ItemFromLibrary(cfg.Archive, it), nil
	}

	eng, err := ffmpeg.New(ffmpeg.Config{
		Encode: encodeFrom(cfg.Encode), Output: cfg.Output, WorkDir: cfg.WorkDir, Logger: log,
	})
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if err := eng.Start(runCtx); err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	go func() {
		if err := eng.Wait(); runCtx.Err() == nil {
			cancel(fmt.Errorf("encoder exited: %w", err))
		}
	}()

	ch := core.New(core.Config{
		Playlist:        playlist,
		Checkpoint:      &checkpoints{store: st, resolve: resolve, log: log},
		CheckpointEvery: cfg.CheckpointEvery,
		Logger:          log,
	}, eng, clock.Real{})
	runErr := ch.Run(runCtx)
	closeErr := eng.Close()

	if cause := context.Cause(runCtx); ctx.Err() == nil && cause != nil {
		runErr = errors.Join(runErr, cause)
	}
	return errors.Join(runErr, closeErr)
}
