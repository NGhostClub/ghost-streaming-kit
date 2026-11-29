# Runtime requirements

- OS: Linux only ([ADR-0002](adr/0002-linux-only.md)).
- Deploy: Docker (with nvidia-container-toolkit) or systemd daemon.
- GPU: NVIDIA with NVENC (target RTX 3070) and driver. One Channel = one NVENC encode; max concurrent Channels is bounded by the driver's NVENC session limit (typically 3–8).
- ffmpeg/ffprobe built with `h264_nvenc` and CUDA filters.
- CPU/RAM: Ryzen 5800X, 64 GB, ample for live decode of odd/legacy files.
- Storage: archive on HDD (sequential read of a few MB/s is enough, read-only mount); SSD for cache (prefetch/normalized files), SQLite files and Channel state. Archive path is config-only so a NAS can replace the HDD later.
- Network: stable uplink for the canonical bitrate times number of Outputs without MediaMTX fan-out; MediaMTX helps when sending to several platforms.
- Ports: Control API on unix socket / 127.0.0.1 by default; no inbound exposure needed for bots (they connect out).
- Config: one YAML per Channel; secrets via env or separate file.
