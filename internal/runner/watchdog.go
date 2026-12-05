package runner

import (
	"bytes"
	"context"
	"log/slog"
	"runtime/pprof"
	"time"
)

const (
	stallCheckEvery = 10 * time.Second
	stallLimit      = 60 * time.Second
)

// watchStall calls onStall once when an Item is current but its position has not moved for limit.
// The position comes straight from the engine, so a stuck Channel goroutine cannot hide a stall.
func watchStall(ctx context.Context, position func() (pos time.Duration, playing bool), every, limit time.Duration, onStall func()) {
	t := time.NewTicker(every)
	defer t.Stop()
	var last time.Duration
	var since time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			pos, playing := position()
			if !playing || pos != last || since.IsZero() {
				last, since = pos, now
				if !playing {
					since = time.Time{}
				}
				continue
			}
			if now.Sub(since) >= limit {
				onStall()
				return
			}
		}
	}
}

// stallAction logs a goroutine dump (the evidence), then stops the run with an error so the
// supervisor restarts the process. If the run does not wind down in time, the process exits.
// report says what the OS and the GPU know about the encoder; it must return in bounded time.
func stallAction(log *slog.Logger, cancel context.CancelCauseFunc, exit func(int), report func() string) func() {
	return func() {
		var dump bytes.Buffer
		_ = pprof.Lookup("goroutine").WriteTo(&dump, 2)
		log.Error("playback stalled, restarting", "stalled_for", stallLimit.String(), "encoder", report(), "goroutines", dump.String())
		cancel(errStalled)
		time.AfterFunc(20*time.Second, func() { exit(1) })
	}
}
