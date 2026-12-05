package runner

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runWatch(t *testing.T, pos func() (time.Duration, bool)) int32 {
	t.Helper()
	var fired atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	watchStall(ctx, pos, 5*time.Millisecond, 40*time.Millisecond, func() { fired.Add(1) })
	return fired.Load()
}

func TestWatchStallFiresWhenPositionFreezes(t *testing.T) {
	if runWatch(t, func() (time.Duration, bool) { return 21 * time.Minute, true }) != 1 {
		t.Fatal("frozen position did not fire once")
	}
}

func TestWatchStallQuietWhilePositionMoves(t *testing.T) {
	var p atomic.Int64
	if runWatch(t, func() (time.Duration, bool) { return time.Duration(p.Add(1)), true }) != 0 {
		t.Fatal("moving position fired")
	}
}

func TestWatchStallQuietWithoutACurrentItem(t *testing.T) {
	if runWatch(t, func() (time.Duration, bool) { return 0, false }) != 0 {
		t.Fatal("idle channel (slate) fired")
	}
}

func TestStallActionLogsTheEncoderReportAndStopsTheRun(t *testing.T) {
	var logs bytes.Buffer
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	stallAction(slog.New(slog.NewTextHandler(&logs, nil)), cancel, func(int) {}, func() string { return "REPORT-MARK" })()
	if !strings.Contains(logs.String(), "REPORT-MARK") {
		t.Errorf("the encoder report is not in the log: %s", logs.String())
	}
	if !errors.Is(context.Cause(ctx), errStalled) {
		t.Errorf("run not stopped with errStalled: %v", context.Cause(ctx))
	}
}
