// Package runner wires one Channel together: Library, state store, ffmpeg engine and core.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/api"
	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/config"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine/ffmpeg"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/outputs"
	"github.com/NGhostClub/ghost-streaming-kit/internal/overlay"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// textSubtitles are the codecs the ffmpeg subtitles filter can burn in.
var textSubtitles = map[string]bool{"subrip": true, "ass": true, "ssa": true, "mov_text": true, "webvtt": true}

// ItemFromLibrary turns a Library row into what the engine plays: the first audio track, the
// loudness gain, and the first embedded forced subtitle burnt in (text subtitles only).
func ItemFromLibrary(archive, audioLang string, it library.Item) engine.Item {
	out := engine.Item{
		ID:       it.ID,
		Path:     filepath.Join(archive, filepath.FromSlash(it.Path)),
		Title:    displayTitle(it.Path, it.Title),
		Duration: seconds(it.Duration),
	}
	if it.GainDB != nil {
		out.GainDB = *it.GainDB
	}
	for _, a := range it.Audio {
		if audioLang != "" && a.Language == audioLang {
			out.AudioTrack = a.Index
			break
		}
	}
	for _, c := range it.Credits {
		seg := engine.Segment{Start: seconds(c.Start), OpenEnd: c.End == nil}
		if c.End != nil {
			seg.End = seconds(*c.End)
		} else {
			seg.End = out.Duration
		}
		out.Credits = append(out.Credits, seg)
	}
	for _, s := range it.Subtitles {
		if s.Forced && textSubtitles[s.Codec] {
			out.BurnSubtitle, out.SubtitleIndex = true, s.Index
			break
		}
	}
	return out
}

var episodeCode = regexp.MustCompile(`(?i)\bS(\d{1,2})E(\d{1,3})\b`)

// displayTitle puts the season and episode from the file name (S01E05) in front of a title that
// came from the file's own tag, which usually names the episode only.
func displayTitle(relPath, title string) string {
	m := episodeCode.FindStringSubmatch(path.Base(relPath))
	if m == nil || episodeCode.MatchString(title) {
		return title
	}
	season, _ := strconv.Atoi(m[1])
	episode, _ := strconv.Atoi(m[2])
	return fmt.Sprintf("S%02dE%02d - %s", season, episode, title)
}

// merge returns base with every non-zero field of over applied.
func merge(base ffmpeg.Encode, over config.Encode) ffmpeg.Encode {
	for _, f := range []struct {
		from int
		to   *int
	}{{over.Width, &base.Width}, {over.Height, &base.Height}, {over.FPS, &base.FPS}, {over.VideoKbps, &base.VideoKbps},
		{over.AudioKbps, &base.AudioKbps}, {over.SampleRate, &base.SampleRate}} {
		if f.from != 0 {
			*f.to = f.from
		}
	}
	if over.Preset != "" {
		base.Preset = over.Preset
	}
	return base
}

func encodeFrom(c config.Encode) ffmpeg.Encode { return merge(ffmpeg.DefaultEncode(), c) }

// renditions works out which encodes the Outputs need: the canonical one, plus one for each
// distinct override. Outputs with the same effective encode share a rendition.
func renditions(cfg config.Config) (canonical ffmpeg.Encode, extra []ffmpeg.Encode, specs []outputs.Spec) {
	canonical = encodeFrom(cfg.Encode)
	for _, o := range cfg.AllOutputs() {
		idx := 0
		if o.Encode != nil {
			if eff := merge(canonical, *o.Encode); eff != canonical {
				idx = slices.Index(extra, eff) + 1
				if idx == 0 {
					extra = append(extra, eff)
					idx = len(extra)
				}
			}
		}
		specs = append(specs, outputs.Spec{Name: o.Name, URL: o.URL, Format: o.Format, Rendition: idx})
	}
	return canonical, extra, specs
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

	plays := &Playlists{Store: st, Library: lib, Archive: cfg.Archive, AudioLanguage: cfg.AudioLanguage, Log: log}
	playlist, err := plays.Seed(ctx, cfg.Playlist)
	if err != nil {
		return err
	}
	resolve := func(ctx context.Context, id string) (engine.Item, error) {
		it, err := lib.Get(ctx, id)
		if err != nil {
			return engine.Item{}, err
		}
		return ItemFromLibrary(cfg.Archive, cfg.AudioLanguage, it), nil
	}
	// the API accepts a Library path or an id
	resolveRef := func(ctx context.Context, ref string) (engine.Item, error) {
		if it, err := lib.ByPath(ctx, ref); err == nil {
			return ItemFromLibrary(cfg.Archive, cfg.AudioLanguage, it), nil
		}
		return resolve(ctx, ref)
	}
	matrix, err := api.DefaultMatrix().WithOverrides(cfg.API.Permissions)
	if err != nil {
		return err
	}

	canonical, extra, specs := renditions(cfg)
	eng, err := ffmpeg.New(ffmpeg.Config{Encode: canonical, Extra: extra, WorkDir: cfg.WorkDir, Slate: cfg.Slate, Logger: log})
	if err != nil {
		return err
	}
	fan := outputs.New(outputs.Config{Logger: log}, specs)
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
	// not tied to runCtx: on a stop the Outputs must still receive what the encoder flushes
	fanCtx, fanCancel := context.WithCancel(context.Background())
	defer fanCancel()
	fanDone := make(chan struct{})
	go func() { fan.Run(fanCtx, eng.Streams()); close(fanDone) }()

	go watchStall(runCtx, func() (time.Duration, bool) {
		st := eng.Status()
		return st.Position, st.Current != nil
	}, stallCheckEvery, stallLimit, stallAction(log, cancel, os.Exit, func() string { return encoderReport("/proc", eng.EncoderPID()) }))

	votingCfg, err := votingConfig(ctx, cfg, st, plays, log)
	if err != nil {
		return err
	}
	ch := core.New(core.Config{
		Playlist:        playlist,
		NextPlaylist:    plays.Next,
		Checkpoint:      &checkpoints{store: st, resolve: resolve, log: log},
		CheckpointEvery: cfg.CheckpointEvery,
		Overlay:         overlay.NowPlaying,
		Voting:          votingCfg,
		Logger:          log,
	}, eng, clock.Real{})
	plays.Channel = ch
	apiSrv := api.New(api.Options{Channel: ch, Library: lib, Catalog: lib, Playlists: plays, Tokens: st,
		Outputs: fan, Resolve: resolveRef, Matrix: matrix, Logger: log})
	stopAPI, err := serveAPI(cfg, apiSrv, st, log)
	if err != nil {
		cancel(err)
		eng.Close()
		fanCancel()
		return err
	}
	runErr := ch.Run(runCtx)
	stopAPI() // after Run: it closes the event streams, so Shutdown does not wait for them
	t0 := time.Now()
	closeErr := eng.Close()
	log.Info("engine closed", "took", time.Since(t0).Round(time.Millisecond))
	select { // the encoder has flushed; let the Outputs write out the rest
	case <-fanDone:
	case <-time.After(15 * time.Second):
		fanCancel()
		<-fanDone
	}
	log.Info("outputs closed", "took", time.Since(t0).Round(time.Millisecond))

	if cause := context.Cause(runCtx); ctx.Err() == nil && cause != nil {
		runErr = errors.Join(runErr, cause)
	}
	return errors.Join(runErr, closeErr)
}

var errStalled = errors.New("playback stalled")

// serveAPI listens on the unix socket (admin, trusted by file permissions) and, when configured,
// on a loopback TCP address (bearer tokens). The returned func stops both.
func serveAPI(cfg config.Config, srv *api.Server, st *store.Store, log *slog.Logger) (stop func(), err error) {
	sock := cfg.SocketPath()
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		return nil, err
	}
	os.Remove(sock) // a stale socket from a crashed run
	unixLn, err := net.Listen("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("api socket: %w", err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		unixLn.Close()
		return nil, err
	}
	servers := []*http.Server{{Handler: srv.Handler(api.LocalSocket())}}
	listeners := []net.Listener{unixLn}
	if cfg.API.Listen != "" {
		tcpLn, err := net.Listen("tcp", cfg.API.Listen)
		if err != nil {
			unixLn.Close()
			return nil, fmt.Errorf("api listen: %w", err)
		}
		servers = append(servers, &http.Server{Handler: srv.Handler(api.BearerToken(api.TokensFromStore(st)))})
		listeners = append(listeners, tcpLn)
	}
	for i := range servers {
		log.Info("api listening", "addr", listeners[i].Addr().String())
		go servers[i].Serve(listeners[i])
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, s := range servers {
			if s.Shutdown(ctx) != nil {
				s.Close()
			}
		}
		os.Remove(sock)
	}, nil
}

const (
	chanceKey   = "skip_chance"
	settingsKey = "voting_settings"
)

// votingConfig starts from what the state database remembers (the Skip Chance, settings changed
// through the API) and falls back to the config file.
func votingConfig(ctx context.Context, cfg config.Config, st *store.Store, plays *Playlists, log *slog.Logger) (*core.VotingConfig, error) {
	settings := cfg.Voting.WithDefaults()
	var stored voting.Settings
	if ok, err := st.Get(ctx, settingsKey, &stored); err != nil {
		return nil, err
	} else if ok {
		settings = stored
	}
	chance := 1.0
	if _, err := st.Get(ctx, chanceKey, &chance); err != nil {
		return nil, err
	}
	put := func(key string, v any) {
		if err := st.Put(context.Background(), key, v); err != nil {
			log.Error("saving state", "key", key, "err", err)
		}
	}
	restrictions, err := plays.ActiveRestrictions(ctx)
	if err != nil {
		return nil, err
	}
	return &core.VotingConfig{
		Settings:     settings,
		Restrictions: restrictions,
		Chance:       chance,
		SaveChance:   func(c float64) { put(chanceKey, c) },
		SaveSettings: func(s voting.Settings) { put(settingsKey, s) },
		RecordVoter: func(v voting.Voter) {
			if err := st.RecordVote(context.Background(), v.Platform, v.ID); err != nil {
				log.Error("recording a voter", "err", err)
			}
		},
		QueuePlaylist: plays.QueuePlaylist,
	}, nil
}
