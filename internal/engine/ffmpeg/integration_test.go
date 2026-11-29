package ffmpeg

import (
	"context"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

// Runs the real pipeline (ffmpeg with NVENC) over the spike clips:
//   FFMPEG_INTEGRATION=1 MEDIA_DIR=~/spike/media go test -run Integration -v ./internal/engine/ffmpeg
// MEDIA_DIR needs a.mp4, b.avi and c.mkv (see spike/gen.sh).

func packetTimes(t *testing.T, file, stream string) []float64 {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", stream, "-show_entries",
		"packet=pts_time", "-of", "csv=p=0", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	var ts []float64
	for _, l := range strings.Fields(string(out)) {
		if f, err := strconv.ParseFloat(strings.TrimSuffix(l, ","), 64); err == nil {
			ts = append(ts, f)
		}
	}
	sort.Float64s(ts)
	return ts
}

func TestIntegrationSpikePlaylist(t *testing.T) {
	if os.Getenv("FFMPEG_INTEGRATION") != "1" {
		t.Skip("set FFMPEG_INTEGRATION=1 on a host with ffmpeg + NVENC")
	}
	media := os.Getenv("MEDIA_DIR")
	dir := t.TempDir()
	out := filepath.Join(dir, "out.ts")
	eng, err := New(Config{WorkDir: filepath.Join(dir, "work")})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	copied := make(chan struct{})
	go func() { io.Copy(file, eng.Streams()[0]); file.Close(); close(copied) }()
	items := []engine.Item{
		{ID: "a", Path: filepath.Join(media, "a.mp4"), Duration: 20 * time.Second},
		{ID: "b", Path: filepath.Join(media, "b.avi"), Duration: 20 * time.Second},
		{ID: "c", Path: filepath.Join(media, "c.mkv"), Duration: 20 * time.Second, AudioTrack: 1, BurnSubtitle: true},
	}
	ctx := context.Background()
	eng.Load(ctx, items[0])
	eng.Enqueue(ctx, items[1])

	var got []string
	skipped := make(chan struct{})
	deadline := time.After(90 * time.Second)
loop:
	for {
		select {
		case ev := <-eng.Events():
			got = append(got, eventName(ev.Kind)+" "+ev.Item.ID)
			switch {
			case ev.Kind == engine.ItemFailed:
				t.Fatalf("item failed: %v", ev.Err)
			case ev.Kind == engine.ItemStarted && ev.Item.ID == "b":
				eng.Enqueue(ctx, items[2])
				go func() { // skip b after 8 s: the cold start of c must not break the stream
					time.Sleep(8 * time.Second)
					eng.Skip(ctx)
					close(skipped)
				}()
			case ev.Kind == engine.ItemEnded && ev.Item.ID == "c":
				break loop
			}
		case <-deadline:
			t.Fatalf("timeout, events so far: %v", got)
		}
	}
	select {
	case <-skipped:
	default:
		t.Fatal("skip never happened")
	}
	time.Sleep(time.Second) // a little filler after the last Item
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	<-copied
	t.Logf("events: %v", got)

	for _, s := range []struct {
		stream string
		step   float64
	}{{"v:0", 1.0 / 30}, {"a:0", 1024.0 / 48000}} {
		ts := packetTimes(t, out, s.stream)
		if len(ts) < 100 {
			t.Fatalf("%s: only %d packets", s.stream, len(ts))
		}
		worst := 0.0
		for i := 1; i < len(ts); i++ {
			worst = math.Max(worst, math.Abs(ts[i]-ts[i-1]-s.step))
		}
		t.Logf("%s: %d packets, span %.2fs, worst deviation from the nominal step %.1f ms", s.stream, len(ts), ts[len(ts)-1]-ts[0], worst*1000)
		if worst > s.step*0.6 {
			t.Errorf("%s: gap or overlap in the output timestamps (%.1f ms)", s.stream, worst*1000)
		}
	}
}
