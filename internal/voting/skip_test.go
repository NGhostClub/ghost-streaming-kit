package voting_test

import (
	"errors"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

var t0 = time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)

func settings() voting.SkipSettings {
	s := voting.DefaultSettings().Skip
	s.Enabled = true
	return s
}

func user(n string) voting.Voter { return voting.Voter{Platform: "twitch", ID: n} }

// roll returns a rand func that yields the given values in turn.
func roll(vals ...float64) func() float64 {
	return func() float64 {
		v := vals[0]
		if len(vals) > 1 {
			vals = vals[1:]
		}
		return v
	}
}

func TestNothingHappensWhileTheFlagIsOffOrBeforeTheItemStarts(t *testing.T) {
	off := settings()
	off.Enabled = false
	v := voting.NewSkipVote(off, 1, roll(0))
	v.ItemStarted(t0)
	if _, err := v.Cast(t0, user("a"), true); !errors.Is(err, voting.ErrDisabled) {
		t.Fatalf("flag off: %v", err)
	}
	on := voting.NewSkipVote(settings(), 1, roll(0))
	if _, err := on.Cast(t0, user("a"), true); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("before the first Item: %v", err)
	}
}

func TestPassesOnMinVotesAndRatioAndRollsTheChance(t *testing.T) {
	v := voting.NewSkipVote(settings(), 1, roll(0.5)) // chance 1: every roll succeeds
	v.ItemStarted(t0)
	for _, n := range []string{"a", "b"} {
		if r, err := v.Cast(t0, user(n), true); err != nil || r.Passed {
			t.Fatalf("%s: %+v %v, want an open vote below min_votes", n, r, err)
		}
	}
	r, err := v.Cast(t0, user("c"), true)
	if err != nil || !r.Passed || !r.Skipped || r.For != 3 || r.Chance != 1 {
		t.Fatalf("third vote: %+v %v", r, err)
	}
	if got := v.Chance(); got != 0.8 {
		t.Fatalf("chance after a pass = %v, want 0.8", got)
	}
	if _, err := v.Cast(t0, user("d"), true); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("a second decision on the same Item: %v", err)
	}
}

func TestAgainstVotesKeepTheRatioFromBeingReached(t *testing.T) {
	v := voting.NewSkipVote(settings(), 1, roll(0))
	v.ItemStarted(t0)
	v.Cast(t0, user("a"), true)
	v.Cast(t0, user("b"), true)
	v.Cast(t0, user("x"), false)
	v.Cast(t0, user("y"), false)
	r, _ := v.Cast(t0, user("c"), true) // 3 for, 2 against: 60% is exactly the ratio
	if !r.Passed {
		t.Fatalf("3 for / 2 against should pass at ratio 0.6: %+v", r)
	}

	v = voting.NewSkipVote(settings(), 1, roll(0))
	v.ItemStarted(t0)
	for _, n := range []string{"a", "b", "c"} {
		v.Cast(t0, user(n), n != "c")
	} // 2 for, 1 against
	v.Cast(t0, user("x"), false)
	v.Cast(t0, user("y"), false)
	if r, _ := v.Cast(t0, user("d"), true); r.Passed {
		t.Fatalf("3 for / 4 against must not pass: %+v", r)
	}
}

func TestALaterBallotReplacesTheEarlierOne(t *testing.T) {
	v := voting.NewSkipVote(settings(), 1, roll(0))
	v.ItemStarted(t0)
	v.Cast(t0, user("a"), true)
	v.Cast(t0, user("a"), true)
	v.Cast(t0, user("a"), true) // the same person three times is one vote
	if st := v.Status(); st.For != 1 {
		t.Fatalf("for = %d, want 1", st.For)
	}
	v.Cast(t0, user("a"), false)
	if st := v.Status(); st.For != 0 || st.Against != 1 {
		t.Fatalf("after changing the vote: %+v", st)
	}
}

func TestAFailedRollStillCostsChanceAndClosesTheVote(t *testing.T) {
	v := voting.NewSkipVote(settings(), 0.5, roll(0.9)) // 0.9 >= 0.5: the roll fails
	v.ItemStarted(t0)
	var r voting.SkipResult
	for _, n := range []string{"a", "b", "c"} {
		r, _ = v.Cast(t0, user(n), true)
	}
	if !r.Passed || r.Skipped || r.Chance != 0.5 {
		t.Fatalf("result = %+v, want passed but not skipped at chance 0.5", r)
	}
	if got := v.Chance(); got != 0.4 {
		t.Fatalf("chance = %v, want 0.4", got)
	}
	if _, err := v.Cast(t0, user("d"), true); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("the vote must be closed for this Item: %v", err)
	}
}

func TestChanceDecaysToTheFloorAndRecoversOnlyOnItemsPlayedOutWithoutAPass(t *testing.T) {
	v := voting.NewSkipVote(settings(), 1, roll(0))
	pass := func() {
		v.ItemStarted(t0)
		for _, n := range []string{"a", "b", "c"} {
			v.Cast(t0, user(n), true)
		}
		v.ItemEnded(false) // skipped
	}
	for i := 0; i < 30; i++ {
		pass()
	}
	if got := v.Chance(); got != 0.1 {
		t.Fatalf("chance = %v, want the floor 0.1 after constant skipping", got)
	}

	v.ItemStarted(t0)
	v.ItemEnded(true) // played out, nobody passed a vote
	if got := v.Chance(); got < 0.1999 || got > 0.2001 {
		t.Fatalf("chance after one quiet Item = %v, want 0.2", got)
	}

	v.ItemStarted(t0)
	v.ItemEnded(false) // cut short by an admin: no recovery
	if got := v.Chance(); got < 0.1999 || got > 0.2001 {
		t.Fatalf("chance after an admin skip = %v, want it unchanged", got)
	}

	for i := 0; i < 20; i++ {
		v.ItemStarted(t0)
		v.ItemEnded(true)
	}
	if got := v.Chance(); got != 1 {
		t.Fatalf("chance = %v, want it capped at 1", got)
	}
}

func TestTheWindowClosesAfterItsLength(t *testing.T) {
	v := voting.NewSkipVote(settings(), 1, roll(0))
	v.ItemStarted(t0)
	if _, err := v.Cast(t0.Add(9*time.Minute+59*time.Second), user("a"), true); err != nil {
		t.Fatalf("inside the window: %v", err)
	}
	if _, err := v.Cast(t0.Add(10*time.Minute), user("b"), true); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("at the end of the window: %v", err)
	}
	if st := v.Status(); st.Open {
		t.Fatalf("status = %+v, want closed", st)
	}
}

func TestSwitchingTheFlagOffClosesAnOpenVoteAndOnAppliesFromTheNextItem(t *testing.T) {
	v := voting.NewSkipVote(settings(), 1, roll(0))
	v.ItemStarted(t0)
	off := settings()
	off.Enabled = false
	v.Configure(off)
	if v.Status().Open {
		t.Fatal("the vote must close when the flag goes off")
	}
	v.Configure(settings())
	if _, err := v.Cast(t0, user("a"), true); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("turned on mid-Item: %v, want the vote to start with the next Item", err)
	}
	v.ItemStarted(t0)
	if _, err := v.Cast(t0, user("a"), true); err != nil {
		t.Fatalf("next Item: %v", err)
	}
}

func TestRestrictionsSwitchVotesOffAndLeaveTheRest(t *testing.T) {
	s := voting.DefaultSettings()
	s.Skip.Enabled, s.Next.Enabled = true, true
	got := voting.Restrictions{NoSkipVote: true}.Apply(s)
	if got.Skip.Enabled || !got.Next.Enabled || got.Skip.MinVotes != s.Skip.MinVotes {
		t.Fatalf("no skip vote: %+v", got)
	}
	if got := (voting.Restrictions{NoSkipVote: true, NoNextVote: true}).Apply(s); got.Skip.Enabled || got.Next.Enabled {
		t.Fatalf("both off: %+v", got)
	}
	if got := (voting.Restrictions{}).Apply(s); got != s {
		t.Fatalf("no restrictions must change nothing: %+v", got)
	}
	if s.Skip.Enabled != true {
		t.Fatal("Apply must not modify its argument")
	}
}

func TestSettingsDefaultsAndValidation(t *testing.T) {
	s := voting.Settings{}.WithDefaults()
	if s.Skip.MinVotes != 3 || s.Skip.Decay != 0.8 || time.Duration(s.Skip.Window) != 10*time.Minute || s.Next.Candidates != 5 || s.Skip.Enabled {
		t.Fatalf("defaults = %+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*voting.Settings){
		"min votes":      func(s *voting.Settings) { s.Skip.MinVotes = 0 },
		"ratio over 1":   func(s *voting.Settings) { s.Skip.Ratio = 1.5 },
		"decay 0":        func(s *voting.Settings) { s.Skip.Decay = 0 },
		"floor 0":        func(s *voting.Settings) { s.Skip.Floor = 0 },
		"one candidate":  func(s *voting.Settings) { s.Next.Candidates = 1 },
		"eleven":         func(s *voting.Settings) { s.Next.Candidates = 11 },
		"negative close": func(s *voting.Settings) { s.Next.CloseBefore = -1 },
		"no open before": func(s *voting.Settings) { s.Next.OpenBefore = -1 },
	} {
		bad := s
		mod(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: want a validation error", name)
		}
	}
}
