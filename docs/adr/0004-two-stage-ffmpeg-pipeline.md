# Two-stage ffmpeg pipeline: per-Item decoder, long-lived encoder

A single ffmpeg per Item would drop the platform connection at every Item boundary. Instead a decoder ffmpeg per Item (scale/fps/pixfmt, audio track, loudnorm, forced subtitles) pipes raw frames and PCM into one long-lived encoder ffmpeg per Channel (overlay, NVENC, push to Outputs) that never restarts between Items. Cost: ~90 MB/s of raw 1080p30 through a local pipe, and a Go-side feeder that pads with Slate/black when the next decoder is not ready.
