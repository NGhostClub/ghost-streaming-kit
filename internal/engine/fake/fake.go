// Package fake is an in-memory engine.Engine for tests.
package fake

import (
	"context"
	"sync"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

type Engine struct {
	mu       sync.Mutex
	loaded   []engine.Item
	enqueued []engine.Item
	skips    int
	overlay  engine.Overlay
	status   engine.Status
	events   chan engine.Event
}

func New() *Engine { return &Engine{events: make(chan engine.Event, 16)} }

func (e *Engine) Load(_ context.Context, it engine.Item) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loaded = append(e.loaded, it)
	return nil
}

func (e *Engine) Skip(context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.skips++
	return nil
}

func (e *Engine) Enqueue(_ context.Context, it engine.Item) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.enqueued = append(e.enqueued, it)
	return nil
}

func (e *Engine) SetOverlay(_ context.Context, o engine.Overlay) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.overlay = o
	return nil
}

func (e *Engine) Status() engine.Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// SetStatus sets what Status reports.
func (e *Engine) SetStatus(s engine.Status) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = s
}
func (e *Engine) Events() <-chan engine.Event { return e.events }

// Emit delivers an event as the real engine would.
func (e *Engine) Emit(ev engine.Event) { e.events <- ev }

func (e *Engine) Loaded() []engine.Item {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.Item(nil), e.loaded...)
}

func (e *Engine) Enqueued() []engine.Item {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.Item(nil), e.enqueued...)
}

func (e *Engine) Skips() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.skips
}

// Overlay is the last overlay set (the top line).
func (e *Engine) Overlay() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.overlay.Text
}

// OverlayBottom is the bottom line of the last overlay set.
func (e *Engine) OverlayBottom() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.overlay.Bottom
}
