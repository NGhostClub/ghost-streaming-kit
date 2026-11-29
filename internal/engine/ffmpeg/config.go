// Package ffmpeg is the engine.Engine implementation described in docs/RUNNER.md: one ffmpeg
// decoder per Item feeds raw video and audio through buffered writers into FIFOs read by a
// single long-lived NVENC encoder, so the Output connection survives every Item change.
package ffmpeg

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

type Encode struct {
	Width, Height int
	FPS           int // whole frames per second; SampleRate must be a multiple
	VideoKbps     int
	Preset        string // NVENC preset
	AudioKbps     int
	SampleRate    int
}

func DefaultEncode() Encode {
	return Encode{Width: 1920, Height: 1080, FPS: 30, VideoKbps: 6000, Preset: "p4", AudioKbps: 160, SampleRate: 48000}
}

const audioChannels = 2 // the canonical stream is s16le stereo

func (e Encode) frameBytes() int { return e.Width * e.Height * 3 / 2 } // yuv420p

// audioUnitBytes is the audio of one video frame.
func (e Encode) audioUnitBytes() int { return e.SampleRate / e.FPS * audioChannels * 2 }

type Config struct {
	Encode  Encode
	Output  string // MPEG-TS file path or srt:// URL
	WorkDir string // FIFOs and the overlay file live here
	Font    string

	// FFmpeg is the command (with any leading arguments) that runs ffmpeg; default {"ffmpeg"}.
	FFmpeg []string
	Env    []string // extra environment for ffmpeg processes

	Prewarm time.Duration // how long before an Item ends the next decoder starts; default 3 s
	Buffer  time.Duration // decoded audio/video held between a decoder and the encoder; default 3 s
	// FillerUnits is the length of one filler segment in frames; default FPS/4.
	FillerUnits int

	Logger *slog.Logger
}

func (c *Config) setDefaults() error {
	if c.Encode == (Encode{}) {
		c.Encode = DefaultEncode()
	}
	e := c.Encode
	switch {
	case e.Width <= 0 || e.Height <= 0 || e.Width%2 != 0 || e.Height%2 != 0:
		return fmt.Errorf("encode: bad size %dx%d", e.Width, e.Height)
	case e.FPS <= 0 || e.SampleRate <= 0 || e.SampleRate%e.FPS != 0:
		return fmt.Errorf("encode: sample rate %d must be a multiple of fps %d", e.SampleRate, e.FPS)
	}
	if c.Output == "" || c.WorkDir == "" {
		return errors.New("Output and WorkDir are required")
	}
	if len(c.FFmpeg) == 0 {
		c.FFmpeg = []string{"ffmpeg"}
	}
	if c.Font == "" {
		c.Font = "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"
	}
	if c.Prewarm == 0 {
		c.Prewarm = 3 * time.Second
	}
	if c.Buffer == 0 {
		c.Buffer = 3 * time.Second
	}
	if c.FillerUnits == 0 {
		c.FillerUnits = max(e.FPS/4, 1)
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	return nil
}

// units converts a duration to whole video frames (rounding down).
func (c *Config) units(d time.Duration) int64 { return int64(d.Seconds() * float64(c.Encode.FPS)) }

// decoderArgs turns one Item into raw video on stdout and raw audio on file descriptor audioFD.
// n is the number of video frames (and audio units) the decoder must deliver.
func decoderArgs(c *Config, it engine.Item, n int64, audioFD int) []string {
	e := c.Encode
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1,fps=%d",
		e.Width, e.Height, e.Width, e.Height, e.FPS)
	if it.BurnSubtitle {
		sub := fmt.Sprintf("subtitles=%s:si=%d", quoteFilterValue(it.Path), it.SubtitleIndex)
		if it.Offset > 0 {
			// the subtitle filter reads the file on its own timeline, so shift the video onto it
			off := strconv.FormatFloat(it.Offset.Seconds(), 'f', 6, 64)
			sub = fmt.Sprintf("setpts=PTS+%s/TB,%s,setpts=PTS-STARTPTS", off, sub)
		}
		vf = sub + "," + vf
	}
	af := fmt.Sprintf("aresample=%d,aformat=sample_fmts=s16:channel_layouts=stereo,apad", e.SampleRate)
	if it.GainDB != 0 {
		af = fmt.Sprintf("volume=%gdB,alimiter=limit=0.89,", it.GainDB) + af
	}
	t := strconv.FormatFloat(float64(n)/float64(e.FPS), 'f', 6, 64)
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-ss", strconv.FormatFloat(it.Offset.Seconds(), 'f', 6, 64), "-i", it.Path,
		"-t", t, "-map", "0:v:0", "-vf", vf, "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1",
		"-t", t, "-map", fmt.Sprintf("0:a:%d", it.AudioTrack), "-af", af,
		"-f", "s16le", "-ac", strconv.Itoa(audioChannels), "-ar", strconv.Itoa(e.SampleRate), fmt.Sprintf("pipe:%d", audioFD),
	}
}

// encoderArgs reads the two raw FIFOs in real time, draws the overlay text file and encodes.
func encoderArgs(c *Config, videoFIFO, audioFIFO, overlay string) []string {
	e := c.Encode
	draw := fmt.Sprintf("drawtext=fontfile=%s:textfile=%s:reload=1:expansion=none:x=40:y=40:fontsize=44:"+
		"fontcolor=white:box=1:boxcolor=black@0.6:boxborderw=12", quoteFilterValue(c.Font), quoteFilterValue(overlay))
	kbps := strconv.Itoa(e.VideoKbps) + "k"
	return []string{
		"-hide_banner", "-loglevel", "warning", "-nostats", "-y",
		// -probesize/-analyzeduration: the encoder must not wait for data to probe raw inputs
		"-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", fmt.Sprintf("%dx%d", e.Width, e.Height),
		"-framerate", strconv.Itoa(e.FPS), "-re", "-probesize", "32", "-analyzeduration", "0", "-i", videoFIFO,
		"-f", "s16le", "-ar", strconv.Itoa(e.SampleRate), "-ac", strconv.Itoa(audioChannels),
		"-re", "-probesize", "32", "-analyzeduration", "0", "-i", audioFIFO,
		"-vf", draw,
		"-c:v", "h264_nvenc", "-preset", e.Preset, "-rc", "cbr", "-b:v", kbps, "-maxrate", kbps,
		"-bufsize", strconv.Itoa(e.VideoKbps*2) + "k", "-g", strconv.Itoa(e.FPS * 2), "-profile:v", "high",
		"-c:a", "aac", "-b:a", strconv.Itoa(e.AudioKbps) + "k",
		"-f", "mpegts", c.Output,
	}
}

// quoteFilterValue quotes a value for an ffmpeg filter option: inside single quotes every
// character is literal, so paths with ':' or ',' survive.
func quoteFilterValue(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
