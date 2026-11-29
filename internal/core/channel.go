// Package core is the Channel: it owns all Channel state in a single goroutine and talks to the
// Playout Engine only through the engine port.
package core

import (
	"context"
	"errors"
	"log/slog"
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
	// Checkpoint, when set, lets the Channel resume where it stopped.
	Checkpoint      Checkpointer
	CheckpointEvery time.Duration // default 5 s
	Logger          *slog.Logger
}

// Checkpoint is what a Channel needs to pick up where it left off.
type Checkpoint struct {
	Current     *engine.Item // the Item that was playing
	Offset      time.Duration
	PlaylistPos int           // index of the Playlist Item that comes next
	Queue       []engine.Item // queued Items, the one handed to the engine included
}

type Checkpointer interface {
	Save(ctx context.Context, cp Checkpoint) error
	// Load reports false when there is no checkpoint yet.
	Load(ctx context.Context) (Checkpoint, bool, error)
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
	st       Status
	queue    []engine.Item
	pos      int // next Playlist index
	next     *pending
	resuming *engine.Item // Item resumed at an offset; played from its start if that fails
}

func New(cfg Config, eng engine.Engine, clk clock.Clock) *Channel {
	if cfg.CheckpointEvery == 0 {
		cfg.CheckpointEvery = 5 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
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
	if err := c.begin(ctx); err != nil {
		return err
	}
	var tick <-chan time.Time
	if c.cfg.Checkpoint != nil {
		t := c.clk.NewTicker(c.cfg.CheckpointEvery)
		defer t.Stop()
		tick = t.C()
	}
	for {
		select {
		case <-ctx.Done():
			c.setState(Stopping)
			c.save(context.Background())
			return nil
		case fn := <-c.cmds:
			fn(ctx)
		case <-tick:
			c.save(ctx)
		case ev, ok := <-c.eng.Events():
			if !ok {
				return errors.New("engine events closed")
			}
			c.onEvent(ctx, ev)
		}
	}
}

// begin starts playback: from the checkpoint when there is one, else from the Playlist.
func (c *Channel) begin(ctx context.Context) error {
	if c.cfg.Checkpoint != nil {
		cp, ok, err := c.cfg.Checkpoint.Load(ctx)
		if err != nil {
			c.st.LastError = err
			c.cfg.Logger.Error("loading checkpoint", "err", err)
		} else if ok {
			c.queue = cp.Queue
			if n := len(c.cfg.Playlist); n > 0 {
				c.pos = cp.PlaylistPos % n
			}
			if cp.Current != nil {
				it := *cp.Current
				it.Offset = cp.Offset
				c.resuming = &it
				c.cfg.Logger.Info("resuming", "item", it.ID, "offset", it.Offset)
				return c.eng.Load(ctx, it)
			}
		}
	}
	if it, _, ok := c.pickNext(); ok {
		return c.eng.Load(ctx, it)
	}
	c.setState(Slate)
	return nil
}

// snapshot is the state to resume from: the Item the engine holds as next is handed back.
func (c *Channel) snapshot() Checkpoint {
	cp := Checkpoint{PlaylistPos: c.pos, Queue: append([]engine.Item(nil), c.queue...)}
	if c.next != nil {
		if c.next.fromPlaylist {
			n := len(c.cfg.Playlist)
			cp.PlaylistPos = (c.pos + n - 1) % n
		} else {
			cp.Queue = append([]engine.Item{c.next.item}, cp.Queue...)
		}
	}
	if c.st.Current != nil {
		cur := *c.st.Current
		cur.Offset = 0
		cp.Current = &cur
		cp.Offset = c.eng.Status().Position
	}
	return cp
}

func (c *Channel) save(ctx context.Context) {
	if c.cfg.Checkpoint == nil {
		return
	}
	if err := c.cfg.Checkpoint.Save(ctx, c.snapshot()); err != nil {
		c.st.LastError = err
		c.cfg.Logger.Error("saving checkpoint", "err", err)
	}
}

func (c *Channel) onEvent(ctx context.Context, ev engine.Event) {
	switch ev.Kind {
	case engine.ItemStarted:
		it := ev.Item
		c.st.Current = &it
		c.next = nil
		c.resuming = nil
		c.setState(Playing)
		c.handNext(ctx)
		c.save(ctx)
	case engine.ItemFailed:
		c.st.LastError = ev.Err
		c.cfg.Logger.Warn("item failed", "item", ev.Item.ID, "err", ev.Err)
		if c.resuming != nil && c.resuming.ID == ev.Item.ID && ev.Item.Offset > 0 {
			// the resume position could not be used: play the Item from its start instead
			it := ev.Item
			it.Offset = 0
			c.resuming = nil
			if err := c.eng.Load(ctx, it); err != nil {
				c.st.LastError = err
			}
			return
		}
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
	c.cfg.Logger.Info("state", "state", s)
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
		c.save(runCtx)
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
