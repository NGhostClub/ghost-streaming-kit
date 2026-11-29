// Package core is the Channel: it owns all Channel state in a single goroutine and talks to the
// Playout Engine only through the engine port.
package core

import (
	"context"
	"errors"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

type State string

const (
	Starting State = "starting"
	Playing  State = "playing"
	Slate    State = "slate"
	Stopping State = "stopping"
)

var (
	ErrNotPlaying = errors.New("nothing is playing")
	ErrStopped    = errors.New("channel stopped")
)

type Config struct {
	Playlist []engine.Item
}

type Status struct {
	State     State
	Since     time.Time
	Current   *engine.Item
	Next      *engine.Item
	LastError error
}

// pending is the Item handed to the engine to play after the current one.
type pending struct {
	item         engine.Item
	fromPlaylist bool
}

type Channel struct {
	cfg  Config
	eng  engine.Engine
	clk  clock.Clock
	cmds chan func(context.Context)
	done chan struct{}

	// Owned by the goroutine running Run; never touched elsewhere.
	st    Status
	queue []engine.Item
	pos   int // next Playlist index
	next  *pending
}

func New(cfg Config, eng engine.Engine, clk clock.Clock) *Channel {
	return &Channel{
		cfg:  cfg,
		eng:  eng,
		clk:  clk,
		cmds: make(chan func(context.Context)),
		done: make(chan struct{}),
	}
}

// Run owns the Channel until ctx is cancelled.
func (c *Channel) Run(ctx context.Context) error {
	defer close(c.done)
	c.setState(Starting)
	if it, _, ok := c.pickNext(); ok {
		if err := c.eng.Load(ctx, it); err != nil {
			return err
		}
	} else {
		c.setState(Slate)
	}
	for {
		select {
		case <-ctx.Done():
			c.setState(Stopping)
			return nil
		case fn := <-c.cmds:
			fn(ctx)
		case ev, ok := <-c.eng.Events():
			if !ok {
				return errors.New("engine events closed")
			}
			c.onEvent(ctx, ev)
		}
	}
}

func (c *Channel) onEvent(ctx context.Context, ev engine.Event) {
	switch ev.Kind {
	case engine.ItemStarted:
		it := ev.Item
		c.st.Current = &it
		c.next = nil
		c.setState(Playing)
		c.handNext(ctx)
	case engine.ItemFailed:
		c.st.LastError = ev.Err
		fallthrough
	case engine.ItemEnded:
		if c.next == nil {
			c.st.Current = nil
			c.setState(Slate)
		}
	}
}

// handNext gives the engine the Item to play after the current one.
func (c *Channel) handNext(ctx context.Context) {
	it, fromPlaylist, ok := c.pickNext()
	if !ok {
		return
	}
	if err := c.eng.Enqueue(ctx, it); err != nil {
		c.st.LastError = err
		return
	}
	c.next = &pending{item: it, fromPlaylist: fromPlaylist}
}

// pickNext takes the queue head, else the next Playlist Item (wrapping to the start).
func (c *Channel) pickNext() (it engine.Item, fromPlaylist, ok bool) {
	if len(c.queue) > 0 {
		it, c.queue = c.queue[0], c.queue[1:]
		return it, false, true
	}
	if len(c.cfg.Playlist) == 0 {
		return engine.Item{}, false, false
	}
	it = c.cfg.Playlist[c.pos]
	c.pos = (c.pos + 1) % len(c.cfg.Playlist)
	return it, true, true
}

func (c *Channel) setState(s State) {
	c.st.State = s
	c.st.Since = c.clk.Now()
}

// do runs fn in the owner goroutine and waits for it.
func (c *Channel) do(ctx context.Context, fn func(context.Context) error) error {
	errc := make(chan error, 1)
	select {
	case c.cmds <- func(runCtx context.Context) { errc <- fn(runCtx) }:
	case <-c.done:
		return ErrStopped
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Enqueue puts an Item in the queue; queued Items play before the Playlist continues.
func (c *Channel) Enqueue(ctx context.Context, it engine.Item) error {
	return c.do(ctx, func(runCtx context.Context) error {
		c.queue = append(c.queue, it)
		switch {
		case c.st.State == Slate:
			next, _, _ := c.pickNext()
			c.setState(Starting)
			return c.eng.Load(runCtx, next)
		case c.next == nil:
			c.handNext(runCtx)
		case c.next.fromPlaylist:
			// a queued Item takes the place of the Playlist Item the engine was holding
			c.pos = (c.pos + len(c.cfg.Playlist) - 1) % len(c.cfg.Playlist)
			c.next = nil
			c.handNext(runCtx)
		}
		return nil
	})
}

func (c *Channel) Skip(ctx context.Context) error {
	return c.do(ctx, func(runCtx context.Context) error {
		if c.st.State != Playing {
			return ErrNotPlaying
		}
		return c.eng.Skip(runCtx)
	})
}

func (c *Channel) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, func(context.Context) error {
		s = c.st
		if c.next != nil {
			n := c.next.item
			s.Next = &n
		}
		return nil
	})
	return s, err
}
