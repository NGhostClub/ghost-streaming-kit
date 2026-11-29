# Runner internals

Scope: `runner`, the per-Channel Go daemon. Components and contracts: [ARCHITECTURE.md](ARCHITECTURE.md). Terms: [GLOSSARY.md](../GLOSSARY.md).

## Concurrency
One process per Channel. A single owner goroutine with an event loop owns all Channel state (queue, votes, Skip Chance, playback position). Commands, engine events and timers reach it via channels; no shared mutable state, no mutexes around Channel state. Engine, API, bots, Overlay writer and SQLite run in their own goroutines and only exchange messages with the owner.

## Packages
One Go module, two binaries.
- `cmd/runner`, `cmd/ctl`
- `internal/core`: Channel state machine, queue; depends only on interfaces
- `internal/engine`: Engine port + ffmpeg implementation
- `internal/voting`: Voting Modes (skip, playlist, next)
- `internal/overlay`, `internal/library`, `internal/store` (SQLite), `internal/api` (HTTP+SSE), `internal/config`

Dependencies point inward to `core`; implementations are wired in `cmd/runner`.

## Dependencies and testing
SQLite via `modernc.org/sqlite` (pure Go, no cgo). Standard library for HTTP/SSE, no web framework. A fake Engine and an injectable clock from the start, so voting windows are testable without real waiting.

## ffmpeg pipeline ([ADR-0004](adr/0004-two-stage-ffmpeg-pipeline.md))
- Decoder (per Item): decode, scale/fps/pixfmt to the canonical `encode` format, audio track by rule, loudnorm, burn embedded forced subtitles; writes raw video + PCM to a pipe; no pacing, paced by pipe back-pressure.
- Feeder (Go): copies the current decoder's output to the encoder; pads with Slate/black + silence while the next decoder is not ready, so the encoder timeline never stops.
- Encoder (one per Channel, never restarted between Items): reads the pipe at real-time rate, applies Overlay, encodes NVENC, pushes to Outputs.
- Warm-up: the next decoder starts early and parks (blocked on pipe write, first frames ready). Runs always, whether or not Next Vote is enabled. Trigger: winner known (Next Vote closed), else 30 s before the end.

## Overlay data path
Overlay text is written to a file (atomic: temp + rename); the encoder reads it with `drawtext` `reload`. No socket or zmq. Overlay modules emit data; a small writer renders it to the file. Vote results are shown as text. Images (graphical results) are deferred and will need another renderer.

## Channel state machine
`Starting → Playing ⇄ Slate → Stopping`.
- An Item error inside `Playing` changes nothing: skip, event, next Item.
- Encoder crash: restart with backoff, return to `Playing`.
- No `Failed` state: the Channel heals itself, or the process exits and the supervisor (systemd/Docker) restarts it.

## Playback position
Item + offset written to the Channel SQLite about every 5 s (one-row update, interval is config, negligible cost). After a crash the decoder resumes with `-ss <offset>`; if seeking fails, from the start of the Item.

## Shutdown
On SIGTERM: stop accepting Commands, write a checkpoint, stop the decoder, ask the encoder to finish cleanly (`q`, so ffmpeg closes Outputs properly), wait up to 10 s, then kill.

## Runtime changes
Without restart (through the Control API, persisted in Channel state): voting flags, Skip Chance parameters, roles/permissions. Restart required: Output Profiles, `encode`, paths, tokens.

## Spike findings (ADR-0004 validated)
Throwaway Python code in `spike/` on the target host (Ubuntu 26.04, RTX 3070 Ti, ffmpeg 8.0.1): 4 clips (1080p30 h264, 4:3 mpeg4/mp3 avi, 1080p24 mkv with 2 audio tracks and a forced subtitle) through decoder-per-item -> raw pipes -> one NVENC encoder, 80 s.
- Works: continuous output timestamps over every item boundary (2401 frames, no gaps or overlaps), encoder at 1.00x, SRT push through all boundaries without reconnect, live `drawtext` reload, letterbox of 4:3, audio track selection by index, forced subtitle burn-in, `loudnorm`, skip with a 0.2 s cold start of the next decoder.
- Cost at 1080p30 / 6 Mbps CBR: encoder about 9 % of one core (peak 24 %, 500 MB RSS), decoder about 11 % (peak 71 % while starting), NVENC engine about 6 % (peak 9 %), GPU 3D 0 %. About 90 MB/s raw through the pipe is not a problem.

Constraints found, to carry into the Go implementation:
- Encoder inputs: open the FIFOs `O_RDWR` (a write-only open blocks until the reader opens it, and the encoder probes input 0 before opening input 1), and pass `-probesize 32 -analyzeduration 0` for both raw inputs.
- A starved input stalls the encoder, so decoder output must be buffered (about 3 s per stream) between the decoder and the FIFO. One decoder interleaves audio and video; with a full video pipe the audio packets behind it never arrive.
- Two writers (video, audio) feeding the FIFOs must not wait on each other: a barrier deadlocked after a skip, and a single merged writer stalled at start. Each writer pads its own stream to the item's target duration (the item duration, or the cut time on a skip) with black frames or silence.
- Feed audio in video-frame-sized units (1600 samples at 30 fps) so the two streams stay in step.
- `drawtext` with a text file needs `expansion=none`, otherwise a `%` in the text fails the filter graph. Newlines render as a missing-glyph box; use one line per file or check the font.
- Decoder audio came out 60–90 ms short per item. Cause: the live single-pass `loudnorm` filter does not flush its look-ahead at EOF, so it drops the last ~65–90 ms (no loss at the start, no sync shift; without `loudnorm` the length is exact, and `apad` does not recover it). Padding with silence hides it. Better: measure loudness at ingest (ebur128) into the Library and apply a fixed `volume` gain per Item at runtime, which also avoids the dynamic pumping of single-pass `loudnorm`.
- Skip: next decoder cold-starts in about 0.2 s while the encoder is starved; this is the gap the Slate/black filler must cover.
- Not tested: forced-sub `-ss` offset, HDR, interlaced, long runs, mid-item crash resume, MediaMTX/HLS.
