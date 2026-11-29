// Package clock lets time-dependent code run against a fake in tests.
package clock

import (
	"sync"
	"time"
)

type Clock interface {
	Now() time.Time
	NewTicker(d time.Duration) Ticker
}

type Ticker interface {
	C() <-chan time.Time
	Stop()
}

type Real struct{}

func (Real) Now() time.Time { return time.Now() }

func (Real) NewTicker(d time.Duration) Ticker { return realTicker{time.NewTicker(d)} }

type realTicker struct{ *time.Ticker }

func (t realTicker) C() <-chan time.Time { return t.Ticker.C }

// Fake is a clock that only moves when Advance is called.
type Fake struct {
	mu      sync.Mutex
	t       time.Time
	tickers []*fakeTicker
}

func NewFake(t time.Time) *Fake { return &Fake{t: t} }

func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

// Advance moves time forward; a ticker that came due fires once, however far time jumped.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
	for _, tk := range f.tickers {
		if tk.stopped || f.t.Before(tk.next) {
			continue
		}
		select {
		case tk.c <- f.t:
		default:
		}
		for !f.t.Before(tk.next) {
			tk.next = tk.next.Add(tk.d)
		}
	}
}

func (f *Fake) NewTicker(d time.Duration) Ticker {
	f.mu.Lock()
	defer f.mu.Unlock()
	tk := &fakeTicker{f: f, c: make(chan time.Time, 1), d: d, next: f.t.Add(d)}
	f.tickers = append(f.tickers, tk)
	return tk
}

type fakeTicker struct {
	f       *Fake
	c       chan time.Time
	d       time.Duration
	next    time.Time
	stopped bool
}

func (t *fakeTicker) C() <-chan time.Time { return t.c }
func (t *fakeTicker) Stop() {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.stopped = true
}
