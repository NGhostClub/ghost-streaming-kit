package ffmpeg

import (
	"context"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

func eventName(k engine.EventKind) string {
	return map[engine.EventKind]string{engine.ItemStarted: "started", engine.ItemEnded: "ended", engine.ItemFailed: "failed"}[k]
}

// item is 2 s long, so 60 frames; the marker byte is the first letter of the file name.
func item(id string) engine.Item {
	return engine.Item{ID: id, Path: "/media/" + id + ".mkv", Duration: 2 * time.Second}
}

const black = 0x10 // first byte of a black frame; filler audio is 0x00

func TestItemsPlayBackToBackWithFillerAfterwards(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.eng.Load(ctx, item("a")); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Enqueue(ctx, item("b")); err != nil {
		t.Fatal(err)
	}
	r.expect("started", "a")
	r.expect("ended", "a")
	r.expect("started", "b")
	r.expect("ended", "b")
	time.Sleep(100 * time.Millisecond) // let some filler through

	video, audio := r.finish()
	// 'a' = 0x61, 'b' = 0x62; leading filler before the first Item, trailing filler after the last
	check := func(name string, runs []run, filler byte) {
		t.Helper()
		var items []run
		for _, ru := range runs {
			if ru.Marker == 'a' || ru.Marker == 'b' {
				items = append(items, ru)
			} else if ru.Marker != filler {
				t.Fatalf("%s: unexpected marker %#x in %v", name, ru.Marker, runs)
			}
		}
		if want := []run{{'a', 60}, {'b', 60}}; !reflect.DeepEqual(items, want) {
			t.Fatalf("%s runs = %v, want %v", name, items, want)
		}
	}
	check("video", video, black)
	check("audio", audio, 0x00)

	// the two Items are adjacent: nothing was inserted between them
	for _, runs := range [][]run{video, audio} {
		for i, ru := range runs {
			if ru.Marker == 'a' && (i+1 >= len(runs) || runs[i+1].Marker != 'b') {
				t.Fatalf("a is not directly followed by b: %v", runs)
			}
		}
	}
}

func TestSkipCutsBothStreamsToTheSameLength(t *testing.T) {
	r := newRig(t, "HELPER_DECODER_DELAY=5ms") // 60 frames take 300 ms, enough to skip in the middle
	ctx := context.Background()
	r.eng.Load(ctx, item("a"))
	r.eng.Enqueue(ctx, item("b"))
	r.expect("started", "a")
	time.Sleep(100 * time.Millisecond)
	if err := r.eng.Skip(ctx); err != nil {
		t.Fatal(err)
	}
	r.expect("ended", "a")
	r.expect("started", "b")
	r.expect("ended", "b")

	video, audio := r.finish()
	count := func(runs []run, m byte) (n int) {
		for _, ru := range runs {
			if ru.Marker == m {
				n += ru.N
			}
		}
		return
	}
	cutV := count(video, 'a') + count(video, black)
	cutA := count(audio, 'a') + count(audio, 0x00)
	if count(video, 'a') == 0 || count(video, 'a') >= 60 {
		t.Fatalf("a played %d frames, want a partial item", count(video, 'a'))
	}
	// leading and trailing filler are in these counts too, so compare what follows 'a' up to 'b'
	between := func(runs []run, pad byte) int {
		n, seen := 0, false
		for _, ru := range runs {
			switch {
			case ru.Marker == 'b':
				return n
			case ru.Marker == 'a':
				seen, n = true, n+ru.N
			case seen && ru.Marker == pad:
				n += ru.N
			}
		}
		return n
	}
	// a writer can be one frame past the cut when the skip lands, so allow one unit (33 ms)
	if v, a := between(video, black), between(audio, 0x00); v-a > 1 || a-v > 1 {
		t.Fatalf("after the skip video has %d units and audio %d: %v / %v (cut %d/%d)", v, a, video, audio, cutV, cutA)
	}
	if count(video, 'b') != 60 || count(audio, 'b') != 60 {
		t.Fatalf("b = %d/%d units, want 60", count(video, 'b'), count(audio, 'b'))
	}
}

func TestEnqueueReplacesThePendingItem(t *testing.T) {
	r := newRig(t, "HELPER_DECODER_DELAY=5ms")
	ctx := context.Background()
	r.eng.Load(ctx, item("a"))
	r.expect("started", "a")
	r.eng.Enqueue(ctx, item("b"))
	r.eng.Enqueue(ctx, item("c")) // replaces b before the next decoder is committed
	r.expect("ended", "a")
	r.expect("started", "c")
	r.expect("ended", "c")
	video, _ := r.finish()
	for _, ru := range video {
		if ru.Marker == 'b' {
			t.Fatalf("b must not have played: %v", video)
		}
	}
}

func TestFailedItemIsReportedAndPlaybackContinues(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.eng.Load(ctx, item("bad"))
	r.eng.Enqueue(ctx, item("b"))
	select {
	case ev := <-r.eng.Events():
		if ev.Kind != engine.ItemFailed || ev.Item.ID != "bad" || ev.Err == nil || !strings.Contains(ev.Err.Error(), "moov atom not found") {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no ItemFailed")
	}
	r.expect("started", "b")
	r.expect("ended", "b")
	r.finish()
}

func TestStatusReportsTheCurrentItem(t *testing.T) {
	r := newRig(t, "HELPER_DECODER_DELAY=5ms")
	r.eng.Load(context.Background(), item("a"))
	r.expect("started", "a")
	deadline := time.Now().Add(5 * time.Second)
	for r.eng.Status().Position == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	st := r.eng.Status()
	if st.Current == nil || st.Current.ID != "a" || st.Position <= 0 {
		t.Fatalf("status = %+v", st)
	}
	r.finish()
}

func TestDecoderArgs(t *testing.T) {
	c := Config{Encode: DefaultEncode()}
	it := engine.Item{Path: "/m/it's: a, film.mkv", AudioTrack: 1, Offset: 90 * time.Second, GainDB: 5.8, BurnSubtitle: true, SubtitleIndex: 2}
	got := strings.Join(decoderArgs(&c, it, 600, 3), " ")
	for _, want := range []string{
		"-ss 90.000000 -i /m/it's: a, film.mkv",
		"-t 20.000000",
		"-map 0:a:1",
		"pad=1920:1080:(ow-iw)/2:(oh-ih)/2",
		"fps=30",
		"setpts=PTS+90.000000/TB,subtitles='/m/it'\\''s: a, film.mkv':si=2,setpts=PTS-STARTPTS",
		"volume=5.8dB,alimiter=limit=0.89,aresample=48000",
		"pipe:1", "pipe:3",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("args lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(strings.Join(decoderArgs(&c, engine.Item{Path: "/m/a.mkv"}, 30, 3), " "), "volume") {
		t.Error("an Item without gain must not get a volume filter")
	}
}

func TestEncoderArgs(t *testing.T) {
	c := Config{Encode: DefaultEncode(), Font: "/f.ttf"}
	got := strings.Join(encoderArgs(&c, "/w/v.fifo", "/w/a.fifo", "/w/overlay.txt", "/w/bottom.txt"), " ")
	for _, want := range []string{
		"-probesize 32 -analyzeduration 0 -i /w/v.fifo", "-probesize 32 -analyzeduration 0 -i /w/a.fifo",
		"-vf drawtext=", "textfile='/w/overlay.txt':reload=1:expansion=none:x=15:y=15:fontsize=38:",
		"textfile='/w/bottom.txt':reload=1:expansion=none:x=15:y=h-th-15:fontsize=38:", "h264_nvenc", "-rc cbr -b:v 6000k",
		"-g 60", "-f mpegts pipe:1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("args lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "filter_complex") || strings.Contains(got, "-map") {
		t.Errorf("a single rendition needs no filter graph or maps:\n%s", got)
	}
}

func TestEncoderArgsWithExtraRenditions(t *testing.T) {
	low := Encode{Width: 1280, Height: 720, FPS: 30, VideoKbps: 3000, Preset: "p4", AudioKbps: 128, SampleRate: 48000}
	slow := Encode{Width: 854, Height: 480, FPS: 15, VideoKbps: 1200, Preset: "p4", AudioKbps: 96, SampleRate: 48000}
	c := Config{Encode: DefaultEncode(), Extra: []Encode{low, slow}, Font: "/f.ttf"}
	got := strings.Join(encoderArgs(&c, "/w/v.fifo", "/w/a.fifo", "/w/o.txt", "/w/b.txt"), " ")
	for _, want := range []string{
		"-filter_complex [0:v]drawtext=", "split=3[b0][b1][b2]",
		";[b0]null[v0]", ";[b1]scale=1280:720:flags=bicubic[v1]", ";[b2]scale=854:480:flags=bicubic,fps=15[v2]",
		"-map [v0] -map 1:a", "-map [v1] -map 1:a", "-map [v2] -map 1:a",
		"-b:v 6000k", "-b:v 3000k", "-b:v 1200k", "-b:a 128k", "-g 30",
		"-f mpegts pipe:1", "-f mpegts pipe:3", "-f mpegts pipe:4",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("args lack %q:\n%s", want, got)
		}
	}
}

func TestOverlayFontScalesWithTheFrameWidth(t *testing.T) {
	c := Config{Encode: Encode{Width: 1280, Height: 720, FPS: 30, VideoKbps: 3500, Preset: "p4", AudioKbps: 128, SampleRate: 48000}, Font: "/f.ttf"}
	if got := strings.Join(encoderArgs(&c, "/v", "/a", "/o", "/b"), " "); !strings.Contains(got, "fontsize=25:") {
		t.Errorf("720p: want fontsize=25 (width/50):\n%s", got)
	}
	c.Encode.Width = 320
	if got := strings.Join(encoderArgs(&c, "/v", "/a", "/o", "/b"), " "); !strings.Contains(got, "fontsize=16:") {
		t.Errorf("tiny frame: want the minimum fontsize 16:\n%s", got)
	}
}

func TestStreamsMatchRenditions(t *testing.T) {
	dir := t.TempDir()
	extra := Encode{Width: 8, Height: 8, FPS: 15, VideoKbps: 50, Preset: "p4", AudioKbps: 32, SampleRate: helperRate}
	eng, err := New(Config{
		Encode: Encode{Width: helperW, Height: helperH, FPS: helperFPS, VideoKbps: 100, Preset: "p4", AudioKbps: 64, SampleRate: helperRate},
		Extra:  []Encode{extra}, WorkDir: dir,
		FFmpeg: []string{os.Args[0], "-test.run=TestHelperProcess", "--"}, Env: []string{"GO_WANT_HELPER=1", "HELPER_STALL=1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(eng.Streams()); n != 2 {
		t.Fatalf("streams = %d, want one per rendition (2)", n)
	}
	eng.Close()
}

func TestConfigRejectsBadEncode(t *testing.T) {
	bad := Encode{Width: 1920, Height: 1080, FPS: 29, SampleRate: 48000}
	if _, err := New(Config{Encode: bad, WorkDir: "w"}); err == nil {
		t.Fatal("want an error when the sample rate is not a multiple of fps")
	}
	ok := DefaultEncode()
	for name, x := range map[string]Encode{
		"odd size":          {Width: 1279, Height: 720, FPS: 30, SampleRate: 48000},
		"other sample rate": {Width: 1280, Height: 720, FPS: 30, SampleRate: 44100},
		"faster than main":  {Width: 1280, Height: 720, FPS: 60, SampleRate: 48000},
	} {
		if _, err := New(Config{Encode: ok, Extra: []Encode{x}, WorkDir: "w"}); err == nil {
			t.Errorf("%s: want an error for the extra rendition", name)
		}
	}
}

func TestCloseReturnsEvenIfTheEncoderStoppedReading(t *testing.T) {
	r := newRig(t, "HELPER_STALL=1")
	r.eng.Load(context.Background(), item("a"))
	r.expect("started", "a")
	time.Sleep(200 * time.Millisecond) // the writers fill the FIFOs and block

	done := make(chan error, 1)
	go func() { done <- r.eng.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Close hung on a writer blocked in a FIFO")
	}
}

func TestCloseIsNotHeldUpByOtherChildProcesses(t *testing.T) {
	r := newRig(t)
	r.eng.Load(context.Background(), item("a"))
	r.expect("started", "a")
	// an Output's ffmpeg is started after the engine and lives on; it must not inherit the FIFOs
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { child.Process.Kill(); child.Wait() }()

	start := time.Now()
	r.finish() // reads the encoder's stats, which it writes only after it saw EOF on both FIFOs
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("Close took %v: the encoder waited for a process that kept a FIFO open", took)
	}
}

func slateEngine(t *testing.T, slate string) *Engine {
	t.Helper()
	eng, err := New(Config{
		Encode:  Encode{Width: helperW, Height: helperH, FPS: helperFPS, VideoKbps: 100, Preset: "p4", AudioKbps: 64, SampleRate: helperRate},
		WorkDir: t.TempDir(),
		FFmpeg:  []string{os.Args[0], "-test.run=TestHelperProcess", "--"},
		Env:     []string{"GO_WANT_HELPER=1"},
		Slate:   slate,
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestSlateShowsOnlyAfterTheChannelHasBeenIdle(t *testing.T) {
	e := slateEngine(t, "/media/s.png")
	if len(e.slate) != helperW*helperH*3/2 || e.slate[0] != 's' {
		t.Fatalf("slate frame = %#x (len %d), want the image", e.slate[0], len(e.slate))
	}
	if got := e.fillerFrame(0); got[0] != black {
		t.Fatalf("first filler frame %#x, want black", got[0])
	}
	if got := e.fillerFrame(helperFPS*2 - 1); got[0] != black {
		t.Fatalf("filler just before the threshold %#x, want black", got[0])
	}
	if got := e.fillerFrame(helperFPS * 2); got[0] != 's' {
		t.Fatalf("filler after the threshold %#x, want the slate", got[0])
	}
}

func TestBrokenSlateFallsBackToBlack(t *testing.T) {
	e := slateEngine(t, "/media/bad.png")
	if got := e.fillerFrame(1000); got[0] != black {
		t.Fatalf("filler frame %#x, want black", got[0])
	}
}

func TestNoSlateKeepsBlack(t *testing.T) {
	if got := slateEngine(t, "").fillerFrame(1000); got[0] != black {
		t.Fatalf("filler frame %#x, want black", got[0])
	}
}
