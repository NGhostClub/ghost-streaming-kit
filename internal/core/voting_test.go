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
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

// saved records what the Channel hands to the state database.
type saved struct {
	mu       sync.Mutex
	chance   float64
	settings *voting.Settings
	voters   []voting.Voter
	activate []string
}

func (s *saved) get() (chance float64, voters int, activated []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chance, len(s.voters), append([]string(nil), s.activate...)
}

type vrig struct {
	*harness
	saved *saved
}

func longItem(id string) engine.Item {
	it := item(id)
	it.Duration = 100 * time.Second
	return it
}

func startVoting(t *testing.T, set voting.Settings, chance float64, rnd float64, playlist ...engine.Item) *vrig {
	t.Helper()
	sv := &saved{chance: 1}
	ctx, cancel := context.WithCancel(context.Background())
	eng := fake.New()
	clk := clock.NewFake(time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC))
	ch := core.New(core.Config{Playlist: playlist, Voting: &core.VotingConfig{
		Settings: set, Chance: chance, Rand: func() float64 { return rnd },
		SaveChance:   func(c float64) { sv.mu.Lock(); sv.chance = c; sv.mu.Unlock() },
		SaveSettings: func(s voting.Settings) { sv.mu.Lock(); sv.settings = &s; sv.mu.Unlock() },
		RecordVoter:  func(v voting.Voter) { sv.mu.Lock(); sv.voters = append(sv.voters, v); sv.mu.Unlock() },
		ActivatePlaylist: func(_ context.Context, name string) error {
			sv.mu.Lock()
			sv.activate = append(sv.activate, name)
			sv.mu.Unlock()
			return nil
		},
	}}, eng, clk)
	done := make(chan error, 1)
	go func() { done <- ch.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return &vrig{harness: &harness{t: t, ch: ch, eng: eng, clk: clk, ctx: ctx}, saved: sv}
}

func skipOn() voting.Settings {
	s := voting.DefaultSettings()
	s.Skip.Enabled = true
	return s
}

func voter(n string) voting.Voter { return voting.Voter{Platform: "twitch", ID: n} }

func (r *vrig) skipVotes(n int, forSkip bool) (res voting.SkipResult, err error) {
	for i := 0; i < n; i++ {
		res, err = r.ch.CastSkip(r.ctx, voter(string(rune('a'+i))), forSkip)
	}
	return
}

func TestAPassedSkipVoteSkipsAndCostsChance(t *testing.T) {
	r := startVoting(t, skipOn(), 1, 0.5, longItem("a"), longItem("b"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("playing", func(s core.Status) bool { return s.State == core.Playing && s.Votes.Skip.Open })

	res, err := r.skipVotes(3, true)
	if err != nil || !res.Passed || !res.Skipped {
		t.Fatalf("result = %+v err %v", res, err)
	}
	if r.eng.Skips() != 1 {
		t.Fatalf("engine skips = %d, want 1", r.eng.Skips())
	}
	if chance, voters, _ := r.saved.get(); chance != 0.8 || voters != 3 {
		t.Fatalf("saved chance %v voters %d, want 0.8 and 3 recorded identities", chance, voters)
	}
	st, _ := r.ch.Status(r.ctx)
	if st.Votes.Skip.Open || st.Votes.Notice == "" {
		t.Fatalf("votes = %+v, want the vote closed and a notice up", st.Votes)
	}
	// the skipped Item earns nothing back
	r.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: longItem("a")})
	r.started("b")
	if chance, _, _ := r.saved.get(); chance != 0.8 {
		t.Fatalf("chance after a skipped Item = %v, want it unchanged", chance)
	}
}

func TestAFailedRollDoesNotSkipButStillCostsChance(t *testing.T) {
	r := startVoting(t, skipOn(), 0.5, 0.9, longItem("a"), longItem("b")) // 0.9 >= 0.5: the roll fails
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("open", func(s core.Status) bool { return s.Votes.Skip.Open })

	res, _ := r.skipVotes(3, true)
	if !res.Passed || res.Skipped {
		t.Fatalf("result = %+v", res)
	}
	if r.eng.Skips() != 0 {
		t.Fatalf("engine skips = %d, want none", r.eng.Skips())
	}
	if chance, _, _ := r.saved.get(); chance != 0.4 {
		t.Fatalf("chance = %v, want 0.4", chance)
	}
}

func TestAnItemThatPlaysOutWithoutAPassedVoteRestoresChance(t *testing.T) {
	r := startVoting(t, skipOn(), 0.5, 0, longItem("a"), longItem("b"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("open", func(s core.Status) bool { return s.Votes.Skip.Open })
	r.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: longItem("a")})
	r.started("b")
	if chance, _, _ := r.saved.get(); chance < 0.5999 || chance > 0.6001 {
		t.Fatalf("chance = %v, want 0.6", chance)
	}

	// an admin's skip is not an Item that played out
	if err := r.ch.Skip(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: longItem("b")})
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("a again", func(s core.Status) bool { return s.Current != nil && s.Current.ID == "a" })
	if chance, _, _ := r.saved.get(); chance < 0.5999 || chance > 0.6001 {
		t.Fatalf("chance after an admin skip = %v, want 0.6 unchanged", chance)
	}
}

func TestSkipVotingIsOffUntilTheFlagIsSetAndThenStartsWithTheNextItem(t *testing.T) {
	r := startVoting(t, voting.DefaultSettings(), 1, 0, longItem("a"), longItem("b"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("playing", func(s core.Status) bool { return s.State == core.Playing })
	if _, err := r.ch.CastSkip(r.ctx, voter("x"), true); !errors.Is(err, voting.ErrDisabled) {
		t.Fatalf("flag off: %v", err)
	}

	on := skipOn()
	if err := r.ch.SetVotingSettings(r.ctx, on); err != nil {
		t.Fatal(err)
	}
	r.saved.mu.Lock()
	persisted := r.saved.settings
	r.saved.mu.Unlock()
	if persisted == nil || !persisted.Skip.Enabled {
		t.Fatal("the new settings were not handed to the state database")
	}
	if _, err := r.ch.CastSkip(r.ctx, voter("x"), true); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("turned on mid-Item: %v, want it to start with the next Item", err)
	}
	r.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: longItem("a")})
	r.started("b")
	if _, err := r.ch.CastSkip(r.ctx, voter("x"), true); err != nil {
		t.Fatalf("next Item: %v", err)
	}

	bad := on
	bad.Skip.Ratio = 7
	if err := r.ch.SetVotingSettings(r.ctx, bad); err == nil {
		t.Fatal("want an error for an invalid setting")
	}
	if got, _ := r.ch.VotingSettings(r.ctx); got.Skip.Ratio == 7 {
		t.Fatal("an invalid setting must not be applied")
	}
}

func TestTheSkipWindowCloses(t *testing.T) {
	r := startVoting(t, skipOn(), 1, 0, longItem("a"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("open", func(s core.Status) bool { return s.Votes.Skip.Open })
	r.clk.Advance(10 * time.Minute)
	if _, err := r.ch.CastSkip(r.ctx, voter("x"), true); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("after the window: %v", err)
	}
}

func nextOn() voting.Settings {
	s := voting.DefaultSettings()
	s.Next.Enabled = true
	return s
}

func TestNextVoteQueuesTheWinnerWhenItCloses(t *testing.T) {
	r := startVoting(t, nextOn(), 1, 0, longItem("a"), longItem("b"), longItem("c"), longItem("d"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	st := r.eventually("vote open", func(s core.Status) bool { return s.Votes.Next.Open })
	var ids []string
	for _, c := range st.Votes.Next.Candidates {
		ids = append(ids, c.ID)
	}
	if want := []string{"b", "c", "d"}; len(ids) != 3 || ids[0] != want[0] || ids[1] != want[1] || ids[2] != want[2] {
		t.Fatalf("candidates = %v, want [b c d]: what comes next first, the playing Item left out", ids)
	}
	if err := r.ch.CastNext(r.ctx, voter("1"), 2); err != nil {
		t.Fatal(err)
	}
	if err := r.ch.CastNext(r.ctx, voter("2"), 2); err != nil {
		t.Fatal(err)
	}
	if err := r.ch.CastNext(r.ctx, voter("3"), 9); !errors.Is(err, voting.ErrNoSuchCandidate) {
		t.Fatalf("bad candidate: %v", err)
	}

	r.clk.Advance(69 * time.Second)
	if s, _ := r.ch.Status(r.ctx); s.Next.ID != "b" {
		t.Fatalf("next = %s, want b until the vote closes", s.Next.ID)
	}
	r.clk.Advance(2 * time.Second) // 100 s long, closes 30 s before the end
	r.eventually("d next", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "d" })
	if s, _ := r.ch.Status(r.ctx); s.Votes.Notice == "" {
		t.Fatal("want a notice about the result")
	}

	// after d the Playlist goes on with b, which d took the place of
	r.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: longItem("a")})
	r.started("d")
	r.eventually("b next", func(s core.Status) bool { return s.Next != nil && s.Next.ID == "b" })
}

func TestAnEmptyNextVoteChangesNothingAndHandedItemsAreNotCandidatesTwice(t *testing.T) {
	r := startVoting(t, nextOn(), 1, 0, longItem("a"), longItem("b"), longItem("c"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("open", func(s core.Status) bool { return s.Votes.Next.Open })
	before := len(r.eng.Enqueued())
	r.clk.Advance(71 * time.Second)
	r.eventually("closed", func(s core.Status) bool { return !s.Votes.Next.Open })
	if got := len(r.eng.Enqueued()); got != before {
		t.Fatalf("the engine was told %d more times, want no change for an empty vote", got-before)
	}
}

func TestNoNextVoteWhileItemsAreQueuedByHand(t *testing.T) {
	r := startVoting(t, nextOn(), 1, 0, longItem("a"), longItem("b"), longItem("c"))
	if err := r.ch.Enqueue(r.ctx, longItem("x")); err != nil {
		t.Fatal(err)
	}
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("playing", func(s core.Status) bool { return s.State == core.Playing })
	if s, _ := r.ch.Status(r.ctx); s.Votes.Next.Open {
		t.Fatal("the queue decides what is next, so there is nothing to vote on")
	}
}

func TestNextVoteClosesWhenTheClosingCreditsStart(t *testing.T) {
	it := longItem("a")
	it.Credits = []engine.Segment{{Start: 60 * time.Second, End: 100 * time.Second, OpenEnd: true}}
	r := startVoting(t, nextOn(), 1, 0, it, longItem("b"), longItem("c"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: it})
	st := r.eventually("open", func(s core.Status) bool { return s.Votes.Next.Open })
	if got := st.Votes.Next.CloseAt.Sub(r.clk.Now()); got != 60*time.Second {
		t.Fatalf("closes in %v, want 60 s (where the credits start), not 70 s", got)
	}
}

func TestSkipCreditsKeepsTheSkipVoteOfTheSameItem(t *testing.T) {
	it := longItem("a")
	it.Credits = []engine.Segment{{Start: 40 * time.Second, End: 50 * time.Second}}
	r := startVoting(t, skipOn(), 1, 0, it, longItem("b"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: it})
	r.eventually("open", func(s core.Status) bool { return s.Votes.Skip.Open })
	r.skipVotes(2, true)

	r.eng.SetStatus(engine.Status{Position: 45 * time.Second})
	if err := r.ch.SkipCredits(r.ctx); err != nil {
		t.Fatal(err)
	}
	loaded := r.eng.Loaded()
	r.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: it})
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: loaded[len(loaded)-1]})
	r.eventually("restarted", func(s core.Status) bool { return s.Current != nil && s.State == core.Playing })
	st, _ := r.ch.Status(r.ctx)
	if st.Votes.Skip.For != 2 || !st.Votes.Skip.Open {
		t.Fatalf("skip vote = %+v, want the two votes kept: the same Item restarted, a Skip Credits is not a second chance", st.Votes.Skip)
	}
	if chance, _, _ := r.saved.get(); chance != 1 {
		t.Fatalf("chance = %v, want it untouched by the restart", chance)
	}
}

func TestPlaylistVoteActivatesTheWinner(t *testing.T) {
	r := startVoting(t, voting.DefaultSettings(), 1, 0, longItem("a"))
	if err := r.ch.OpenPlaylistVote(r.ctx, []string{"only"}, time.Hour); err == nil {
		t.Fatal("want an error for one playlist")
	}
	if err := r.ch.OpenPlaylistVote(r.ctx, []string{"horror", "anime"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	r.ch.CastPlaylist(r.ctx, voter("1"), 1)
	r.ch.CastPlaylist(r.ctx, voter("2"), 1)
	r.ch.CastPlaylist(r.ctx, voter("3"), 0)
	r.clk.Advance(time.Hour)
	waitFor(t, func() bool { _, _, act := r.saved.get(); return len(act) == 1 })
	if _, _, act := r.saved.get(); act[0] != "anime" {
		t.Fatalf("activated %v, want anime", act)
	}

	// closing early applies the result too; an empty vote changes nothing
	r.ch.OpenPlaylistVote(r.ctx, []string{"a", "b"}, time.Hour)
	if err := r.ch.ClosePlaylistVote(r.ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, act := r.saved.get(); len(act) != 1 {
		t.Fatalf("activated %v, an empty vote must not activate anything", act)
	}
}

func TestVotingOffWithoutAConfig(t *testing.T) {
	h := start(t, item("a"))
	if _, err := h.ch.CastSkip(h.ctx, voter("x"), true); !errors.Is(err, core.ErrVotingOff) {
		t.Fatalf("CastSkip: %v", err)
	}
	if err := h.ch.CastNext(h.ctx, voter("x"), 0); !errors.Is(err, core.ErrVotingOff) {
		t.Fatalf("CastNext: %v", err)
	}
	if _, err := h.ch.VotingSettings(h.ctx); !errors.Is(err, core.ErrVotingOff) {
		t.Fatalf("VotingSettings: %v", err)
	}
}

func bothOn() voting.Settings {
	s := voting.DefaultSettings()
	s.Skip.Enabled, s.Next.Enabled = true, true
	return s
}

func itemOfLength(id string, d time.Duration) engine.Item {
	it := item(id)
	it.Duration = d
	return it
}

func TestNextVoteOpensShortlyBeforeItClosesNotAtTheStart(t *testing.T) {
	long := itemOfLength("a", time.Hour)
	r := startVoting(t, nextOn(), 1, 0, long, longItem("b"), longItem("c"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: long})
	r.eventually("playing", func(s core.Status) bool { return s.State == core.Playing })
	r.clk.Advance(49*time.Minute + 29*time.Second) // closes at 59:30, opens 10 minutes before: 49:30
	if s, _ := r.ch.Status(r.ctx); s.Votes.Next.Open {
		t.Fatal("the vote must not be open before its time")
	}
	r.clk.Advance(2 * time.Second)
	st := r.eventually("open", func(s core.Status) bool { return s.Votes.Next.Open })
	if got := st.Votes.Next.CloseAt.Sub(r.clk.Now()); got < 9*time.Minute || got > 10*time.Minute {
		t.Fatalf("closes in %v, want about 10 minutes after opening", got)
	}
}

func TestTheNextVoteWaitsForTheEndOfTheSkipWindow(t *testing.T) {
	ep := itemOfLength("a", 20*time.Minute) // closes at 19:30, would open at 9:30, the skip window runs to 10:00
	r := startVoting(t, bothOn(), 1, 0, ep, longItem("b"), longItem("c"))
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: ep})
	st := r.eventually("skip open", func(s core.Status) bool { return s.Votes.Skip.Open })
	if st.Votes.Next.Open {
		t.Fatal("the two votes must not be open together")
	}
	r.clk.Advance(9*time.Minute + 59*time.Second)
	if s, _ := r.ch.Status(r.ctx); s.Votes.Next.Open || !s.Votes.Skip.Open {
		t.Fatalf("at 9:59 the skip window still runs: %+v", s.Votes)
	}
	r.clk.Advance(2 * time.Second)
	st = r.eventually("next opens", func(s core.Status) bool { return s.Votes.Next.Open })
	if st.Votes.Skip.Open {
		t.Fatal("the skip window is over when the next vote opens")
	}
}

func TestNoNextVoteWhenTheSkipWindowLeavesNoRoom(t *testing.T) {
	r := startVoting(t, bothOn(), 1, 0, longItem("a"), longItem("b"), longItem("c")) // 100 s items, a 10-minute skip window
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	r.eventually("skip open", func(s core.Status) bool { return s.Votes.Skip.Open })
	r.clk.Advance(time.Minute)
	if s, _ := r.ch.Status(r.ctx); s.Votes.Next.Open {
		t.Fatal("a short Item keeps its skip vote and gets no next vote")
	}
}

func TestPlaylistRestrictionsSwitchVotesOffForItsItems(t *testing.T) {
	r := startVoting(t, bothOn(), 1, 0, longItem("a"), longItem("b"), longItem("c"))
	if err := r.ch.SetRestrictions(r.ctx, voting.Restrictions{NoSkipVote: true, NoNextVote: true}); err != nil {
		t.Fatal(err)
	}
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("a")})
	st := r.eventually("playing", func(s core.Status) bool { return s.State == core.Playing })
	if st.Votes.Skip.Enabled || st.Votes.Skip.Open || st.Votes.Next.Open {
		t.Fatalf("votes = %+v, want both off for a restricted playlist", st.Votes)
	}
	if _, err := r.ch.CastSkip(r.ctx, voter("x"), true); !errors.Is(err, voting.ErrDisabled) {
		t.Fatalf("a skip ballot: %v, want it refused", err)
	}
	if set, _ := r.ch.VotingSettings(r.ctx); !set.Skip.Enabled || !set.Next.Enabled {
		t.Fatal("the Channel settings must stay as they are; the restriction belongs to the playlist")
	}
	// lifting the restriction brings the votes back from the next Item
	r.ch.SetRestrictions(r.ctx, voting.Restrictions{})
	r.eng.Emit(engine.Event{Kind: engine.ItemEnded, Item: longItem("a")})
	r.eng.Emit(engine.Event{Kind: engine.ItemStarted, Item: longItem("b")})
	r.eventually("skip open again", func(s core.Status) bool { return s.Votes.Skip.Open })
}

func TestVotingFlagsSwitchOnAndOffKeepingTheRest(t *testing.T) {
	r := startVoting(t, voting.DefaultSettings(), 1, 0, longItem("a"))
	yes, no := true, false
	set, err := r.ch.SetVotingFlags(r.ctx, &yes, nil)
	if err != nil || !set.Skip.Enabled || set.Next.Enabled {
		t.Fatalf("skip on: %+v err %v", set, err)
	}
	set, _ = r.ch.SetVotingFlags(r.ctx, &no, &yes)
	if set.Skip.Enabled || !set.Next.Enabled || set.Skip.MinVotes != 3 {
		t.Fatalf("skip off, next on: %+v, want the other settings kept", set)
	}
	r.saved.mu.Lock()
	persisted := r.saved.settings
	r.saved.mu.Unlock()
	if persisted == nil || !persisted.Next.Enabled {
		t.Fatal("the flags were not handed to the state database")
	}
	h := start(t, item("a"))
	if _, err := h.ch.SetVotingFlags(h.ctx, &yes, nil); !errors.Is(err, core.ErrVotingOff) {
		t.Fatalf("without voting configured: %v", err)
	}
}
