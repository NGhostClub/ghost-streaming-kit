package core_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine/fake"
)

func item(id string) engine.Item { return engine.Item{ID: id, Title: id} }

func ids(items []engine.Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

type harness struct {
	t   *testing.T
	ch  *core.Channel
	eng *fake.Engine
	clk *clock.Fake
	ctx context.Context
}

func start(t *testing.T, playlist ...engine.Item) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	eng := fake.New()
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ch := core.New(core.Config{Playlist: playlist}, eng, clk)
	done := make(chan error, 1)
	go func() { done <- ch.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return &harness{t: t, ch: ch, eng: eng, clk: clk, ctx: ctx}
}

// eventually polls until cond holds; the channel handles events asynchronously.
func (h *harness) eventually(what string, cond func(core.Status) bool) core.Status {
	h.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s, err := h.ch.Status(h.ctx)
		if err != nil {
			h.t.Fatalf("Status: %v", err)
		}
		if cond(s) {
			return s
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s (state=%s current=%v next=%v)", what, s.State, s.Current, s.Next)
		}
		time.Sleep(time.Millisecond)
	}
}

func (h *harness) started(id string) {
	h.t.Helper()
	h.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item(id)})
	h.eventually("item "+id+" playing", func(s core.Status) bool {
		return s.State == core.Playing && s.Current != nil && s.Current.ID == id
	})
}

func TestPlaylistLoadsFirstThenHandsNextAndWraps(t *testing.T) {
	h := start(t, item("a"), item("b"))
	h.eventually("starting", func(s core.Status) bool { return s.State == core.Starting })
	if got := ids(h.eng.Loaded()); len(got) != 1 || got[0] != "a" {
		t.Fatalf("loaded = %v, want [a]", got)
	}

	h.started("a")
	s := h.eventually("next b", func(s core.Status) bool { return s.Next != nil })
	if s.Next.ID != "b" {
		t.Fatalf("next = %s, want b", s.Next.ID)
	}

	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("a")})
	h.started("b")
	h.eventually("next a (wrap)", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "a" })
	if got := ids(h.eng.Enqueued()); len(got) != 2 || got[0] != "b" || got[1] != "a" {
		t.Fatalf("enqueued = %v, want [b a]", got)
	}
}

func TestQueuedItemPlaysBeforePlaylistContinues(t *testing.T) {
	h := start(t, item("a"), item("b"), item("c"))
	h.started("a")
	h.eventually("next b", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })

	if err := h.ch.Enqueue(h.ctx, item("x")); err != nil {
		t.Fatal(err)
	}
	h.eventually("next x replaces b", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "x" })

	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("a")})
	h.started("x")
	// b was given back to the Playlist, so it is still next in line
	h.eventually("next b again", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })
}

func TestEmptyPlaylistShowsSlateUntilSomethingIsQueued(t *testing.T) {
	h := start(t)
	h.eventually("slate", func(s core.Status) bool { return s.State == core.Slate })

	if err := h.ch.Enqueue(h.ctx, item("x")); err != nil {
		t.Fatal(err)
	}
	h.eventually("starting x", func(s core.Status) bool { return s.State == core.Starting })
	if got := ids(h.eng.Loaded()); len(got) != 1 || got[0] != "x" {
		t.Fatalf("loaded = %v, want [x]", got)
	}
	h.started("x")
}

func TestItemEndingWithNothingNextShowsSlate(t *testing.T) {
	h := start(t) // empty Playlist: only queued Items play
	h.eventually("slate", func(s core.Status) bool { return s.State == core.Slate })
	if err := h.ch.Enqueue(h.ctx, item("x")); err != nil {
		t.Fatal(err)
	}
	h.started("x")
	if got := h.eng.Enqueued(); len(got) != 0 {
		t.Fatalf("enqueued = %v, want none", ids(got))
	}

	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("x")})
	s := h.eventually("slate again", func(s core.Status) bool { return s.State == core.Slate })
	if s.Current != nil {
		t.Fatalf("current = %v, want none", s.Current)
	}
}

func TestFailedItemIsRecordedAndPlaybackContinues(t *testing.T) {
	h := start(t, item("a"), item("b"))
	h.started("a")
	h.eventually("next b", func(s core.Status) bool { return s.Next != nil })

	boom := errors.New("corrupt file")
	h.eng.Emit(engine.Event{Kind: engine.ItemFailed, Item: item("a"), Err: boom})
	h.started("b")
	s := h.eventually("error kept", func(s core.Status) bool { return s.LastError != nil })
	if !errors.Is(s.LastError, boom) {
		t.Fatalf("LastError = %v, want %v", s.LastError, boom)
	}
}

func TestSkipOnlyWhilePlaying(t *testing.T) {
	h := start(t, item("a"))
	if err := h.ch.Skip(h.ctx); !errors.Is(err, core.ErrNotPlaying) {
		t.Fatalf("Skip while starting = %v, want ErrNotPlaying", err)
	}
	h.started("a")
	if err := h.ch.Skip(h.ctx); err != nil {
		t.Fatal(err)
	}
	if h.eng.Skips() != 1 {
		t.Fatalf("engine skips = %d, want 1", h.eng.Skips())
	}
}

func TestStateSinceFollowsTheClock(t *testing.T) {
	h := start(t, item("a"))
	h.eventually("starting", func(s core.Status) bool { return s.State == core.Starting })
	h.clk.Advance(90 * time.Second)
	h.started("a")
	s, err := h.ch.Status(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := h.clk.Now(); !s.Since.Equal(want) {
		t.Fatalf("Since = %v, want %v", s.Since, want)
	}
}

func TestCommandsAfterStopReturnErrStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := core.New(core.Config{}, fake.New(), clock.NewFake(time.Time{}))
	done := make(chan error, 1)
	go func() { done <- ch.Run(ctx) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := ch.Skip(context.Background()); !errors.Is(err, core.ErrStopped) {
		t.Fatalf("Skip after stop = %v, want ErrStopped", err)
	}
}

// memCheckpoint is an in-memory core.Checkpointer.
type memCheckpoint struct {
	mu    sync.Mutex
	cp    *core.Checkpoint
	saves int
}

func (m *memCheckpoint) Save(_ context.Context, cp core.Checkpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cp, m.saves = &cp, m.saves+1
	return nil
}

func (m *memCheckpoint) Load(context.Context) (core.Checkpoint, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cp == nil {
		return core.Checkpoint{}, false, nil
	}
	return *m.cp, true, nil
}

func (m *memCheckpoint) get() (core.Checkpoint, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cp == nil {
		return core.Checkpoint{}, m.saves
	}
	return *m.cp, m.saves
}

func startWith(t *testing.T, cp core.Checkpointer, playlist ...engine.Item) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	eng := fake.New()
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ch := core.New(core.Config{Playlist: playlist, Checkpoint: cp}, eng, clk)
	done := make(chan error, 1)
	go func() { done <- ch.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return &harness{t: t, ch: ch, eng: eng, clk: clk, ctx: ctx}
}

func TestCheckpointHandsTheEngineItemBackAndTracksPosition(t *testing.T) {
	mem := &memCheckpoint{}
	h := startWith(t, mem, item("a"), item("b"), item("c"))
	h.started("a")
	h.eventually("next b", func(s core.Status) bool { return s.Next != nil })
	if err := h.ch.Enqueue(h.ctx, item("x")); err != nil {
		t.Fatal(err)
	}
	h.eventually("next x", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "x" })

	h.eng.SetStatus(engine.Status{Position: 95 * time.Second})
	h.clk.Advance(5 * time.Second)
	waitFor(t, func() bool { cp, _ := mem.get(); return cp.Offset == 95*time.Second })

	cp, _ := mem.get()
	if cp.Current == nil || cp.Current.ID != "a" {
		t.Fatalf("current = %v, want a", cp.Current)
	}
	// x was handed to the engine but not played: it is first in the saved queue again, and b
	// (given back when x replaced it) is still the next Playlist Item
	if got := ids(cp.Queue); len(got) != 1 || got[0] != "x" {
		t.Fatalf("queue = %v, want [x]", got)
	}
	if cp.PlaylistPos != 1 {
		t.Fatalf("playlist pos = %d, want 1 (b)", cp.PlaylistPos)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestResumeLoadsTheSavedItemAtItsOffset(t *testing.T) {
	cur := item("b")
	cur.Duration = 20 * time.Minute
	mem := &memCheckpoint{cp: &core.Checkpoint{Current: &cur, Offset: 95 * time.Second, PlaylistPos: 2, Queue: []engine.Item{item("x")}}}
	h := startWith(t, mem, item("a"), item("b"), item("c"))
	h.eventually("starting", func(s core.Status) bool { return s.State == core.Starting })
	loaded := h.eng.Loaded()
	if len(loaded) != 1 || loaded[0].ID != "b" || loaded[0].Offset != 95*time.Second {
		t.Fatalf("loaded = %+v, want b at 95 s", loaded)
	}
	h.started("b")
	// the saved queue comes before the Playlist, which continues at the saved position
	h.eventually("next x", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "x" })
	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("b")})
	h.started("x")
	h.eventually("next c", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "c" })
}

func TestResumeNearTheEndGoesToTheNextItem(t *testing.T) {
	cur := item("b")
	cur.Duration = 20 * time.Minute
	mem := &memCheckpoint{cp: &core.Checkpoint{Current: &cur, Offset: 20*time.Minute - 4*time.Second, PlaylistPos: 2}}
	h := startWith(t, mem, item("a"), item("b"), item("c"))
	h.eventually("starting", func(s core.Status) bool { return s.State == core.Starting })
	loaded := h.eng.Loaded()
	if len(loaded) != 1 || loaded[0].ID != "c" || loaded[0].Offset != 0 {
		t.Fatalf("loaded = %+v, want c from the start", loaded)
	}
}

func TestResumeFallsBackToTheStartOfTheItem(t *testing.T) {
	cur := item("b")
	cur.Duration = 20 * time.Minute
	mem := &memCheckpoint{cp: &core.Checkpoint{Current: &cur, Offset: 95 * time.Second}}
	h := startWith(t, mem, item("a"), item("b"))
	h.eventually("starting", func(s core.Status) bool { return s.State == core.Starting })

	failed := item("b")
	failed.Offset = 95 * time.Second
	h.eng.Emit(engine.Event{Kind: engine.ItemFailed, Item: failed, Err: errors.New("seek failed")})
	waitFor(t, func() bool { return len(h.eng.Loaded()) == 2 })
	if got := h.eng.Loaded()[1]; got.ID != "b" || got.Offset != 0 {
		t.Fatalf("retry = %+v, want b from the start", got)
	}
	// a second failure is an ordinary skip, not another retry
	h.eng.Emit(engine.Event{Kind: engine.ItemFailed, Item: item("b"), Err: errors.New("corrupt")})
	h.eventually("slate or next", func(s core.Status) bool { return s.State == core.Slate })
	if len(h.eng.Loaded()) != 2 {
		t.Fatalf("loaded = %v, want no further retry", ids(h.eng.Loaded()))
	}
}

func TestStopSavesAFinalCheckpoint(t *testing.T) {
	mem := &memCheckpoint{}
	ctx, cancel := context.WithCancel(context.Background())
	eng := fake.New()
	ch := core.New(core.Config{Playlist: []engine.Item{item("a")}, Checkpoint: mem}, eng, clock.NewFake(time.Time{}))
	done := make(chan error, 1)
	go func() { done <- ch.Run(ctx) }()
	eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item("a")})
	waitFor(t, func() bool { _, n := mem.get(); return n > 0 })
	_, before := mem.get()
	cancel()
	<-done
	if _, after := mem.get(); after <= before {
		t.Fatalf("saves %d -> %d, want a final save on stop", before, after)
	}
}

func nextEvent(t *testing.T, ch <-chan core.Event) core.Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
	return core.Event{}
}

func TestSubscribersAreToldWhatHappens(t *testing.T) {
	h := start(t, item("a"))
	events, cancel, err := h.ch.Subscribe(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	h.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item("a")})
	var got []string
	for len(got) < 2 {
		ev := nextEvent(t, events)
		switch ev.Type {
		case core.EvState:
			got = append(got, "state:"+string(ev.State))
		case core.EvStarted:
			got = append(got, "started:"+ev.Item.ID)
		}
	}
	if got[0] != "state:playing" || got[1] != "started:a" {
		t.Fatalf("events = %v", got)
	}

	h.eng.Emit(engine.Event{Kind: engine.ItemFailed, Item: item("a"), Err: errors.New("boom")})
	for {
		if ev := nextEvent(t, events); ev.Type == core.EvFailed {
			if ev.Error != "boom" || ev.Item.ID != "a" {
				t.Fatalf("failed event = %+v", ev)
			}
			break
		}
	}
}

func TestSubscribeChannelClosesWhenTheChannelStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := core.New(core.Config{}, fake.New(), clock.NewFake(time.Time{}))
	done := make(chan error, 1)
	go func() { done <- ch.Run(ctx) }()
	events, stop, err := ch.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	<-done
	for range events { // drains and ends because the Channel closed it
	}
	stop() // safe after the Channel stopped
}

func TestSetPlaylistReplacesWhatTheEngineHolds(t *testing.T) {
	h := start(t, item("a"), item("b"))
	h.started("a")
	h.eventually("next b", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })

	if err := h.ch.SetPlaylist(h.ctx, []engine.Item{item("x"), item("y")}); err != nil {
		t.Fatal(err)
	}
	h.eventually("next x", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "x" })
	pl, err := h.ch.Playlist(h.ctx)
	if err != nil || len(pl) != 2 || pl[0].ID != "x" {
		t.Fatalf("playlist = %v err %v", ids(pl), err)
	}
	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("a")})
	h.started("x")
	h.eventually("next y", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "y" })
}

func TestSetPlaylistStartsPlayingFromSlate(t *testing.T) {
	h := start(t)
	h.eventually("slate", func(s core.Status) bool { return s.State == core.Slate })
	if err := h.ch.SetPlaylist(h.ctx, []engine.Item{item("x")}); err != nil {
		t.Fatal(err)
	}
	h.eventually("starting", func(s core.Status) bool { return s.State == core.Starting })
	if got := ids(h.eng.Loaded()); len(got) != 1 || got[0] != "x" {
		t.Fatalf("loaded = %v", got)
	}
}

func TestStatusShowsQueueAndPosition(t *testing.T) {
	h := start(t, item("a"))
	h.started("a")
	h.eng.SetStatus(engine.Status{Position: 42 * time.Second})
	if err := h.ch.Enqueue(h.ctx, item("x")); err != nil {
		t.Fatal(err)
	}
	// the Playlist Item the engine held is replaced by x, so x is next and nothing waits behind it
	s := h.eventually("x next", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "x" })
	if s.Position != 42*time.Second || len(s.Queue) != 0 {
		t.Fatalf("position = %v queue = %v, want 42s and an empty queue", s.Position, ids(s.Queue))
	}
	if err := h.ch.Enqueue(h.ctx, item("y")); err != nil {
		t.Fatal(err)
	}
	s = h.eventually("y queued", func(s core.Status) bool { return len(s.Queue) == 1 })
	if s.Queue[0].ID != "y" {
		t.Fatalf("queue = %v, want [y]", ids(s.Queue))
	}
}

func TestReplacePlaylistKeepsTheHeldItemAndContinuesAfterIt(t *testing.T) {
	h := start(t, item("a"), item("b"), item("c"))
	h.started("a")
	h.eventually("next b", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })

	// items are added around the held one: it stays next, the Playlist goes on after it
	if err := h.ch.ReplacePlaylist(h.ctx, []engine.Item{item("z"), item("a"), item("b"), item("y"), item("c")}); err != nil {
		t.Fatal(err)
	}
	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("a")})
	h.started("b")
	h.eventually("next y", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "y" })
}

func TestReplacePlaylistWithoutTheHeldItemHandsOverAReplacement(t *testing.T) {
	h := start(t, item("a"), item("b"), item("c"))
	h.started("a")
	h.eventually("next b", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })

	if err := h.ch.ReplacePlaylist(h.ctx, []engine.Item{item("a"), item("c")}); err != nil {
		t.Fatal(err)
	}
	h.eventually("next c", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "c" })
	if got := ids(h.eng.Enqueued()); got[len(got)-1] != "c" {
		t.Fatalf("enqueued = %v, want the engine told about c", got)
	}
}

func TestReplacePlaylistToEmptyLeavesNothingNext(t *testing.T) {
	h := start(t, item("a"), item("b"))
	h.started("a")
	if err := h.ch.ReplacePlaylist(h.ctx, nil); err != nil {
		t.Fatal(err)
	}
	h.eventually("no next", func(s core.Status) bool { return s.Next == nil })
	if err := h.ch.ReplacePlaylist(h.ctx, []engine.Item{item("n")}); err != nil {
		t.Fatal(err)
	}
	h.eventually("next n", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "n" })
}

func TestOverlayFollowsStatusAndOnlyChangesWhenTheTextDoes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	eng := fake.New()
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ch := core.New(core.Config{
		Playlist: []engine.Item{item("a")},
		Overlay: func(s core.Status) engine.Overlay {
			if s.Current == nil {
				return engine.Overlay{Text: "slate"}
			}
			return engine.Overlay{Text: s.Current.Title + " @" + s.Position.String(), Bottom: string(s.State)}
		},
	}, eng, clk)
	done := make(chan error, 1)
	go func() { done <- ch.Run(ctx) }()
	defer func() { cancel(); <-done }()
	h := &harness{t: t, ch: ch, eng: eng, clk: clk, ctx: ctx}

	waitFor(t, func() bool { return eng.Overlay() == "slate" })
	h.started("a")
	waitFor(t, func() bool { return eng.Overlay() == "a @0s" })

	eng.SetStatus(engine.Status{Position: 7 * time.Second})
	clk.Advance(time.Second) // the next overlay tick picks the position up
	waitFor(t, func() bool { return eng.Overlay() == "a @7s" && eng.OverlayBottom() == "playing" })
}

func withCredits(id string) engine.Item {
	it := item(id)
	it.Duration = 100 * time.Second
	it.Credits = []engine.Segment{
		{Start: 40 * time.Second, End: 50 * time.Second},                 // a mid-credits scene follows
		{Start: 90 * time.Second, End: 100 * time.Second, OpenEnd: true}, // the closing credits
	}
	return it
}

func TestSkipCreditsReloadsTheItemAtTheEndOfTheSegmentAndKeepsTheNextOne(t *testing.T) {
	h := start(t, withCredits("a"), item("b"))
	h.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: withCredits("a")})
	h.eventually("next b", func(s core.Status) bool { return s.State == core.Playing && s.Next != nil && s.Next.ID == "b" })

	h.eng.SetStatus(engine.Status{Position: 45 * time.Second})
	if err := h.ch.SkipCredits(h.ctx); err != nil {
		t.Fatal(err)
	}
	loaded := h.eng.Loaded()
	last := loaded[len(loaded)-1]
	if last.ID != "a" || last.Offset != 50*time.Second {
		t.Fatalf("loaded %+v, want a again at 50 s", last)
	}
	// the engine restarts the Item: when it reports it started, b is still what comes next
	h.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: last})
	h.eventually("b still next", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })
	if s, _ := h.ch.Status(h.ctx); s.State != core.Playing {
		t.Fatalf("state = %s", s.State)
	}
}

func TestSkipCreditsInOpenEndedCreditsSkipsToTheNextItem(t *testing.T) {
	h := start(t, withCredits("a"), item("b"))
	h.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: withCredits("a")})
	h.eventually("playing", func(s core.Status) bool { return s.State == core.Playing })
	h.eng.SetStatus(engine.Status{Position: 95 * time.Second})
	if err := h.ch.SkipCredits(h.ctx); err != nil {
		t.Fatal(err)
	}
	if h.eng.Skips() != 1 || len(h.eng.Loaded()) != 1 {
		t.Fatalf("skips = %d loaded = %d, want one skip and no reload", h.eng.Skips(), len(h.eng.Loaded()))
	}
}

func TestSkipCreditsOutsideCredits(t *testing.T) {
	h := start(t, withCredits("a"))
	if err := h.ch.SkipCredits(h.ctx); !errors.Is(err, core.ErrNotPlaying) {
		t.Fatalf("while starting: %v", err)
	}
	h.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: withCredits("a")})
	h.eventually("playing", func(s core.Status) bool { return s.State == core.Playing })
	for _, pos := range []time.Duration{10 * time.Second, 50 * time.Second, 89 * time.Second} {
		h.eng.SetStatus(engine.Status{Position: pos})
		if err := h.ch.SkipCredits(h.ctx); !errors.Is(err, core.ErrNotInCredits) {
			t.Errorf("at %v: %v, want ErrNotInCredits (the end of a segment is outside it)", pos, err)
		}
	}
	if h.eng.Skips() != 0 {
		t.Fatalf("skips = %d, want none", h.eng.Skips())
	}
}

func TestAnItemQueuedWhileTheFirstOneLoadsIsNotLost(t *testing.T) {
	h := start(t, item("a"), item("b"))
	h.eventually("starting", func(s core.Status) bool { return s.State == core.Starting })
	if err := h.ch.Enqueue(h.ctx, item("x")); err != nil {
		t.Fatal(err)
	}
	h.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: item("a")}) // the initial Item starts, x is still waiting
	h.eventually("x still next", func(s core.Status) bool { return s.State == core.Playing && s.Next != nil && s.Next.ID == "x" })
	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("a")})
	h.started("x")
	h.eventually("then the Playlist", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })
}

func TestExhaustedPlaylistGivesWayToTheNextOneOfTheRotation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng := fake.New()
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	steps := [][]engine.Item{{item("x"), item("y")}, {item("a"), item("b")}}
	calls := 0
	ch := core.New(core.Config{
		Playlist: []engine.Item{item("a"), item("b")},
		NextPlaylist: func(context.Context) (core.Step, bool) {
			calls++
			return core.Step{Items: steps[(calls-1)%2]}, true
		},
	}, eng, clk)
	go ch.Run(ctx)
	h := &harness{t: t, ch: ch, eng: eng, clk: clk, ctx: ctx}

	for _, id := range []string{"a", "b", "x", "y", "a"} {
		h.started(id)
	}
	if calls != 2 {
		t.Fatalf("the rotation was asked %d times, want 2 (after b and after y)", calls)
	}
}

func TestEditingAnExhaustedPlaylistDoesNotRewindIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng := fake.New()
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	calls := 0
	ch := core.New(core.Config{
		Playlist: []engine.Item{item("a")},
		NextPlaylist: func(context.Context) (core.Step, bool) {
			calls++
			return core.Step{Items: []engine.Item{item("n")}}, true
		},
	}, eng, clk)
	go ch.Run(ctx)
	h := &harness{t: t, ch: ch, eng: eng, clk: clk, ctx: ctx}

	h.started("a")
	h.eventually("n held", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "n" })
	if err := ch.ReplacePlaylist(ctx, []engine.Item{item("n"), item("m")}); err != nil {
		t.Fatal(err)
	}
	h.started("n")
	s := h.eventually("m next", func(s core.Status) bool { return s.Next != nil })
	if s.Next.ID != "m" || calls != 1 {
		t.Fatalf("next = %s after %d rotation calls, want m after 1", s.Next.ID, calls)
	}
}

func TestStatusPlacesTheItemInItsPlaylist(t *testing.T) {
	h := start(t, item("a"), item("b"), item("c"))
	h.started("a")
	if s, _ := h.ch.Status(h.ctx); s.PlaylistIndex != 1 || s.PlaylistLen != 3 {
		t.Fatalf("a is %d/%d, want 1/3", s.PlaylistIndex, s.PlaylistLen)
	}
	h.started("b")
	if s, _ := h.ch.Status(h.ctx); s.PlaylistIndex != 2 {
		t.Fatalf("b is %d, want 2", s.PlaylistIndex)
	}
	if err := h.ch.Enqueue(h.ctx, item("q")); err != nil {
		t.Fatal(err)
	}
	h.started("q")
	if s, _ := h.ch.Status(h.ctx); s.PlaylistIndex != 0 {
		t.Fatalf("a queued item is %d/%d, want no place", s.PlaylistIndex, s.PlaylistLen)
	}
}

func TestGotoPlaylistPlaysThatItemNextAheadOfTheQueueAndContinuesAfterIt(t *testing.T) {
	h := start(t, item("a"), item("b"), item("c"), item("d"), item("e"))
	h.started("a")
	if err := h.ch.Enqueue(h.ctx, item("x")); err != nil {
		t.Fatal(err)
	}
	h.eventually("next x", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "x" })

	got, err := h.ch.GotoPlaylist(h.ctx, 4, false)
	if err != nil || got.ID != "d" {
		t.Fatalf("goto = %v, %v", got.ID, err)
	}
	h.eventually("next d", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "d" })
	if h.eng.Skips() != 0 {
		t.Fatal("goto without now cut the playing item")
	}
	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("a")})
	h.started("d")
	// the queued Item kept its place, then the Playlist goes on after d
	h.eventually("next x", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "x" })
	h.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: item("d")})
	h.started("x")
	h.eventually("next e", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "e" })
}

func TestGotoPlaylistNowSkipsThePlayingItem(t *testing.T) {
	h := start(t, item("a"), item("b"), item("c"))
	h.started("a")
	h.eventually("next b", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })
	if _, err := h.ch.GotoPlaylist(h.ctx, 3, true); err != nil {
		t.Fatal(err)
	}
	if h.eng.Skips() != 1 {
		t.Fatalf("skips = %d, want 1", h.eng.Skips())
	}
	h.eventually("next c", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "c" })
}

func TestGotoPlaylistRejectsNumbersOutsideThePlaylist(t *testing.T) {
	h := start(t, item("a"), item("b"))
	h.started("a")
	for _, n := range []int{0, 3, -1} {
		if _, err := h.ch.GotoPlaylist(h.ctx, n, false); !errors.Is(err, core.ErrNoSuchEntry) {
			t.Fatalf("goto %d = %v, want ErrNoSuchEntry", n, err)
		}
	}
}

func TestQueueRemoveAndClear(t *testing.T) {
	h := start(t, item("a"), item("b"))
	h.started("a")
	for _, id := range []string{"x", "y", "z"} {
		if err := h.ch.Enqueue(h.ctx, item(id)); err != nil {
			t.Fatal(err)
		}
	}
	// x is held by the engine as next; the queue lists y, z
	h.eventually("queue y z", func(s core.Status) bool { return len(s.Queue) == 2 })
	if err := h.ch.QueueRemove(h.ctx, 1); err != nil {
		t.Fatal(err)
	}
	s := h.eventually("queue z", func(s core.Status) bool { return len(s.Queue) == 1 })
	if s.Queue[0].ID != "z" {
		t.Fatalf("queue = %v, want [z]", ids(s.Queue))
	}
	if err := h.ch.QueueRemove(h.ctx, 5); !errors.Is(err, core.ErrNoSuchEntry) {
		t.Fatalf("remove 5 = %v, want ErrNoSuchEntry", err)
	}
	if err := h.ch.QueueClear(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.eventually("empty queue, playlist next", func(s core.Status) bool {
		return len(s.Queue) == 0 && s.Next != nil && s.Next.ID == "b"
	})
}
