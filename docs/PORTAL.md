# Portal

External public module, built after the core and never required by it. Terms: [GLOSSARY.md](../GLOSSARY.md). Runner side of the link (Uplink, trust, allowed access): [ARCHITECTURE.md](ARCHITECTURE.md), [ADR-0003](adr/0003-no-inbound-ports-swappable-transport.md).

Functions: (1) player, for when public platforms stop being enough; (2) viewer control through a UI instead of chat. Own chat is deferred (needs moderation); viewers use Twitch/Discord chat alongside.

## Scale and hosting
Small VPS, up to ~20 concurrent viewers (~6 Mbps each, ~120 Mbps egress), no CDN. More viewers need a separate decision (CDN or a lower rendition).

## Components
- `cmd/portal` (Go, same module as the runner): Uplink server, HTTP+SSE for viewers, OAuth, static UI, SQLite (sessions, allowlist).
- MediaMTX (separate process): stream ingest and HLS.
- Caddy: auto-TLS (Let's Encrypt), serves UI and HLS, proxies the Uplink WebSocket on 443.
- Deploy: Docker Compose with the three containers. Exposed: 443 (HTTPS + Uplink WebSocket) and the SRT UDP port.
- Frontend: static pages, a little plain JS (or htmx) and hls.js, no SPA framework.

## Video
- Ingest: the runner pushes to the Portal's MediaMTX over SRT (passphrase + streamid, one per Channel, kept as an Output Profile secret on the runner); RTMP only as fallback. It is an ordinary Output; the Control API is not involved.
- Delivery: HLS (LL-HLS optional) in an ordinary `<video>` via hls.js. WebRTC is not used (3–6 s latency is fine for a movie stream).
- One rendition, passthrough: no transcoding on the Portal, no ABR. A lower rendition, if needed, comes from the runner as a second NVENC encode (Output Profile `encode` override).

## Channels
One Portal can serve several runners, one Uplink each. Channel id is in the Uplink protocol and in URLs from day one; the MVP UI may show a single Channel.

## Viewer UI (MVP)
Player, now playing (title, progress), vote buttons (Skip, Next, Playlist) with results and the current Skip Chance, OAuth login. No library catalog/posters, schedule/queue view or viewer profiles.

## Votes
The runner counts votes, never the Portal. The Portal sends `vote{channel, kind, option, platform, identity}` and gets an ack or a rejection (duplicate, window closed, rate limit). Results shown come from the runner's public events.

## Public events
`snapshot`, `nowPlaying`, `voteOpened`, `voteClosed`, `voteResults`, `skipChance`, `overlayText`, `channelOnline`, `channelOffline`. Vote windows are measured on the server; the UI shows a countdown from server time. HLS lags the real moment by 3–6 s, so the Portal config has `ui_delay` (default about the HLS latency) to delay now-playing in the UI.

## Failure behaviour
- On Uplink connect the runner sends a `snapshot` of the full state, then events in order; SSE clients resume with `Last-Event-ID`.
- Uplink down: voting is shown unavailable (watch only); the video keeps playing because media is independent.
- Runner or stream stopped: the UI shows the channel offline.

## Identity and access
- OAuth providers: Discord and Twitch (identity per platform, as in the core).
- Session in an HttpOnly, Secure, SameSite=Lax cookie; CSRF token on vote POSTs; rate limit per identity and per IP on the Portal, on top of the runner's limits. State (sessions, allowlist) in the Portal SQLite.
- Watching: MVP is a shared password (Caddy basic auth) over the whole site including HLS; no IP firewall (friends have dynamic IPs). It is a separate layer that is easy to remove if the Portal becomes open.
- Voting requires OAuth; without login a visitor can only watch. An identity allowlist is an optional flag, off by default.

## Deferred
Own chat, ABR ladder, catalog/schedule in the UI, open public access, graphical vote results.
