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
- `internal/config` (YAML per Channel, `${VAR}` for secrets, unknown keys rejected), `internal/store` (per-Channel SQLite, JSON values by key), `internal/runner` (wires Library, store, ffmpeg engine and core; Library row to engine Item), `cmd/runner` (`-config`, SIGTERM/SIGINT clean stop). Core got checkpointing (a ticker every 5 s plus every state change) and resume. Example: `configs/channel.example.yaml`.
- Done: on the homelab the runner plays a Playlist from the Library to a file, `kill -9` plus restart resumes the same Item at the saved position (4.6 s in the test, within one checkpoint interval), SIGTERM exits with code 0 in 1.4 s with no leftover ffmpeg.
- Decisions: the Playlist comes from the config file for now (ctl edits it in M4); one Output (Output Profiles with several Outputs come later); a crashed encoder makes the runner exit with an error so the supervisor restarts it and the checkpoint resumes playback (no in-process encoder restart); a resume that cannot seek plays the Item from its start; the Item the engine held as next is handed back in the checkpoint so nothing is skipped.
- Fixed on the way: `Engine.Close` hung when a writer was stuck on a FIFO the encoder no longer read (FIFOs are now non-blocking so Close can interrupt the write).

## M4 Control API and ctl
- `internal/api`: HTTP/JSON Commands (`/status`, `/health`, `/skip`, `/queue`, `/playlist`, `/credits`, `/tokens`) and SSE (`/events`: a status snapshot, then every change). `Authenticator` per listener: the unix socket (trusted by file mode 0600, Admin, local) and an optional loopback TCP address (bearer tokens with a role). Role to Command matrix with defaults and `api.permissions` overrides in the config; token management is local-only even for admin tokens. `cmd/ctl`: status, skip, queue, playlist, credits start|end, events, token list|create|revoke.
- Core grew `SetPlaylist`, `Playlist`, `Subscribe` (events: state, started, ended, failed, queue, playlist) and status with position and queue; a Playlist changed at runtime is part of the checkpoint (a configured Playlist only seeds it). Tokens live in the Channel state database as hashes (secret shown once).
- Done: on the homelab `ctl` drives a running runner over the socket (queue, skip, playlist set, credits start/end written into the Library, events), a moderator token works over `127.0.0.1` but gets 403 for tokens, and no/bad/revoked tokens get 401; SIGTERM exits 0 and removes the socket.
- Not here: `flags` (they belong to the voting settings in M5); the role of the Portal and any remote access (see PORTAL.md).

## M4b Library browsing and named playlists
- Library `Search` (text over path and title, one flag, paging); Channel state keeps named playlists (`playlists`, `playlist_items`) and the active one (`active_playlist`). `Playlists` service in `internal/runner` edits them and tells the running Channel: an edit of the active playlist keeps the place (`core.ReplacePlaylist`: the held next Item stays next when it is still there), activating another one plays it from the top after the current Item (`core.SetPlaylist`). The config `playlist:` only seeds a new Channel as `main`.
- API (admin and moderator): `GET /library?q=&flag=&limit=&offset=`, `GET /library/item?ref=`, `GET /playlists`, `GET|PUT|DELETE /playlists/{name}`, `POST /playlists/{name}/items|remove|activate`; `GET|PUT /playlist` now act on the active playlist. `ctl library`, `ctl library show`, `ctl playlists [show|set|add|remove|delete|activate]`.
- Overlay: `internal/overlay.NowPlaying` (one line: title, position / length, next) is set on every event and once a second through `core.Config.Overlay`; empty while the Slate is up.
- Done: on the homelab, browse and filter the Library, create/extend/activate playlists with the 409 and 404 cases, the active playlist and the playing Item survive a restart, and a frame of the output shows "b | 0:06 / 0:20 | next: c".
- Not here: Playlist of Playlists (groups) and Playlist Vote, which belong to M5; editing titles; playlists from queries (e.g. "all items matching X").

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
