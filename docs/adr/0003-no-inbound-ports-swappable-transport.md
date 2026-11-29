# No inbound ports; Control API transport is swappable; Portal is optional

The home host never opens inbound ports. Stage one binds the Control API to a unix socket / 127.0.0.1 for local `ctl` and bots only, with a pluggable `Authenticator` so the core never knows the transport. Remote admin goes through SSH/Tailscale and the local `ctl`.

The Portal (external player, viewer UI, optional chat) is a separate task after the core and is never required by it. It receives video as an ordinary Output and reaches the runner through an outbound-only Uplink that allows viewer-level access only (read, events, votes). The Portal is trusted for viewer identity but not for admin rights, secrets or the broadcast. Considered and rejected for now: tunnels (Tailscale/Cloudflare Tunnel) as the way to expose a control API, and remote admin/moderator over the Uplink (little value once admin Commands are local-only).
