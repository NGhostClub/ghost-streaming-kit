#!/usr/bin/env bash
# Generate synthetic test clips (no downloads): modern, legacy 4:3, multi-audio + forced subs.
set -euo pipefail
mkdir -p ~/spike/media && cd ~/spike/media
F=/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf
vsrc() { # size rate label
  echo "testsrc2=size=$1:rate=$2:duration=20,drawtext=fontfile=$F:text='$3':fontsize=64:x=40:y=h-120:fontcolor=yellow:box=1:boxcolor=black@0.6"
}
# a: 1080p30 h264 + aac stereo 48k
ffmpeg -y -hide_banner -loglevel error \
  -f lavfi -i "$(vsrc 1920x1080 30 'A 1080p30 h264')" \
  -f lavfi -i "sine=frequency=440:sample_rate=48000:duration=20" \
  -c:v libx264 -preset veryfast -pix_fmt yuv420p -c:a aac -b:a 128k -ac 2 a.mp4
# b: legacy 4:3 640x480 25fps mpeg4 + mp3 44.1k in avi
ffmpeg -y -hide_banner -loglevel error \
  -f lavfi -i "$(vsrc 640x480 25 'B 480p25 mpeg4')" \
  -f lavfi -i "sine=frequency=660:sample_rate=44100:duration=20" \
  -c:v mpeg4 -q:v 4 -c:a libmp3lame -b:a 128k b.avi
# c: 1080p24, 2 audio tracks (0: 5.1 880 Hz, 1: stereo 550 Hz), embedded forced subtitle
cat > c.srt <<'SRT'
1
00:00:03,000 --> 00:00:07,000
FORCED SUB: untranslated phrase
SRT
ffmpeg -y -hide_banner -loglevel error \
  -f lavfi -i "$(vsrc 1920x1080 24 'C 1080p24 2xaudio+sub')" \
  -f lavfi -i "sine=frequency=880:sample_rate=48000:duration=20,pan=5.1|FL=c0|FR=c0|FC=c0|LFE=c0|BL=c0|BR=c0" \
  -f lavfi -i "sine=frequency=550:sample_rate=48000:duration=20" \
  -i c.srt \
  -map 0:v -map 1:a -map 2:a -map 3:s -c:v libx264 -preset veryfast -pix_fmt yuv420p \
  -c:a aac -b:a 160k -c:s srt -disposition:s:0 forced c.mkv
ls -la
for f in a.mp4 b.avi c.mkv; do ffprobe -v error -show_entries stream=codec_type,codec_name,width,height,r_frame_rate,channels,sample_rate -of compact "$f"; done
