package ffmpeg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The engine is tested against stand-ins for ffmpeg: the test binary re-executes itself (see
// TestHelperProcess). A "decoder" writes frames and audio units filled with a marker byte taken
// from the file name; the "encoder" reads both FIFOs and records runs of equal marker bytes.

const (
	helperW, helperH, helperFPS, helperRate = 16, 16, 30, 48000
)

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
	if has(args, "-framerate") {
		helperEncoder(args)
	} else {
		helperDecoder(args)
	}
	os.Exit(0)
}

func has(args []string, s string) bool {
	for _, a := range args {
		if a == s {
			return true
		}
	}
	return false
}

func after(args []string, flag string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func helperDecoder(args []string) {
	file := after(args, "-i")
	if strings.Contains(file, "bad") {
		fmt.Fprintln(os.Stderr, "moov atom not found")
		os.Exit(1)
	}
	marker := filepath.Base(file)[0]
	if has(args, "-frames:v") { // slate rendering: one frame
		os.Stdout.Write(bytes.Repeat([]byte{marker}, helperW*helperH*3/2))
		return
	}
	secs, _ := strconv.ParseFloat(after(args, "-t"), 64)
	n := int(secs*helperFPS + 0.5)
	delay, _ := time.ParseDuration(os.Getenv("HELPER_DECODER_DELAY"))
	audio := os.NewFile(3, "audio")
	v := bytes.Repeat([]byte{marker}, helperW*helperH*3/2)
	a := bytes.Repeat([]byte{marker}, helperRate/helperFPS*4)
	for i := 0; i < n; i++ {
		if _, err := os.Stdout.Write(v); err != nil {
			return
		}
		if _, err := audio.Write(a); err != nil {
			return
		}
		time.Sleep(delay)
	}
}

type run struct {
	Marker byte
	N      int
}

func helperEncoder(args []string) {
	if os.Getenv("HELPER_STALL") == "1" {
		time.Sleep(2 * time.Second) // an encoder that stopped reading its inputs
		return
	}
	var ins []string
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-i" {
			ins = append(ins, args[i+1])
		}
	}
	unit := []int{helperW * helperH * 3 / 2, helperRate / helperFPS * 4}
	runs := make([][]run, 2)
	var wg sync.WaitGroup
	for k := range ins {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := os.Open(ins[k])
			if err != nil {
				return
			}
			buf := make([]byte, unit[k])
			for {
				if _, err := io.ReadFull(f, buf); err != nil {
					return
				}
				if n := len(runs[k]); n > 0 && runs[k][n-1].Marker == buf[0] {
					runs[k][n-1].N++
				} else {
					runs[k] = append(runs[k], run{buf[0], 1})
				}
			}
		}()
	}
	wg.Wait()
	out, _ := json.Marshal(runs)
	os.WriteFile(os.Getenv("HELPER_STATS"), out, 0o644)
}

type rig struct {
	t     *testing.T
	eng   *Engine
	stats string
}

func newRig(t *testing.T, env ...string) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, stats: filepath.Join(dir, "stats.json")}
	eng, err := New(Config{
		Encode:  Encode{Width: helperW, Height: helperH, FPS: helperFPS, VideoKbps: 100, Preset: "p4", AudioKbps: 64, SampleRate: helperRate},
		WorkDir: filepath.Join(dir, "work"),
		FFmpeg:  []string{os.Args[0], "-test.run=TestHelperProcess", "--"},
		Env:     append([]string{"GO_WANT_HELPER=1", "HELPER_STATS=" + r.stats}, env...),
		Prewarm: 500 * time.Millisecond,
		Buffer:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.eng = eng
	if err := eng.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return r
}

// finish closes the engine and returns the runs seen by the encoder (video, audio).
func (r *rig) finish() (video, audio []run) {
	r.t.Helper()
	if err := r.eng.Close(); err != nil {
		r.t.Fatal(err)
	}
	b, err := os.ReadFile(r.stats)
	if err != nil {
		r.t.Fatal(err)
	}
	var runs [][]run
	if err := json.Unmarshal(b, &runs); err != nil {
		r.t.Fatal(err)
	}
	return runs[0], runs[1]
}

func (r *rig) expect(kind string, item string) {
	r.t.Helper()
	select {
	case ev := <-r.eng.Events():
		if got := eventName(ev.Kind); got != kind || (item != "" && ev.Item.ID != item) {
			r.t.Fatalf("event = %s %q (err %v), want %s %q", got, ev.Item.ID, ev.Err, kind, item)
		}
	case <-time.After(10 * time.Second):
		r.t.Fatalf("timed out waiting for %s %s", kind, item)
	}
}
