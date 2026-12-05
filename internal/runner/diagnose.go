package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// encoderReport gathers what the OS and the GPU say about the encoder process when playback
// stalls: its state, what it waits on, whether it still moves bytes, and what the GPU is doing.
// Every part is best effort and the whole call is bounded.
func encoderReport(procRoot string, pid int) string {
	parts := []string{procReport(procRoot, pid), "gpu: " + gpuReport(5*time.Second)}
	return strings.Join(parts, "; ")
}

// procReport reads /proc/<pid> (procRoot is /proc): state, threads, memory, the kernel
// function it sleeps in, bytes read and written so far, and the open descriptors.
func procReport(procRoot string, pid int) string {
	if pid == 0 {
		return "encoder: no process"
	}
	dir := filepath.Join(procRoot, fmt.Sprint(pid))
	var out []string
	if b, err := os.ReadFile(filepath.Join(dir, "status")); err != nil {
		return fmt.Sprintf("encoder pid %d: %v", pid, err)
	} else {
		for _, l := range strings.Split(string(b), "\n") {
			for _, k := range []string{"State:", "Threads:", "VmRSS:"} {
				if strings.HasPrefix(l, k) {
					out = append(out, strings.Join(strings.Fields(l), " "))
				}
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "wchan")); err == nil {
		out = append(out, "wchan: "+strings.TrimSpace(string(b)))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "io")); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "rchar:") || strings.HasPrefix(l, "wchar:") {
				out = append(out, strings.Join(strings.Fields(l), " "))
			}
		}
	}
	if fds, err := os.ReadDir(filepath.Join(dir, "fd")); err == nil {
		out = append(out, fmt.Sprintf("fds: %d", len(fds)))
	}
	return fmt.Sprintf("encoder pid %d: %s", pid, strings.Join(out, ", "))
}

// gpuReport asks nvidia-smi, which can hang on a stuck GPU, so it gets limit and no more.
func gpuReport(limit time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=pstate,utilization.gpu,utilization.encoder,temperature.gpu,clocks_throttle_reasons.active", "--format=csv,noheader").CombinedOutput()
		msg := strings.Join(strings.Fields(string(out)), " ")
		if err != nil {
			msg = fmt.Sprintf("%v: %s", err, msg)
		}
		done <- msg
	}()
	select {
	case msg := <-done:
		return msg
	case <-time.After(limit + time.Second): // nvidia-smi ignores the kill in an uninterruptible wait
		return "nvidia-smi did not answer in " + limit.String()
	}
}
