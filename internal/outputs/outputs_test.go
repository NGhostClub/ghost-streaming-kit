package outputs

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The pushers are tested against stand-ins for ffmpeg: the test binary re-executes itself and
// acts by the base name of the output file: stuck* never reads stdin, flaky* dies after 3000
// bytes in its first two runs, everything else copies stdin to the file.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	out := args[len(args)-1]
	base := filepath.Base(out)
	switch {
	case strings.HasPrefix(base, "stuck"):
		time.Sleep(time.Hour)
	case strings.HasPrefix(base, "flaky"):
		runs := 0
		if b, err := os.ReadFile(out + ".runs"); err == nil {
			runs, _ = strconv.Atoi(string(b))
		}
		runs++
		os.WriteFile(out+".runs", []byte(strconv.Itoa(runs)), 0o644)
		f, _ := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if runs <= 2 {
			io.CopyN(f, os.Stdin, 3000)
			os.Exit(1)
		}
		io.Copy(f, os.Stdin)
	default:
		f, _ := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		io.Copy(f, os.Stdin)
	}
	os.Exit(0)
}

func helperConfig() Config {
	return Config{
		FFmpeg:     []string{os.Args[0], "-test.run=TestHelperProcess", "--"},
		Env:        []string{"GO_WANT_HELPER=1"},
		BackoffMin: 20 * time.Millisecond,
		BackoffMax: 50 * time.Millisecond,
		// short, so an output that stops reading is noticed within the test
		StallTimeout: 300 * time.Millisecond,
		FlushTimeout: 300 * time.Millisecond,
	}
}

// stream is n TS packets, each tagged with its index so order and loss are visible.
func stream(n int) []byte {
	var b bytes.Buffer
	for i := 0; i < n; i++ {
		p := bytes.Repeat([]byte{byte(i)}, tsPacket)
		p[0] = 0x47
		b.Write(p)
	}
	return b.Bytes()
}

// feed writes data to w in odd-sized pieces, pausing between them, then ends the stream.
func feed(w io.WriteCloser, data []byte, pause time.Duration) {
	for len(data) > 0 {
		n := min(1000, len(data))
		w.Write(data[:n])
		data = data[n:]
		time.Sleep(pause)
	}
	w.Close()
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEveryOutputGetsTheWholeStreamOfItsRendition(t *testing.T) {
	dir := t.TempDir()
	f := New(helperConfig(), []Spec{
		{Name: "a", URL: filepath.Join(dir, "a.ts"), Rendition: 0},
		{Name: "b", URL: filepath.Join(dir, "b.ts"), Rendition: 0},
		{Name: "small", URL: filepath.Join(dir, "small.ts"), Rendition: 1},
	})
	main, small := stream(300), stream(50)
	r0, w0 := io.Pipe()
	r1, w1 := io.Pipe()
	go feed(w0, main, 0)
	go feed(w1, small, 0)

	if err := f.Run(context.Background(), []io.Reader{r0, r1}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.ts", "b.ts"} {
		if !bytes.Equal(read(t, filepath.Join(dir, name)), main) {
			t.Errorf("%s differs from the main rendition", name)
		}
	}
	if !bytes.Equal(read(t, filepath.Join(dir, "small.ts")), small) {
		t.Error("small.ts differs from the small rendition")
	}
	for _, s := range f.Status() {
		if s.State != Stopped || s.Restarts != 0 || s.Dropped != 0 {
			t.Errorf("status %+v, want stopped without restarts or drops", s)
		}
	}
}

func TestAFailingOutputReconnectsWhileTheOthersKeepGoing(t *testing.T) {
	dir := t.TempDir()
	f := New(helperConfig(), []Spec{
		{Name: "good", URL: filepath.Join(dir, "good.ts")},
		{Name: "flaky", URL: filepath.Join(dir, "flaky.ts")},
	})
	data := stream(2000)
	r, w := io.Pipe()
	go feed(w, data, time.Millisecond) // long enough for two failures and their backoff

	if err := f.Run(context.Background(), []io.Reader{r}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, filepath.Join(dir, "good.ts")), data) {
		t.Error("the healthy output lost data because another one kept failing")
	}
	var flaky Status
	for _, s := range f.Status() {
		if s.Name == "flaky" {
			flaky = s
		}
	}
	// how the failure shows depends on timing: the exit status, or a write to the dead pipe first
	if flaky.Restarts < 2 || (!strings.Contains(flaky.LastError, "exit status 1") && !strings.Contains(flaky.LastError, "broken pipe")) {
		t.Fatalf("flaky = %+v, want at least 2 restarts and the reason", flaky)
	}
	got := read(t, filepath.Join(dir, "flaky.ts"))
	if len(got) <= 6000 {
		t.Fatalf("flaky.ts has %d bytes, want it to receive the stream again after reconnecting", len(got))
	}
	if !bytes.HasSuffix(data, got[len(got)-tsPacket*10:]) {
		t.Error("after reconnecting the output must be fed the live stream up to its end")
	}
}

func TestASlowOutputDropsDataInsteadOfStallingTheOthers(t *testing.T) {
	cfg := helperConfig()
	cfg.QueueChunks = 4
	dir := t.TempDir()
	f := New(cfg, []Spec{
		{Name: "good", URL: filepath.Join(dir, "good.ts")},
		{Name: "stuck", URL: filepath.Join(dir, "stuck.ts")},
	})
	data := stream(4000)
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- f.Run(context.Background(), []io.Reader{r}) }()

	start := time.Now()
	feed(w, data, 0) // never waits for the stuck output
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run hung behind an output that does not read")
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	var stuck Status
	for _, s := range f.Status() {
		if s.Name == "stuck" {
			stuck = s
		}
	}
	if stuck.Dropped == 0 {
		t.Fatalf("stuck = %+v, want it to have dropped chunks", stuck)
	}
	if len(read(t, filepath.Join(dir, "good.ts"))) == 0 {
		t.Fatal("the healthy output got nothing")
	}
}

func TestAnOutputThatStopsReadingIsRestarted(t *testing.T) {
	dir := t.TempDir()
	f := New(helperConfig(), []Spec{{Name: "stuck", URL: filepath.Join(dir, "stuck.ts")}})
	r, w := io.Pipe()
	go feed(w, stream(4000), time.Millisecond) // more than a pipe holds, slowly enough for no drops

	if err := f.Run(context.Background(), []io.Reader{r}); err != nil {
		t.Fatal(err)
	}
	s := f.Status()[0]
	if s.Restarts == 0 || !strings.Contains(s.LastError, "stopped reading") {
		t.Fatalf("status = %+v, want restarts and the reason", s)
	}
}

func TestCancelStopsTheOutputs(t *testing.T) {
	dir := t.TempDir()
	f := New(helperConfig(), []Spec{{Name: "stuck", URL: filepath.Join(dir, "stuck.ts")}})
	r, w := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx, []io.Reader{r}) }()
	go w.Write(stream(10))
	time.Sleep(300 * time.Millisecond)
	cancel()
	w.Close() // the encoder going away ends the source
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestUnknownRenditionIsRejected(t *testing.T) {
	f := New(helperConfig(), []Spec{{Name: "x", URL: "/tmp/x.ts", Rendition: 3}})
	if err := f.Run(context.Background(), []io.Reader{strings.NewReader("")}); err == nil {
		t.Fatal("want an error for a rendition that does not exist")
	}
}

func TestFormatsAndArguments(t *testing.T) {
	for u, want := range map[string]string{
		"rtmp://live.twitch.tv/app/key": "flv", "rtmps://a.rtmps.youtube.com:443/live2/k": "flv",
		"srt://host:9000?mode=caller": "mpegts", "/var/out.ts": "mpegts", "udp://127.0.0.1:1234": "mpegts",
	} {
		if got := DefaultFormat(u); got != want {
			t.Errorf("DefaultFormat(%q) = %s, want %s", u, got, want)
		}
	}
	flv := strings.Join(pushArgs(Spec{URL: "rtmp://h/app/k", Format: "flv"}), " ")
	for _, want := range []string{"-i pipe:0 -c copy", "-bsf:a aac_adtstoasc", "-f flv rtmp://h/app/k"} {
		if !strings.Contains(flv, want) {
			t.Errorf("flv args lack %q: %s", want, flv)
		}
	}
	ts := strings.Join(pushArgs(Spec{URL: "srt://h:1", Format: "mpegts"}), " ")
	if strings.Contains(ts, "aac_adtstoasc") || !strings.HasSuffix(ts, "-f mpegts srt://h:1") {
		t.Errorf("mpegts args: %s", ts)
	}
}

func TestRedactHidesStreamKeys(t *testing.T) {
	for _, tc := range []struct{ url, text string }{
		{"rtmp://live.twitch.tv/app/live_123456_abcdef", "Error opening output rtmp://live.twitch.tv/app/live_123456_abcdef: Broken pipe"},
		{"srt://portal:9710?streamid=publish:main&passphrase=s3cretpass", "Connection to srt://portal:9710?streamid=publish:main&passphrase=s3cretpass failed"},
		{"rtmps://a.rtmps.youtube.com:443/live2/abcd-1234-efgh", "path /live2/abcd-1234-efgh not accepted; key abcd-1234-efgh"},
	} {
		got := redact(tc.text, tc.url)
		for _, secret := range []string{"live_123456_abcdef", "s3cretpass", "abcd-1234-efgh"} {
			if strings.Contains(got, secret) {
				t.Errorf("%q still shows %q", got, secret)
			}
		}
		if !strings.Contains(got, "***") {
			t.Errorf("%q was not redacted", got)
		}
	}
	if got := redact("Broken pipe", "rtmp://h/app/key12345"); got != "Broken pipe" {
		t.Errorf("an unrelated message changed: %q", got)
	}
}

func TestOneLine(t *testing.T) {
	if got := oneLine("first\nsecond  line\n\nthird"); got != "first | second line | third" {
		t.Fatalf("got %q", got)
	}
	if got := oneLine(strings.Repeat("x", 500)); len([]rune(got)) != 241 || !strings.HasSuffix(got, "…") {
		t.Fatalf("long message = %d runes", len([]rune(got)))
	}
}
