# Own ffmpeg-based Playout Engine behind an Engine port

No off-the-shelf tool (ffplayout, ErsatzTV, OBS, Liquidsoap, GStreamer) covers runtime text overlays, a queue API and NVENC at once. We write a thin Go engine around ffmpeg (`h264_nvenc`) behind an Engine port, so queue and voting logic live in the Channel core and the implementation stays swappable.

## ffplayout reviewed and rejected (v2.9.0, docs only, source not read)

Rejected as the engine, kept as a reference. It is an in-process libav rewrite, CPU-based, with no documented NVENC or custom ffmpeg filter/encoder args, so our canonical NVENC profile, loudnorm and forced-subtitle burn-in cannot be expressed. Its model is a day-keyed playlist: no enqueue/insert-next/reorder and no item-ended event, so our core would have to rewrite playlists to emulate a queue. It also owns its own state and auth (SQLite, JWT login, web app on 8787, no unix socket documented), which conflicts with the Channel core owning state. Unverified: hw decode, audio track selection, loudnorm, per-clip `in`/`out`, SSE payload.

Borrow: persistent encoder outliving per-clip inputs, 15 s output retry for up to 3 min, filler generation.
