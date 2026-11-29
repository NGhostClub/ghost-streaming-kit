# Implementation plan

Order follows risk and dependency. Each milestone ends with tests and one commit; "done" is stated per milestone. Designs: [ARCHITECTURE.md](ARCHITECTURE.md), [RUNNER.md](RUNNER.md), [PORTAL.md](PORTAL.md). Done so far: docs, Ansible stage 1, ffmpeg pipeline spike, Go scaffold (engine port, fake engine, clock, core Channel).

## M1 Library and ingest
- `internal/library`: SQLite (`modernc.org/sqlite`), Items with probed facts (container, codecs, resolution, fps, audio tracks, embedded subtitles), flags (legacy codec/container, HDR, interlaced, VFR), `credits` segments, loudness gain.
- `cmd/ingest`: walks the archive with `ffprobe`, fills the Library, prints a compatibility report; chapters named "Credits" become credits segments; loudness measured with `ebur128`.
- Done: ingest of the spike clips gives the expected rows and flags; re-running is idempotent.

## M2 ffmpeg engine
- `internal/engine/ffmpeg`: Go port of the spike per [RUNNER.md](RUNNER.md): decoder per Item, buffered feeder with two independent writers padding to the target duration, one long-lived NVENC encoder, `drawtext` overlay file, warm-up of the next decoder, skip, Slate/black filler, SRT/file Outputs.
- Done: integration test on the target host (cross-compiled, run over SSH) plays the spike playlist with zero timestamp gaps and a skip, matching spike numbers.
- Status: done. Unit tests use a stand-in ffmpeg (the test binary re-executed); `FFMPEG_INTEGRATION=1 MEDIA_DIR=... go test -run Integration` runs the real pipeline: events in order (started a, ended a, started b, ended b after a skip, started c, ended c), 49.6 s of output with no timestamp deviation in video or audio.
- Notes: `Load` plays at once and is not replaced by a later `Enqueue`; events are serialized (ended before the next started) although the two writers run apart. Not done here: restarting a crashed encoder (M3, with the runner), Slate image instead of black (filler is black and silent), Items without an audio track. The encoder logs "Resumed reading ... lag 0.3s" for the audio input about every 6 s, also in the spike; output timestamps are unaffected, cause not investigated.

## M3 Channel state, config, runner wiring
- `internal/store` (per-Channel SQLite: queue, active Playlist, position checkpoint about every 5 s, runtime settings, Viewer identities), `internal/config` (YAML: `encode`, Output Profiles, roles, voting flags, paths), `cmd/runner` wiring Library + core + ffmpeg engine, resume after crash, SIGTERM shutdown.
- Done: runner plays a Playlist from the Library to an SRT/file Output, survives `kill -9` and resumes, stops cleanly.

## M4 Control API and ctl
- `internal/api`: HTTP/JSON Commands and SSE events (`/health` included), `Authenticator` with unix socket (Admin) and 127.0.0.1 bearer token; role to Command matrix. `cmd/ctl`: status, skip, enqueue, playlist, flags, `mark-credits`.
- Done: ctl drives a running runner locally; role checks covered by tests.

## M5 Voting and Credits Skip
- `internal/voting`: Voting Mode interface; Skip Vote with Skip Chance, Next Vote, Playlist Vote; flags hot-pluggable; clock-driven windows; vote results as Overlay text; Credits Skip command.
- Done: tests on the fake clock cover windows, chance decay and recovery, tie-break, early close.

## M6 Bots
- Local bot clients of the Control API (Twitch first, then Discord/Telegram): commands, vote relay, per-platform identity.
- Done: a bot in a test channel can vote and see results.

## M7 Deploy
- Ansible: runner role (user, directories, read-only NTFS mount of the archive, systemd unit, config), later Docker/MediaMTX.
- Done: runner installed and started on the homelab by the playbook.

## M8 Portal (separate task, after the core)
- Own grill-confirmed design in PORTAL.md: Go binary + MediaMTX + Caddy, OAuth, Uplink, viewer UI.

Deferred as agreed: points/auction Voting Mode, graphical vote results, auto-detecting credits, own chat, ABR.
