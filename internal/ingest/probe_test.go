package ingest_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/NGhostClub/ghost-streaming-kit/internal/ingest"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseModernMP4(t *testing.T) {
	it, err := ingest.Parse("films/a.mp4", 10, 20, fixture(t, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if it.Container != "mov" || it.VideoCodec != "h264" || it.Width != 1920 || it.Height != 1080 || it.FPS != 30 {
		t.Fatalf("video facts: %+v", it)
	}
	if it.Title != "a" || it.Duration != 20 || len(it.Audio) != 1 || it.Audio[0].Channels != 2 {
		t.Fatalf("title/duration/audio: %+v", it)
	}
	if len(it.Flags) != 0 {
		t.Fatalf("flags = %v, want none", it.Flags)
	}
}

func TestParseLegacyAVIIsFlagged(t *testing.T) {
	it, err := ingest.Parse("old/b.avi", 10, 20, fixture(t, "b"))
	if err != nil {
		t.Fatal(err)
	}
	if it.VideoCodec != "mpeg4" || it.Container != "avi" || it.Width != 640 || it.FPS != 25 {
		t.Fatalf("video facts: %+v", it)
	}
	if !reflect.DeepEqual(it.Flags, []string{library.FlagLegacy}) {
		t.Fatalf("flags = %v, want [legacy]", it.Flags)
	}
}

func TestParseMKVAudioTracksAndForcedSubtitle(t *testing.T) {
	it, err := ingest.Parse("c.mkv", 10, 20, fixture(t, "c"))
	if err != nil {
		t.Fatal(err)
	}
	if len(it.Audio) != 2 || it.Audio[0].Channels != 6 || it.Audio[1].Channels != 1 || it.Audio[1].Index != 1 {
		t.Fatalf("audio = %+v", it.Audio)
	}
	if len(it.Subtitles) != 1 || !it.Subtitles[0].Forced || it.Subtitles[0].Codec != "subrip" {
		t.Fatalf("subtitles = %+v", it.Subtitles)
	}
	if it.FPS != 24 {
		t.Fatalf("fps = %v", it.FPS)
	}
}

// mutate edits a fixture's JSON to build cases the synthetic clips cannot produce.
func mutate(t *testing.T, name string, f func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(fixture(t, name), &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	b, _ := json.Marshal(m)
	return b
}

func video(m map[string]any) map[string]any {
	for _, s := range m["streams"].([]any) {
		if s := s.(map[string]any); s["codec_type"] == "video" {
			return s
		}
	}
	return nil
}

func TestParseFlagsHDRInterlacedVFR(t *testing.T) {
	data := mutate(t, "a", func(m map[string]any) {
		v := video(m)
		v["color_transfer"] = "smpte2084"
		v["field_order"] = "tt"
		v["avg_frame_rate"] = "24/1" // r_frame_rate stays 30/1
	})
	it, err := ingest.Parse("x.mp4", 1, 1, data)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{library.FlagVFR, library.FlagInterlaced, library.FlagHDR}
	if !reflect.DeepEqual(it.Flags, want) {
		t.Fatalf("flags = %v, want %v", it.Flags, want)
	}
	if it.FPS != 24 {
		t.Fatalf("fps = %v, want the average rate 24", it.FPS)
	}
}

func TestParseCreditsFromChapters(t *testing.T) {
	data := mutate(t, "a", func(m map[string]any) {
		m["chapters"] = []any{
			map[string]any{"start_time": "0.0", "end_time": "10.0", "tags": map[string]any{"title": "Intro"}},
			map[string]any{"start_time": "12.0", "end_time": "14.0", "tags": map[string]any{"title": "Mid Credits"}},
			map[string]any{"start_time": "18.0", "end_time": "20.0", "tags": map[string]any{"title": "End credits"}},
		}
	})
	it, err := ingest.Parse("x.mp4", 1, 1, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(it.Credits) != 2 {
		t.Fatalf("credits = %+v, want 2 segments", it.Credits)
	}
	if c := it.Credits[0]; c.Start != 12 || c.End == nil || *c.End != 14 {
		t.Fatalf("first segment = %+v, want 12..14", c)
	}
	if c := it.Credits[1]; c.Start != 18 || c.End != nil {
		t.Fatalf("last segment = %+v, want 18..end", c)
	}
}

func TestParseRejectsFileWithoutVideo(t *testing.T) {
	data := mutate(t, "a", func(m map[string]any) {
		m["streams"] = []any{map[string]any{"codec_type": "audio", "codec_name": "aac"}}
	})
	if _, err := ingest.Parse("x.mp3", 1, 1, data); err == nil {
		t.Fatal("want an error for a file without video")
	}
}
