package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProcReport(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "42")
	os.MkdirAll(filepath.Join(dir, "fd"), 0o755)
	for _, f := range []string{"0", "1", "2"} {
		os.WriteFile(filepath.Join(dir, "fd", f), nil, 0o644)
	}
	os.WriteFile(filepath.Join(dir, "status"), []byte("Name:\tffmpeg\nState:\tD (disk sleep)\nVmRSS:\t  1024 kB\nThreads:\t12\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "wchan"), []byte("nvidia_unlocked_ioctl\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "io"), []byte("rchar: 100\nwchar: 200\nsyscr: 5\n"), 0o644)

	got := procReport(root, 42)
	for _, want := range []string{"pid 42", "State: D (disk sleep)", "Threads: 12", "VmRSS: 1024 kB", "wchan: nvidia_unlocked_ioctl", "rchar: 100", "wchar: 200", "fds: 3"} {
		if !strings.Contains(got, want) {
			t.Errorf("report %q lacks %q", got, want)
		}
	}
	if got := procReport(root, 0); !strings.Contains(got, "no process") {
		t.Errorf("no pid: %q", got)
	}
	if got := procReport(root, 7); !strings.Contains(got, "pid 7") {
		t.Errorf("gone process: %q", got)
	}
}

func TestGPUReportIsBounded(t *testing.T) {
	start := time.Now()
	if got := gpuReport(300 * time.Millisecond); got == "" {
		t.Error("empty report")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
}
