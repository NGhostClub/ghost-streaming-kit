package voting

import (
	"errors"
	"time"
)

var (
	ErrClosed   = errors.New("no vote is open")
	ErrDisabled = errors.New("this kind of vote is switched off")
)

// SkipVote is the vote on skipping the current Item: open for a window at the start of the
// Item, one decision per Item. A passed vote is rolled against the Skip Chance.
type SkipVote struct {
	set    SkipSettings
	chance float64
	rand   func() float64

	open     bool
	deadline time.Time
	votes    map[Voter]bool // true = for the skip
	passed   bool           // a vote already passed on this Item
}

// NewSkipVote starts with the given chance (1 for a fresh Channel); rand returns [0, 1).
func NewSkipVote(set SkipSettings, chance float64, rand func() float64) *SkipVote {
	return &SkipVote{set: set, chance: chance, rand: rand}
}

// Result is what a Cast changed.
type SkipResult struct {
	For, Against int
	Passed       bool    // the vote reached its threshold with this ballot
	Skipped      bool    // and the roll against the Skip Chance succeeded
	Chance       float64 // the chance that was rolled against
}

type SkipStatus struct {
	Enabled      bool
	Open         bool
	For, Against int
	MinVotes     int
	Chance       float64 // what a passed vote would be rolled against now
	Deadline     time.Time
}

func (s *SkipVote) Configure(set SkipSettings) {
	s.set = set
	if !set.Enabled {
		s.open = false
	}
}

func (s *SkipVote) Chance() float64 { return s.chance }

func (s *SkipVote) SetChance(c float64) { s.chance = c }

// ItemStarted opens the vote for the new Item (when the flag is on).
func (s *SkipVote) ItemStarted(now time.Time) {
	s.votes = map[Voter]bool{}
	s.passed = false
	s.open = s.set.Enabled
	s.deadline = now.Add(time.Duration(s.set.Window))
}

// ItemEnded closes the vote. An Item that played to its end without a passed vote earns back part
// of the Skip Chance; one that was cut short, or whose vote passed, does not.
func (s *SkipVote) ItemEnded(playedOut bool) {
	if playedOut && !s.passed {
		s.chance = min(1, s.chance+s.set.Recovery)
	}
	s.open = false
}

// Tick closes the vote when its window is over.
func (s *SkipVote) Tick(now time.Time) {
	if s.open && !now.Before(s.deadline) {
		s.open = false
	}
}

// Cast records a ballot (a voter's later ballot replaces the earlier one). When the votes reach
// the threshold the vote closes and the Skip Chance is rolled.
func (s *SkipVote) Cast(now time.Time, v Voter, forSkip bool) (SkipResult, error) {
	if !s.set.Enabled {
		return SkipResult{}, ErrDisabled
	}
	s.Tick(now)
	if !s.open {
		return SkipResult{}, ErrClosed
	}
	s.votes[v] = forSkip
	res := SkipResult{}
	for _, f := range s.votes {
		if f {
			res.For++
		} else {
			res.Against++
		}
	}
	if res.For >= s.set.MinVotes && float64(res.For) >= s.set.Ratio*float64(res.For+res.Against) {
		res.Passed, res.Chance = true, s.chance
		res.Skipped = s.rand() < s.chance
		s.chance = max(s.set.Floor, s.chance*s.set.Decay) // a passed vote costs chance whatever the roll says
		s.passed, s.open = true, false
	}
	return res, nil
}

func (s *SkipVote) Status() SkipStatus {
	st := SkipStatus{Enabled: s.set.Enabled, Open: s.open, MinVotes: s.set.MinVotes, Chance: s.chance, Deadline: s.deadline}
	for _, f := range s.votes {
		if f {
			st.For++
		} else {
			st.Against++
		}
	}
	return st
}
