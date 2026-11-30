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
	Encode Encode // the canonical encode: what Items are decoded to, and rendition 0
	// Extra are further renditions of the same picture (smaller or slower), each one more NVENC
	// session. Their SampleRate must match Encode and their FPS cannot exceed it.
	Extra   []Encode
	WorkDir string // FIFOs and the overlay file live here
	Font    string
	// Slate is an image shown instead of black while there is nothing to play; "" keeps black.
	Slate string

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
	if c.WorkDir == "" {
		return errors.New("WorkDir is required")
	}
	for i, x := range c.Extra {
		switch {
		case x.Width <= 0 || x.Height <= 0 || x.Width%2 != 0 || x.Height%2 != 0:
			return fmt.Errorf("rendition %d: bad size %dx%d", i+1, x.Width, x.Height)
		case x.SampleRate != e.SampleRate:
			return fmt.Errorf("rendition %d: sample rate must equal the canonical %d", i+1, e.SampleRate)
		case x.FPS <= 0 || x.FPS > e.FPS:
			return fmt.Errorf("rendition %d: fps %d must be between 1 and the canonical %d", i+1, x.FPS, e.FPS)
		}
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

// rendition i is written as MPEG-TS to pipe:1 (i = 0) or pipe:(i+2): descriptors 3 and up are
// the extra files handed to the process.
func renditionFD(i int) int {
	if i == 0 {
		return 1
	}
	return i + 2
}

// encoderArgs reads the two raw FIFOs in real time, draws the overlay text file and encodes
// each rendition to its own pipe.
func encoderArgs(c *Config, videoFIFO, audioFIFO, overlay, overlayBottom string) []string {
	e := c.Encode
	// two lines, each in its own corner close to the edge; the font and the margin follow the width
	size, margin := max(16, e.Width/50), max(6, e.Width/128)
	line := func(file, y string) string {
		return fmt.Sprintf("drawtext=fontfile=%s:textfile=%s:reload=1:expansion=none:x=%d:y=%s:fontsize=%d:"+
			"fontcolor=white:box=1:boxcolor=black@0.6:boxborderw=%d",
			quoteFilterValue(c.Font), quoteFilterValue(file), margin, y, size, max(4, size/3))
	}
	draw := line(overlay, strconv.Itoa(margin)) + "," + line(overlayBottom, fmt.Sprintf("h-th-%d", margin))
	args := []string{
		"-hide_banner", "-loglevel", "warning", "-nostats", "-y",
		// -probesize/-analyzeduration: the encoder must not wait for data to probe raw inputs
		"-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", fmt.Sprintf("%dx%d", e.Width, e.Height),
		"-framerate", strconv.Itoa(e.FPS), "-re", "-probesize", "32", "-analyzeduration", "0", "-i", videoFIFO,
		"-f", "s16le", "-ar", strconv.Itoa(e.SampleRate), "-ac", strconv.Itoa(audioChannels),
		"-re", "-probesize", "32", "-analyzeduration", "0", "-i", audioFIFO,
	}
	renditions := append([]Encode{e}, c.Extra...)
	if len(renditions) == 1 {
		args = append(args, "-vf", draw)
	} else {
		// one overlay, then one branch per rendition; the extra ones are scaled down
		graph := fmt.Sprintf("[0:v]%s,split=%d", draw, len(renditions))
		for i := range renditions {
			graph += fmt.Sprintf("[b%d]", i)
		}
		for i, r := range renditions {
			if i == 0 {
				graph += ";[b0]null[v0]"
				continue
			}
			graph += fmt.Sprintf(";[b%d]scale=%d:%d:flags=bicubic", i, r.Width, r.Height)
			if r.FPS != e.FPS {
				graph += fmt.Sprintf(",fps=%d", r.FPS)
			}
			graph += fmt.Sprintf("[v%d]", i)
		}
		args = append(args, "-filter_complex", graph)
	}
	for i, r := range renditions {
		kbps := strconv.Itoa(r.VideoKbps) + "k"
		if len(renditions) > 1 {
			args = append(args, "-map", fmt.Sprintf("[v%d]", i), "-map", "1:a")
		}
		args = append(args,
			"-c:v", "h264_nvenc", "-preset", r.Preset, "-rc", "cbr", "-b:v", kbps, "-maxrate", kbps,
			"-bufsize", strconv.Itoa(r.VideoKbps*2)+"k", "-g", strconv.Itoa(r.FPS*2), "-profile:v", "high",
			"-c:a", "aac", "-b:a", strconv.Itoa(r.AudioKbps)+"k",
			"-f", "mpegts", fmt.Sprintf("pipe:%d", renditionFD(i)))
	}
	return args
}

// quoteFilterValue quotes a value for an ffmpeg filter option: inside single quotes every
// character is literal, so paths with ':' or ',' survive.
func quoteFilterValue(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
