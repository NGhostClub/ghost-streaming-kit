# Architecture

Terms: see [GLOSSARY.md](../GLOSSARY.md). Scope: first stage, general architecture only. Internal design of the runner (packages, concurrency, ffmpeg supervision) is agreed separately.

## Shape
Linear live stream from a personal archive to external platforms. Everyone sees the same moment; no on-demand, no own player (a portal/player may become a separate module later).

## Components
- **runner** (Go daemon, one per Channel): Channel core (Playlists, queue, voting, roles), Playout Engine behind the Engine port, Control API, Overlay modules.
- **ctl** (Go CLI, second binary, same module): admin client of the Control API; no ffmpeg dependency.
- **Clients** (any language): admin UI, viewer UI, chat bots (Twitch/Telegram/Discord). All talk only to the Control API.
- **ingest**: probes archive with `ffprobe`, fills the Library, flags odd files (legacy codec/container, HDR, interlaced, VFR).
- Output fan-out is done by the runner itself ([ADR-0005](adr/0005-in-runner-output-fanout.md)); MediaMTX is only a possible destination (the Portal's ingest).

## Engine port
`load(item)`, `skip()`, `enqueue(item)`, `setOverlay(state)`, `status()`; events `itemStarted`, `itemEnded`, `error`. Queue and voting logic live above the port. Initial implementation: ffmpeg subprocess. Alternatives (ffplayout) must be swappable.

## Encoding
Always re-encode (overlays are burned in): one canonical NVENC profile per Channel, ~1080p30 H.264, ~6 Mbps CBR, keyframe every 2 s, AAC 160k stereo, loudness normalization. The canonical encode is the Channel config `encode` section (resolution, fps, bitrate, GOP/keyframe, NVENC preset, codec H.264, audio bitrate/channels/rate); aspect mismatch is letterboxed (pad, crop optional). Outputs (config `outputs:`) set the URL (the stream key is part of it, kept out of logs and the API) and may override `encode`, which adds a rendition: another NVENC session scaled from the same picture. Outputs with equal encodes share one rendition; fan-out and per-Output reconnection are done by the runner ([ADR-0005](adr/0005-in-runner-output-fanout.md)). Changing `encode` needs a runner restart. Odd files play via live decode; an on-demand offline normalization command writes a standard copy to the SSD cache.

## Overlays
Overlay modules output data (text/state/image), rendering is hidden behind an interface. Start with native ffmpeg (drawtext/image); HTML/browser rendering may replace it later. Vote-result images: deferred.

## Content
- Library: SQLite file, written only by ingest, shared read-only by all Channels.
- Item defaults (audio track chosen by rule/language, embedded forced subtitles burned in) live in the Library; a Channel can override. Audio track is fixed per Item before start (no live switching, no viewer choice). No external audio/subtitle files.
- Credits: optional Library field per Item, `credits: [{start, end?}]` (empty `end` = to the end of the Item, allows post-credits scenes). Filled by `ctl`, by `mark-credits start|end` during live playback (records the current offset), and by container chapters at ingest; auto-detection is later. No segments, no Credits Skip for that Item.
- Credits Skip: separate Command (not a Skip), available only inside a credits segment, role-gated (admin/moderator by default). Jumps to the segment's `end` (decoder restarts with `-ss`) or, with empty `end`, to the next Item. Does not touch Skip Chance. The cut is hard, followed by a 1–2 s black/silence (or Slate) grace, no fade; length is Channel config.
- Playlist: restarts from the beginning when exhausted. Named playlists live in the Channel state (the Library stays shared); one is active, and editing the active one keeps the place. A Rotation (master) is an ordered list of playlists played each to its end, round and round; activating one playlist is a Rotation of one, no separate mode, no resume position per playlist. Optional Slate when there is nothing to play.

## Control API
HTTP/JSON for Commands, SSE for events (itemStarted, vote opened/closed/results, errors). Auth: per-client token carrying a role. Stage one: binds only to unix socket / 127.0.0.1; the only clients are local `ctl` and local bots (bots connect outward to chat platforms, no inbound ports). No remote access.
Authentication is pluggable (`Authenticator`); the API layer receives a request with an authenticated subject (client + role), and `core`, voting and the role matrix never know the transport. Local transports: unix socket (trust by file permissions, subject Admin, used by `ctl`), 127.0.0.1 TCP (bots; bearer token with a role, stored hashed in Channel state). Remote admin/moderator access is done over SSH/Tailscale to the host and the local `ctl`, not through the Uplink.

### Portal and Uplink (later, separate task)
**Portal**: external public module, built after the core functionality and never required by it. Functions: (1) a player, main one, for when public platforms stop being enough; (2) viewer control through a UI instead of chat; (3) optionally its own chat (deferred: it needs moderation). Portal's own design (player, media server, OAuth, UI, chat) is a separate grill.
- Media: the video reaches the Portal as an ordinary Output (runner pushes RTMP/SRT to the Portal's media server). The Control API is not involved.
- **Uplink**: control link only. The runner dials out over WebSocket (bidirectional, Commands need it) to the Portal; no inbound port is ever opened. Runner authenticates with a long-lived Ed25519 key (public key registered on the Portal; Portal sends a challenge, runner signs it). The Portal authenticates to the runner by normal TLS with a pinned hostname (optionally a pinned certificate key hash); no mTLS.
- Trust: the Portal verifies viewers (OAuth) and tells the runner who voted, so it is trusted for viewer identity and viewer-level votes only. Worst case on compromise: vote stuffing (already possible via per-platform identities); the runner additionally rate-limits votes per identity and per Portal. Admin rights, secrets and the broadcast stay out of reach, and the stream keeps playing if the Uplink is down or attacked (runner reconnects with backoff).
- Over the Uplink only viewer-level access: read status, subscribe to events, vote (Skip, Next, Playlist). No admin, moderator, transport or queue Commands; no key/token management, role edits, config or secrets, shutdown. The runner exposes a separate **public event schema** (now playing, votes, results, overlay text), with no file paths, config or secrets.
- Access: watching is gated at network level (firewall/VPN or secret link); on MVP that is enough. Voting requires OAuth (Twitch/Discord); without login a visitor can only watch. An identity allowlist is an optional Portal flag, off by default.
- Nothing Uplink-specific (stubs, Portal code) is built in the core until the Portal task; the only trace in the core is the pluggable `Authenticator` and the local/remote split of Commands.

## Roles and identity
admin, moderator, viewer; role to Command matrix in the Channel config. Viewer identity comes from the platform adapter (per platform, no cross-platform accounts), persisted in Channel state. Known limit: one person can vote from several platforms.

## Voting
Voting Mode interface (open, accept vote, tally). Each kind enabled by a flag per Channel:
- Skip Vote: for/against, only in a time-limited window at the start of each Item (at most one per Item); admin/moderator skip without voting.
  - Skip Chance (per Channel, starts at 100%): a passed vote is rolled against the current chance; the chance and the roll result are shown to viewers (overlay/chat). Every passed vote, whether the roll succeeds or not, multiplies the chance by 0.8 (floor 10%). An Item that completes with no passed Skip Vote adds 10 percentage points (cap 100%). Admin/moderator skips neither roll nor change it. All numbers are Channel config.
  - Rationale: with +10 recovery after failed rolls, constant skip spam would converge to ~50% of Items skipped; counting every passed vote converges to the 10% floor.
- Playlist Vote: started by an admin or moderator among 2 to 10 playlists for a given duration (it may run for hours); the winner plays once after the current playlist, then the Rotation goes on; no votes, no change.
- Next Vote: 2 to 10 candidates (default 5) from the active Playlist, the one due next first, one vote each, the winner plays next; no votes means what was coming anyway. It opens late in the Item (after the Skip Vote window) and never together with the Skip Vote; none while Items are queued by hand. A playlist can switch the skip and next votes off for itself (series, cartoons). Closes at the `start` of the Item's last open-ended credits segment, else 30 s before the end; a Credits Skip pressed earlier closes it early with the current tally.
- Points/auction mode: future Voting Mode, not in stage one.
Thresholds, window length and candidate counts are Channel settings: the config file gives the starting values, `ctl settings` changes them at runtime and the Channel state keeps the change. Votes arrive through the Control API with the voter named by the caller (platform and user); the runner records every voter per platform. Details and defaults: [PLAN.md](PLAN.md) M5.

## State and config
Per-Channel SQLite (position, overrides, votes, identities) plus one YAML config (Output Profiles, roles/tokens, voting flags, paths). Secrets via env or separate file.

## Failure behaviour
Broken/missing file: skip and log. Connection loss: retry. Crash: resume from last position, else from the start of the last Item. Structured JSON logs to stdout and `/health` (engine, current Item, Outputs); no metrics.

## Channel isolation
Each Channel is an independent stack (own process/container, config and state dirs); shared: archive (read-only), Library, GPU.
