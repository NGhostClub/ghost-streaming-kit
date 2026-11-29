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

func TestResumeFallsBackToTheStartOfTheItem(t *testing.T) {
	cur := item("b")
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
