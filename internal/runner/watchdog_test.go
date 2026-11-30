package runner

import (
	"context"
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
