// Package core is the Channel: it owns all Channel state in a single goroutine and talks to the
// Playout Engine only through the engine port.
package core

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

type State string

const (
	Starting State = "starting"
	Playing  State = "playing"
	Slate    State = "slate"
	Stopping State = "stopping"
)

var (
	ErrNotInCredits = errors.New("the item is not in a credits segment")
	ErrNotPlaying   = errors.New("nothing is playing")
	ErrStopped      = errors.New("channel stopped")
	ErrNoSuchEntry  = errors.New("no such number")
)

// Step is the playlist that plays next in a rotation.
type Step struct {
	Items        []engine.Item
	Restrictions voting.Restrictions // what the playlist forbids while it plays
}

type Config struct {
	Playlist []engine.Item
	// NextPlaylist, when set, is asked for what plays once the Playlist is exhausted (a rotation
	// of playlists); without it, or when it reports false, the Playlist starts over. It runs in
	// the Channel's goroutine, so it must not call back into the Channel.
	NextPlaylist func(context.Context) (Step, bool)
	// Checkpoint, when set, lets the Channel resume where it stopped.
	Checkpoint      Checkpointer
	CheckpointEvery time.Duration // default 5 s
	// Overlay, when set, renders the text drawn over the stream from the current Status; the
	// engine is told whenever it changes and at least every OverlayEvery (default 1 s).
	Overlay      func(Status) engine.Overlay
	OverlayEvery time.Duration
	// Voting, when set, switches the votes on (each kind still has its own flag).
	Voting *VotingConfig
	Logger *slog.Logger
}

// Checkpoint is what a Channel needs to pick up where it left off.
type Checkpoint struct {
	Current     *engine.Item // the Item that was playing
	Offset      time.Duration
	PlaylistPos int           // index of the Playlist Item that comes next (len = exhausted)
	Queue       []engine.Item // queued Items, the one handed to the engine included
}

type Checkpointer interface {
	Save(ctx context.Context, cp Checkpoint) error
	// Load reports false when there is no checkpoint yet.
	Load(ctx context.Context) (Checkpoint, bool, error)
}

type Status struct {
	State    State
	Since    time.Time
	Current  *engine.Item
	Position time.Duration // where the current Item is, counted in the file
	// PlaylistIndex and PlaylistLen place the current Item in its playlist (1-based); 0 when it came from the queue.
	PlaylistIndex, PlaylistLen int
	Next                       *engine.Item
	Queue                      []engine.Item
	LastError                  error
	Votes                      VoteStatus
}

type EventType string

const (
	EvState    EventType = "state"
	EvStarted  EventType = "started"
	EvEnded    EventType = "ended"
	EvFailed   EventType = "failed"
	EvQueue    EventType = "queue"
	EvPlaylist EventType = "playlist"
	// EvCreditsSkipped: someone with the right skipped the credits of the current Item.
	EvCreditsSkipped EventType = "credits_skipped"
	// EvVote: a vote opened, passed, closed or was decided; see Event.Vote.
	EvVote EventType = "vote"
)

// Event is what subscribers (the Control API, bots) are told about.
type Event struct {
	Type  EventType
	Time  time.Time
	State State
	Item  *engine.Item
	Error string
	Vote  *VoteEvent
}

// pending is the Item handed to the engine to play after the current one.
type pending struct {
	item         engine.Item
	fromPlaylist bool
	restrict     *voting.Restrictions // what the Item's playlist forbids, set for Playlist Items
	idx, size    int                  // its place in the playlist (1-based) and the playlist's length when it was picked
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
	pos      int // next Playlist index; len(Playlist) means the Playlist is exhausted
	next     *pending
	jumpNow  bool         // the next pick takes the Playlist Item at pos even if Items are queued
	resuming *engine.Item // Item resumed at an offset; played from its start if that fails
	subs     map[chan Event]struct{}
	overlay  engine.Overlay // what was last sent to the engine

	skip                    *voting.SkipVote
	nextVote                *voting.NextVote
	plVote                  voting.PlaylistVote
	settings                voting.Settings
	restrict                voting.Restrictions // what the playing Item's playlist forbids
	plRestrict              voting.Restrictions // what the playlist Items are picked from forbids
	loaded                  *pending            // the Item loaded without going through next
	curIdx, curSize         int                 // place of the playing Item in its playlist (1-based); 0 when it is not from one
	nextArmed               bool                // a Next Vote is scheduled for the playing Item
	nextOpenAt, nextCloseAt time.Time
	nextItem                engine.Item
	cutShort                bool // the current Item was ended early by a skip (so it earns no Skip Chance)
	reload                  bool // the engine is restarting the current Item (credits skip), not starting a new one
	notice                  string
	noticeUntil             time.Time
}

func New(cfg Config, eng engine.Engine, clk clock.Clock) *Channel {
	if cfg.CheckpointEvery == 0 {
		cfg.CheckpointEvery = 5 * time.Second
	}
	if cfg.OverlayEvery == 0 {
		cfg.OverlayEvery = time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	c := &Channel{
		cfg:  cfg,
		eng:  eng,
		clk:  clk,
		cmds: make(chan func(context.Context)),
		done: make(chan struct{}),
		subs: map[chan Event]struct{}{},
	}
	c.initVoting()
	return c
}

func (c *Channel) initVoting() {
	v := c.cfg.Voting
	if v == nil {
		return
	}
	c.settings = v.Settings.WithDefaults()
	chance, rnd := v.Chance, v.Rand
	if chance <= 0 || chance > 1 {
		chance = 1
	}
	if rnd == nil {
		rnd = rand.Float64
	}
	c.restrict, c.plRestrict = v.Restrictions, v.Restrictions
	eff := c.restrict.Apply(c.settings)
	c.skip = voting.NewSkipVote(eff.Skip, chance, rnd)
	c.nextVote = voting.NewNextVote(eff.Next)
}

// Run owns the Channel until ctx is cancelled.
func (c *Channel) Run(ctx context.Context) error {
	defer close(c.done)
	defer func() {
		for ch := range c.subs {
			close(ch)
		}
		c.subs = nil
	}()
	c.setState(Starting)
	if err := c.begin(ctx); err != nil {
		return err
	}
	var tick, overlayTick <-chan time.Time
	if c.cfg.Checkpoint != nil {
		t := c.clk.NewTicker(c.cfg.CheckpointEvery)
		defer t.Stop()
		tick = t.C()
	}
	if c.cfg.Overlay != nil || c.cfg.Voting != nil {
		t := c.clk.NewTicker(c.cfg.OverlayEvery)
		defer t.Stop()
		overlayTick = t.C()
		c.updateOverlay(ctx)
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
		case <-overlayTick:
			c.tickVotes(ctx)
			c.updateOverlay(ctx)
		case ev, ok := <-c.eng.Events():
			if !ok {
				return errors.New("engine events closed")
			}
			c.onEvent(ctx, ev)
			c.updateOverlay(ctx)
		}
	}
}

// resumeTail: a checkpoint this close to the end of its Item is not resumed.
const resumeTail = 10 * time.Second

// begin starts playback: from the checkpoint when there is one, else from the Playlist.
func (c *Channel) begin(ctx context.Context) error {
	if c.cfg.Checkpoint != nil {
		cp, ok, err := c.cfg.Checkpoint.Load(ctx)
		if err != nil {
			c.st.LastError = err
			c.cfg.Logger.Error("loading checkpoint", "err", err)
		} else if ok {
			c.queue = cp.Queue
			c.pos = max(0, min(cp.PlaylistPos, len(c.cfg.Playlist)))
			// resuming in the last seconds is pointless and can hang a decoder: go on to the next Item
			if cp.Current != nil && cp.Current.Duration-cp.Offset > resumeTail {
				it := *cp.Current
				it.Offset = cp.Offset
				c.resuming = &it
				c.cfg.Logger.Info("resuming", "item", it.ID, "offset", it.Offset)
				return c.eng.Load(ctx, it)
			}
		}
	}
	if p, ok := c.pickNext(ctx); ok {
		c.loaded = &p
		return c.eng.Load(ctx, p.item)
	}
	c.setState(Slate)
	return nil
}

// snapshot is the state to resume from: the Item the engine holds as next is handed back.
func (c *Channel) snapshot() Checkpoint {
	cp := Checkpoint{PlaylistPos: c.pos, Queue: append([]engine.Item(nil), c.queue...)}
	if c.next != nil {
		if c.next.fromPlaylist {
			cp.PlaylistPos = c.unpickedPos()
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
		started := c.loaded
		c.loaded = nil
		if c.next != nil && c.next.item.ID == it.ID {
			started = c.next
			c.next = nil // the Item the engine held has started; any other one is still waiting
		}
		c.curIdx, c.curSize = 0, 0
		if started != nil {
			c.applyItemRestrictions(started.restrict)
			c.curIdx, c.curSize = started.idx, started.size
		} else if c.pos > 0 && c.pos <= len(c.cfg.Playlist) && c.cfg.Playlist[c.pos-1].ID == it.ID {
			c.curIdx, c.curSize = c.pos, len(c.cfg.Playlist) // resumed in the middle of the playlist
		}
		c.resuming = nil
		c.setState(Playing)
		if c.next == nil {
			c.handNext(ctx)
		}
		c.publish(Event{Type: EvStarted, Item: &it})
		c.itemStartedVotes(ctx, it)
		c.save(ctx)
	case engine.ItemFailed:
		c.st.LastError = ev.Err
		c.cfg.Logger.Warn("item failed", "item", ev.Item.ID, "err", ev.Err)
		failed := ev.Item
		c.publish(Event{Type: EvFailed, Item: &failed, Error: ev.Err.Error()})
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
		if ev.Kind == engine.ItemEnded {
			ended := ev.Item
			c.publish(Event{Type: EvEnded, Item: &ended})
		}
		c.itemEndedVotes(ev.Kind == engine.ItemEnded)
		if c.next == nil && !c.reload {
			c.st.Current = nil
			c.setState(Slate)
		}
	}
}

// handNext gives the engine the Item to play after the current one.
func (c *Channel) handNext(ctx context.Context) {
	p, ok := c.pickNext(ctx)
	if !ok {
		return
	}
	if err := c.eng.Enqueue(ctx, p.item); err != nil {
		c.st.LastError = err
		return
	}
	c.next = &p
}

// pickNext takes the queue head, else the next Playlist Item. An exhausted Playlist is replaced
// by the next one of the rotation, or starts over.
func (c *Channel) pickNext(ctx context.Context) (pending, bool) {
	jump := c.jumpNow
	c.jumpNow = false
	if len(c.queue) > 0 && !jump {
		var it engine.Item
		it, c.queue = c.queue[0], c.queue[1:]
		return pending{item: it}, true
	}
	if c.pos >= len(c.cfg.Playlist) {
		if c.cfg.NextPlaylist != nil {
			if st, ok := c.cfg.NextPlaylist(ctx); ok {
				c.cfg.Playlist, c.plRestrict = st.Items, st.Restrictions
			}
		}
		c.pos = 0
	}
	if len(c.cfg.Playlist) == 0 {
		return pending{}, false
	}
	r := c.plRestrict
	it := c.cfg.Playlist[c.pos]
	c.pos++
	return pending{item: it, fromPlaylist: true, restrict: &r, idx: c.pos, size: len(c.cfg.Playlist)}, true
}

// applyItemRestrictions makes the votes of the Item that just started follow its playlist.
func (c *Channel) applyItemRestrictions(r *voting.Restrictions) {
	if r == nil || c.skip == nil {
		return
	}
	c.restrict = *r
	c.applySettings()
}

func (c *Channel) setState(s State) {
	c.st.State = s
	c.st.Since = c.clk.Now()
	c.cfg.Logger.Info("state", "state", s)
	c.publish(Event{Type: EvState, State: s})
}

// publish tells every subscriber; one that is not keeping up misses the event.
func (c *Channel) publish(ev Event) {
	ev.Time = c.clk.Now()
	for ch := range c.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (c *Channel) unpickedPos() int { return max(0, c.pos-1) }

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

// refill makes the engine play something when it has nothing, or hold something next.
func (c *Channel) refill(ctx context.Context) {
	switch {
	case c.st.State == Slate:
		if p, ok := c.pickNext(ctx); ok {
			c.setState(Starting)
			c.loaded = &p
			if err := c.eng.Load(ctx, p.item); err != nil {
				c.st.LastError = err
			}
		}
	case c.next == nil:
		c.handNext(ctx)
	}
}

// Enqueue puts an Item in the queue; queued Items play before the Playlist continues.
func (c *Channel) Enqueue(ctx context.Context, it engine.Item) error {
	return c.do(ctx, func(runCtx context.Context) error {
		c.enqueue(runCtx, it)
		return nil
	})
}

func (c *Channel) enqueue(ctx context.Context, it engine.Item) {
	c.queue = append(c.queue, it)
	if c.next != nil && c.next.fromPlaylist {
		// a queued Item takes the place of the Playlist Item the engine was holding
		c.pos = c.unpickedPos()
		c.next = nil
	}
	c.refill(ctx)
	c.publish(Event{Type: EvQueue})
	c.save(ctx)
}

// QueueRemove drops the n-th queued Item, numbered as Status.Queue lists them (1-based).
func (c *Channel) QueueRemove(ctx context.Context, n int) error {
	return c.do(ctx, func(runCtx context.Context) error {
		if n < 1 || n > len(c.queue) {
			return ErrNoSuchEntry
		}
		c.queue = append(c.queue[:n-1], c.queue[n:]...)
		c.publish(Event{Type: EvQueue})
		c.save(runCtx)
		return nil
	})
}

// QueueClear empties the queue, the Item the engine already holds for it included.
func (c *Channel) QueueClear(ctx context.Context) error {
	return c.do(ctx, func(runCtx context.Context) error {
		if c.next != nil && !c.next.fromPlaylist {
			c.giveBackNext()
		}
		c.queue = nil
		c.refill(runCtx)
		c.publish(Event{Type: EvQueue})
		c.save(runCtx)
		return nil
	})
}

// GotoPlaylist plays the n-th Item (1-based) of the Playlist next, ahead of anything queued, and
// the Playlist goes on after it; with now the playing Item is cut short first. Queued Items keep
// their places.
func (c *Channel) GotoPlaylist(ctx context.Context, n int, now bool) (engine.Item, error) {
	var it engine.Item
	err := c.do(ctx, func(runCtx context.Context) error {
		if n < 1 || n > len(c.cfg.Playlist) {
			return ErrNoSuchEntry
		}
		if now && c.st.State != Playing && c.st.State != Slate {
			return ErrNotPlaying
		}
		it = c.cfg.Playlist[n-1]
		c.giveBackNext()
		c.pos = n - 1
		c.jumpNow = true
		c.refill(runCtx)
		if now && c.st.State == Playing {
			c.cutShort = true
			return c.eng.Skip(runCtx)
		}
		return nil
	})
	return it, err
}

// SetPlaylist replaces the Playlist; it plays from its start once the current Item ends.
func (c *Channel) SetPlaylist(ctx context.Context, items []engine.Item) error {
	return c.do(ctx, func(runCtx context.Context) error {
		c.cfg.Playlist = append([]engine.Item{}, items...)
		c.pos = 0
		if c.next != nil && c.next.fromPlaylist {
			c.next = nil
		}
		c.refill(runCtx)
		c.publish(Event{Type: EvPlaylist})
		c.save(runCtx)
		return nil
	})
}

// ReplacePlaylist swaps in an edited Playlist and keeps the place: the Playlist Item that was
// due next stays next when it is still there.
func (c *Channel) ReplacePlaylist(ctx context.Context, items []engine.Item) error {
	return c.do(ctx, func(runCtx context.Context) error {
		old := c.cfg.Playlist
		held := c.next != nil && c.next.fromPlaylist // the engine already holds the next Item
		cand := ""
		switch {
		case held:
			cand = c.next.item.ID
		case c.pos < len(old):
			cand = old[c.pos].ID
		}
		items = append([]engine.Item{}, items...)
		c.cfg.Playlist = items

		idx := -1
		for i, it := range items {
			if cand != "" && it.ID == cand {
				idx = i
				break
			}
		}
		switch {
		case len(items) == 0:
			c.pos = 0
			if held {
				c.next = nil
			}
		case idx >= 0 && held:
			c.pos = idx + 1 // the held Item stays, the Playlist continues after it
		case idx >= 0:
			c.pos = idx
		case cand == "" && !held && len(old) > 0:
			c.pos = len(items) // it was exhausted and still is
		default:
			c.pos = min(c.pos, len(items)-1)
			if held {
				c.next = nil // the Item it held is gone; a replacement is handed over below
			}
		}
		c.refill(runCtx)
		c.publish(Event{Type: EvPlaylist})
		c.save(runCtx)
		return nil
	})
}

func (c *Channel) Playlist(ctx context.Context) ([]engine.Item, error) {
	var out []engine.Item
	err := c.do(ctx, func(context.Context) error {
		out = append(out, c.cfg.Playlist...)
		return nil
	})
	return out, err
}

func (c *Channel) Skip(ctx context.Context) error {
	return c.do(ctx, func(runCtx context.Context) error {
		if c.st.State != Playing {
			return ErrNotPlaying
		}
		c.cutShort = true
		return c.eng.Skip(runCtx)
	})
}

// SkipCredits jumps past the credits segment the current Item is in: to the end of the segment
// (the Item is reloaded there), or to the next Item when the segment runs to the end. It is not
// a Skip, so nothing that limits skips applies.
func (c *Channel) SkipCredits(ctx context.Context) error {
	return c.do(ctx, func(runCtx context.Context) error {
		cur := c.st.Current
		if c.st.State != Playing || cur == nil {
			return ErrNotPlaying
		}
		pos := c.eng.Status().Position
		for _, seg := range cur.Credits {
			end := seg.End
			if seg.OpenEnd {
				end = cur.Duration
			}
			if pos < seg.Start || pos >= end {
				continue
			}
			c.publish(Event{Type: EvCreditsSkipped, Item: cur})
			if seg.OpenEnd {
				return c.eng.Skip(runCtx)
			}
			// the engine will play the Item again from the end of the segment; the Item it held as
			// next must not be lost when the next one is handed over after that restart
			c.giveBackNext()
			c.reload = true
			it := *cur
			it.Offset = seg.End
			return c.eng.Load(runCtx, it)
		}
		return ErrNotInCredits
	})
}

// giveBackNext returns the Item the engine holds as next to where it came from.
func (c *Channel) giveBackNext() {
	if c.next == nil {
		return
	}
	if c.next.fromPlaylist {
		c.pos = c.unpickedPos()
	} else {
		c.queue = append([]engine.Item{c.next.item}, c.queue...)
	}
	c.next = nil
}

func (c *Channel) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, func(context.Context) error {
		s = c.view()
		return nil
	})
	return s, err
}

// view is the Status as callers see it; owner goroutine only.
func (c *Channel) view() Status {
	s := c.st
	s.Queue = append([]engine.Item(nil), c.queue...)
	if c.next != nil {
		n := c.next.item
		s.Next = &n
	}
	if c.st.Current != nil {
		s.Position = c.eng.Status().Position
	}
	s.PlaylistIndex, s.PlaylistLen = c.curIdx, c.curSize
	s.Votes = c.voteStatus()
	return s
}

func (c *Channel) updateOverlay(ctx context.Context) {
	if c.cfg.Overlay == nil {
		return
	}
	o := c.cfg.Overlay(c.view())
	if o == c.overlay {
		return
	}
	if err := c.eng.SetOverlay(ctx, o); err != nil {
		c.st.LastError = err
		return
	}
	c.overlay = o
}

// Subscribe returns a channel of Events until cancel is called or the Channel stops (then the
// channel is closed).
func (c *Channel) Subscribe(ctx context.Context) (events <-chan Event, cancel func(), err error) {
	ch := make(chan Event, 64)
	err = c.do(ctx, func(context.Context) error {
		c.subs[ch] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return ch, func() {
		// the owner closes ch when it stops; otherwise remove it here
		c.do(context.Background(), func(context.Context) error {
			if _, ok := c.subs[ch]; ok {
				delete(c.subs, ch)
				close(ch)
			}
			return nil
		})
	}, nil
}
