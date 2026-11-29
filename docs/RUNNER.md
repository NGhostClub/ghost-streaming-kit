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
