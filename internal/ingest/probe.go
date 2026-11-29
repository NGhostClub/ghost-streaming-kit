// Package ingest scans the archive with ffprobe and fills the Library.
package ingest

import (
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
)

type probeOutput struct {
	Format struct {
		FormatName string            `json:"format_name"`
		Duration   string            `json:"duration"`
		Tags       map[string]string `json:"tags"`
	} `json:"format"`
	Streams []struct {
		Index         int               `json:"index"`
		CodecType     string            `json:"codec_type"`
		CodecName     string            `json:"codec_name"`
		Width         int               `json:"width"`
		Height        int               `json:"height"`
		Channels      int               `json:"channels"`
		FieldOrder    string            `json:"field_order"`
		ColorTransfer string            `json:"color_transfer"`
		RFrameRate    string            `json:"r_frame_rate"`
		AvgFrameRate  string            `json:"avg_frame_rate"`
		Disposition   map[string]int    `json:"disposition"`
		Tags          map[string]string `json:"tags"`
	} `json:"streams"`
	Chapters []struct {
		StartTime string            `json:"start_time"`
		EndTime   string            `json:"end_time"`
		Tags      map[string]string `json:"tags"`
	} `json:"chapters"`
}

var legacyCodecs = map[string]bool{
	"mpeg4": true, "msmpeg4v1": true, "msmpeg4v2": true, "msmpeg4v3": true, "wmv1": true, "wmv2": true,
	"wmv3": true, "vc1": true, "mpeg1video": true, "mpeg2video": true, "flv1": true, "h263": true,
	"rv10": true, "rv20": true, "rv30": true, "rv40": true, "svq1": true, "svq3": true,
}

var legacyContainers = map[string]bool{"avi": true, "asf": true, "flv": true, "rm": true, "mpeg": true}

// Parse turns `ffprobe -show_format -show_streams -show_chapters -of json` output into an
// Item. rel is the slash-separated path relative to the archive root.
func Parse(rel string, size, mtime int64, data []byte) (library.Item, error) {
	var p probeOutput
	if err := json.Unmarshal(data, &p); err != nil {
		return library.Item{}, fmt.Errorf("ffprobe output: %w", err)
	}
	dur, _ := strconv.ParseFloat(p.Format.Duration, 64)
	it := library.Item{
		ID: library.ItemID(rel), Path: rel, Size: size, ModTime: mtime,
		Title:     p.Format.Tags["title"],
		Duration:  dur,
		Container: firstName(p.Format.FormatName),
	}
	if it.Title == "" {
		it.Title = strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	}

	haveVideo := false
	for _, s := range p.Streams {
		switch s.CodecType {
		case "video":
			if haveVideo || s.Disposition["attached_pic"] == 1 {
				continue // cover art or an extra video stream
			}
			haveVideo = true
			it.VideoCodec, it.Width, it.Height = s.CodecName, s.Width, s.Height
			avg, r := frac(s.AvgFrameRate), frac(s.RFrameRate)
			it.FPS = avg
			if it.FPS == 0 {
				it.FPS = r
			}
			if avg > 0 && r > 0 && abs(avg-r)/r > 0.01 {
				it.Flags = append(it.Flags, library.FlagVFR)
			}
			switch s.FieldOrder {
			case "tt", "bb", "tb", "bt":
				it.Flags = append(it.Flags, library.FlagInterlaced)
			}
			if s.ColorTransfer == "smpte2084" || s.ColorTransfer == "arib-std-b67" {
				it.Flags = append(it.Flags, library.FlagHDR)
			}
		case "audio":
			it.Audio = append(it.Audio, library.AudioTrack{
				Index: len(it.Audio), Codec: s.CodecName, Channels: s.Channels,
				Language: s.Tags["language"], Title: s.Tags["title"],
			})
		case "subtitle":
			it.Subtitles = append(it.Subtitles, library.Subtitle{
				Index: len(it.Subtitles), Codec: s.CodecName,
				Language: s.Tags["language"], Forced: s.Disposition["forced"] == 1,
			})
		}
	}
	if !haveVideo {
		return library.Item{}, fmt.Errorf("no video stream")
	}
	if legacyCodecs[it.VideoCodec] || legacyContainers[it.Container] {
		it.Flags = append(it.Flags, library.FlagLegacy)
	}

	for _, c := range p.Chapters {
		if !strings.Contains(strings.ToLower(c.Tags["title"]), "credits") {
			continue
		}
		seg := library.Segment{Start: num(c.StartTime)}
		if end := num(c.EndTime); end < dur-0.5 {
			seg.End = &end // a chapter that runs to the end of the file has no End
		}
		it.Credits = append(it.Credits, seg)
	}
	return it, nil
}

func firstName(format string) string {
	name, _, _ := strings.Cut(format, ",")
	return name
}

func num(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// frac parses ffprobe rates such as "30000/1001"; 0 when unknown.
func frac(s string) float64 {
	n, d, ok := strings.Cut(s, "/")
	if !ok {
		return num(s)
	}
	nf, df := num(n), num(d)
	if df == 0 {
		return 0
	}
	return nf / df
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
