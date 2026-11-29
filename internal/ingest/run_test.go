package ingest_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NGhostClub/ghost-streaming-kit/internal/ingest"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
)

type env struct {
	t      *testing.T
	root   string
	lib    *library.Library
	probes map[string]int
	meters int
	report bytes.Buffer
}

func newEnv(t *testing.T, files map[string]string) *env {
	t.Helper()
	e := &env{t: t, root: t.TempDir(), probes: map[string]int{}}
	for rel, fixtureName := range files {
		p := filepath.Join(e.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(fixtureName), 0o644); err != nil { // content = fixture name
			t.Fatal(err)
		}
	}
	lib, err := library.Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	e.lib = lib
	return e
}

func (e *env) run(force, loudness bool) ingest.Summary {
	e.t.Helper()
	sum, err := ingest.Run(context.Background(), e.lib, ingest.Options{
		Root: e.root, Force: force, Loudness: loudness, Report: &e.report,
		Prober: func(_ context.Context, path string) ([]byte, error) {
			e.probes[filepath.Base(path)]++
			name, _ := os.ReadFile(path)
			if string(name) == "broken" {
				return nil, errors.New("moov atom not found")
			}
			return os.ReadFile("testdata/" + string(name) + ".json")
		},
		Meter: func(context.Context, string) (float64, error) { e.meters++; return -22, nil },
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return sum
}

func TestRunFillsLibraryAndIsIdempotent(t *testing.T) {
	e := newEnv(t, map[string]string{"films/a.mp4": "a", "old/b.avi": "b", "notes.txt": "a"})
	if sum := e.run(false, false); sum != (ingest.Summary{New: 2}) {
		t.Fatalf("first run = %+v, want 2 new", sum)
	}
	all, _ := e.lib.All(context.Background())
	if len(all) != 2 || all[0].Path != "films/a.mp4" || all[1].Path != "old/b.avi" {
		t.Fatalf("library = %+v", all)
	}
	if !strings.Contains(e.report.String(), "FLAG old/b.avi: legacy") {
		t.Fatalf("report = %q, want the legacy flag", e.report.String())
	}

	if sum := e.run(false, false); sum != (ingest.Summary{Unchanged: 2}) {
		t.Fatalf("second run = %+v, want 2 unchanged", sum)
	}
	if e.probes["a.mp4"] != 1 || e.probes["b.avi"] != 1 {
		t.Fatalf("probes = %v, want one per file", e.probes)
	}
	if sum := e.run(true, false); sum != (ingest.Summary{Updated: 2}) {
		t.Fatalf("forced run = %+v, want 2 updated", sum)
	}
}

func TestRunReportsBrokenFilesAndContinues(t *testing.T) {
	e := newEnv(t, map[string]string{"a.mp4": "a", "bad.mkv": "broken"})
	sum := e.run(false, false)
	if sum.New != 1 || sum.Failed != 1 {
		t.Fatalf("summary = %+v, want 1 new, 1 failed", sum)
	}
	if !strings.Contains(e.report.String(), "FAIL bad.mkv: moov atom not found") {
		t.Fatalf("report = %q", e.report.String())
	}
}

func TestRunMeasuresLoudnessOncePerFile(t *testing.T) {
	e := newEnv(t, map[string]string{"a.mp4": "a"})
	e.run(false, true)
	it, err := e.lib.ByPath(context.Background(), "a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if it.GainDB == nil || *it.GainDB != 6 { // -16 target - (-22) measured
		t.Fatalf("gain = %v, want 6", it.GainDB)
	}
	e.run(false, true)
	if e.meters != 1 {
		t.Fatalf("meter calls = %d, want 1", e.meters)
	}
}

func TestRunMeasuresLoudnessOfItemsIngestedWithoutIt(t *testing.T) {
	e := newEnv(t, map[string]string{"a.mp4": "a"})
	e.run(false, false)
	if sum := e.run(false, true); sum.Unchanged != 1 || e.meters != 1 {
		t.Fatalf("summary=%+v meters=%d, want unchanged item measured once", sum, e.meters)
	}
}

func TestRunSkipsUnreadableFoldersAndGoesOn(t *testing.T) {
	e := newEnv(t, map[string]string{"films/a.mp4": "a", "locked/b.avi": "b", "z/c.mkv": "a"})
	locked := filepath.Join(e.root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root can read a folder without permissions")
	}
	sum := e.run(false, false)
	if sum.New != 2 || sum.Failed != 0 {
		t.Fatalf("summary = %+v, want the two readable files ingested", sum)
	}
	if !strings.Contains(e.report.String(), "SKIP "+locked) {
		t.Fatalf("report = %q, want the folder named", e.report.String())
	}
}
