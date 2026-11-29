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

func TestLoadRejectsMissingRequiredFields(t *testing.T) {
	_, err := config.Load(write(t, "channel: main\n"))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, f := range []string{"archive", "library", "state", "workdir", "output"} {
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
