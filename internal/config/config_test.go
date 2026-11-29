package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/config"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "channel.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const minimal = `
channel: main
archive: /mnt/archive
library: /var/lib/library.db
state: /var/lib/main/state.db
workdir: /var/lib/main/work
output: ` + "%s" + `
`

func TestLoadFullFile(t *testing.T) {
	t.Setenv("SRT_KEY", "s3cret")
	p := write(t, strings.Replace(minimal, "%s", "srt://host:9000?streamid=${SRT_KEY}", 1)+`
encode:
  width: 1280
  height: 720
  video_kbps: 3000
playlist:
  - films/a.mkv
  - films/b.mkv
checkpoint_every: 10s
`)
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Output != "srt://host:9000?streamid=s3cret" {
		t.Fatalf("output = %q, want the variable expanded", c.Output)
	}
	if c.Encode.Width != 1280 || c.Encode.VideoKbps != 3000 || c.Encode.FPS != 0 {
		t.Fatalf("encode = %+v", c.Encode)
	}
	if len(c.Playlist) != 2 || c.CheckpointEvery != 10*time.Second {
		t.Fatalf("playlist/checkpoint = %v / %v", c.Playlist, c.CheckpointEvery)
	}
}

func TestOutputsAndTheSingleOutputShorthand(t *testing.T) {
	base := strings.Replace(minimal, "output: %s\n", "", 1)
	one, err := config.Load(write(t, base+"output: /o.ts\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := one.AllOutputs(); len(got) != 1 || got[0].Name != "main" || got[0].URL != "/o.ts" {
		t.Fatalf("shorthand = %+v", got)
	}

	t.Setenv("TWITCH_KEY", "live_1")
	many, err := config.Load(write(t, base+`outputs:
  - name: twitch
    url: rtmp://live.twitch.tv/app/${TWITCH_KEY}
  - name: low
    url: srt://h:1
    format: mpegts
    encode: {width: 1280, height: 720, video_kbps: 3000}
`))
	if err != nil {
		t.Fatal(err)
	}
	got := many.AllOutputs()
	if len(got) != 2 || got[0].URL != "rtmp://live.twitch.tv/app/live_1" || got[1].Encode == nil || got[1].Encode.Width != 1280 {
		t.Fatalf("outputs = %+v", got)
	}
}

func TestOutputsAreValidated(t *testing.T) {
	base := strings.Replace(minimal, "output: %s\n", "", 1)
	for name, tail := range map[string]string{
		"neither":     "",
		"both":        "output: /o.ts\noutputs:\n  - {name: a, url: /a.ts}\n",
		"no name":     "outputs:\n  - {url: /a.ts}\n",
		"bad name":    "outputs:\n  - {name: \"a/b\", url: /a.ts}\n",
		"duplicate":   "outputs:\n  - {name: a, url: /a.ts}\n  - {name: a, url: /b.ts}\n",
		"no url":      "outputs:\n  - {name: a}\n",
		"unknown fmt": "outputs:\n  - {name: a, url: /a.ts, format: mp4}\n",
	} {
		if _, err := config.Load(write(t, base+tail)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestLoadRejectsMissingRequiredFields(t *testing.T) {
	_, err := config.Load(write(t, "channel: main\n"))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, f := range []string{"archive", "library", "state", "workdir", "output (or outputs)"} {
		if !strings.Contains(err.Error(), f+" is required") {
			t.Errorf("error %q lacks %s", err, f)
		}
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	if _, err := config.Load(write(t, strings.Replace(minimal, "%s", "/o.ts", 1)+"typo_key: 1\n")); err == nil {
		t.Fatal("want an error for an unknown key")
	}
}

func TestLoadRejectsUnsetVariables(t *testing.T) {
	_, err := config.Load(write(t, strings.Replace(minimal, "%s", "srt://h?streamid=${NOPE_NOT_SET}", 1)))
	if err == nil || !strings.Contains(err.Error(), "NOPE_NOT_SET") {
		t.Fatalf("err = %v, want it to name the variable", err)
	}
}

func TestAPIListenMustBeLoopback(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:8080": true, "localhost:8080": true, "[::1]:8080": true,
		"0.0.0.0:8080": false, "192.168.1.5:8080": false, ":8080": false, "nonsense": false,
	} {
		_, err := config.Load(write(t, strings.Replace(minimal, "%s", "/o.ts", 1)+"api:\n  listen: \""+addr+"\"\n"))
		if (err == nil) != ok {
			t.Errorf("listen %q: err = %v, want ok=%v", addr, err, ok)
		}
	}
}

func TestSocketPathDefaultsToTheWorkDir(t *testing.T) {
	c, err := config.Load(write(t, strings.Replace(minimal, "%s", "/o.ts", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.SocketPath(); got != "/var/lib/main/work/control.sock" {
		t.Fatalf("socket = %q", got)
	}
}

func TestVotingSettingsFromTheFile(t *testing.T) {
	c, err := config.Load(write(t, strings.Replace(minimal, "%s", "/o.ts", 1)+`
voting:
  skip:
    enabled: true
    window: 5m
    min_votes: 4
  next:
    enabled: true
    candidates: 7
`))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Voting.WithDefaults()
	if !s.Skip.Enabled || time.Duration(s.Skip.Window) != 5*time.Minute || s.Skip.MinVotes != 4 || s.Skip.Ratio != 0.6 || !s.Next.Enabled || s.Next.Candidates != 7 {
		t.Fatalf("voting = %+v: named fields kept, the rest defaulted", s)
	}
	if _, err := config.Load(write(t, strings.Replace(minimal, "%s", "/o.ts", 1)+"voting:\n  skip:\n    ratio: 3\n")); err == nil {
		t.Fatal("want an error for ratio 3")
	}
}
