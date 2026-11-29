# Cinema Hall Streaming

Self-hosted stack that broadcasts a personal video archive as a linear live stream to external platforms, with admin and viewer control layers around it.

## Language

**Channel**:
One self-contained stack instance: its own playlists, Overlays, Output Profiles and control state. Several Channels may run side by side, fully independent.
_Avoid_: Hall, stream, room

**Playout Engine**:
The core module that turns Channel content into one continuous linear stream and delivers it to Outputs.
_Avoid_: Streamer, broadcaster

**Output**:
A destination the Channel's stream is delivered to (external platform or own HLS endpoint), described by an Output Profile.
_Avoid_: Sink, target

**Output Profile**:
Declarative config for an Output (protocol, URL, key, encoding parameters).
_Avoid_: Platform config, preset

**Overlay**:
Text or image (title, duration, vote results, etc.) rendered over the stream; provided by pluggable Overlay modules.
_Avoid_: Widget, caption

**Slate**:
Standby picture shown when there is nothing to play; optionally enabled on demand.
_Avoid_: Filler, placeholder

## Content

**Library**:
Catalog of the archive: every Item with its probed technical facts and playback preferences.
_Avoid_: Archive (archive = the files on disk), database

**Item**:
A single playable entry in the Library (film, episode), carrying its chosen audio track and forced subtitles.
_Avoid_: Video, file, media

**Credits Skip**:
Command that jumps past a credits segment of the current Item (to its end, or to the next Item); not a Skip and independent of Skip Chance.
_Avoid_: Skip credits vote

**Playlist**:
Ordered set of Items a Channel plays from; restarts from the beginning when exhausted. Playlists can be grouped into a Playlist of Playlists.
_Avoid_: Queue (queue = Items already chosen to play next)

**Rotation** (master playlist):
Ordered list of Playlists a Channel plays one after another, each to its end, round and round; activating a single Playlist is a Rotation of one. A Playlist Vote winner plays once after the current Playlist and the Rotation then goes on.
_Avoid_: Playlist of Playlists (nesting is not built)

## Roles

**Admin**:
Channel owner with full control, including transport (skip, pause) without voting.
_Avoid_: Streamer (ambiguous with Playout Engine), host

**Moderator**:
Trusted Viewer granted a subset of Admin Commands by the Channel's role config.
_Avoid_: Mod, helper

**Viewer**:
A person watching on an Output, who may influence the Channel only via Commands allowed to their role. Identified per platform only.
_Avoid_: User, audience

**Control API**:
The single network interface through which every client (admin UI, viewer UI, chat bots) issues Commands and receives events.
_Avoid_: Backend, gateway

**Command**:
An action a role may invoke through the Control API (e.g. skip, vote); availability is gated by role.
_Avoid_: Action, request

## Portal

**Portal**:
External public module, built after the core: a player, viewer control through a UI, optionally its own chat. Never required by the Channel.
_Avoid_: Hub

**Uplink**:
Outbound-only control link from a runner to the Portal, carrying viewer-level Commands and public events; video goes separately as an ordinary Output.
_Avoid_: Tunnel, relay

## Voting

Each voting kind is enabled per Channel by a flag.

**Skip Vote**:
Time-limited vote, for or against, on skipping the current Item; when enabled it is open only during a window at the start of each Item, so an Item gets at most one. A passed vote is then rolled against the Skip Chance. Admin can skip without it.
_Avoid_: Skip poll

**Skip Chance**:
Per-Channel probability that a passed Skip Vote actually skips the Item; drops with every passed Skip Vote and recovers when Items play out. Admin and Moderator skips are outside it.
_Avoid_: Skip luck, skip quota

**Playlist Vote**:
Vote, started by an Admin or Moderator, choosing which Playlist is played next; it may run for hours.
_Avoid_: Global vote

**Next Vote**:
Vote opened near the end of the current Item, among 5–10 candidates, whose winner plays next.
_Avoid_: Queue vote, auction
