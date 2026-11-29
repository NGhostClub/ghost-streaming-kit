package voting

import (
	"errors"
	"fmt"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

var ErrNoSuchCandidate = errors.New("no such candidate")

// ballots counts one choice per voter among n candidates.
type ballots struct {
	votes map[Voter]int
}

func (b *ballots) reset()                { b.votes = map[Voter]int{} }
func (b *ballots) cast(v Voter, idx int) { b.votes[v] = idx }

func (b *ballots) counts(n int) []int {
	c := make([]int, n)
	for _, idx := range b.votes {
		c[idx]++
	}
	return c
}

// winner is the candidate with the most votes, the earliest one on a tie; -1 when nobody voted.
func (b *ballots) winner(n int) int {
	best, idx := 0, -1
	for i, c := range b.counts(n) {
		if c > best {
			best, idx = c, i
		}
	}
	return idx
}

type Candidate struct {
	ID    string
	Title string
	Votes int
}

type ChoiceStatus struct {
	Enabled    bool
	Open       bool
	Candidates []Candidate
	CloseAt    time.Time
}

// NextVote picks which Playlist Item plays next. It opens with the Item, among the Items that
// would come up, and closes shortly before the Item ends.
type NextVote struct {
	set     NextSettings
	open    bool
	items   []engine.Item
	b       ballots
	closeAt time.Time
}

func NewNextVote(set NextSettings) *NextVote { return &NextVote{set: set} }

func (n *NextVote) Configure(set NextSettings) {
	n.set = set
	if !set.Enabled {
		n.open = false
	}
}

// Open starts a vote among the Items (the first one is what plays next without a vote). It does
// nothing, and reports false, when the flag is off, there are fewer than two Items, or it
// would close at once.
func (n *NextVote) Open(now time.Time, items []engine.Item, closeAt time.Time) bool {
	if !n.set.Enabled || len(items) < 2 || !closeAt.After(now) {
		n.open = false
		return false
	}
	items = items[:min(len(items), n.set.Candidates)]
	n.items, n.closeAt, n.open = append([]engine.Item(nil), items...), closeAt, true
	n.b.reset()
	return true
}

func (n *NextVote) Cast(now time.Time, v Voter, candidate int) error {
	if !n.set.Enabled {
		return ErrDisabled
	}
	if n.open && !now.Before(n.closeAt) {
		n.open = false
	}
	if !n.open {
		return ErrClosed
	}
	if candidate < 0 || candidate >= len(n.items) {
		return fmt.Errorf("%w: %d", ErrNoSuchCandidate, candidate)
	}
	n.b.cast(v, candidate)
	return nil
}

// Tick closes the vote at its time and returns the winner: the most votes, the first candidate
// when nobody voted (so an empty vote changes nothing).
func (n *NextVote) Tick(now time.Time) (winner engine.Item, closed bool) {
	if !n.open || now.Before(n.closeAt) {
		return engine.Item{}, false
	}
	return n.Close()
}

func (n *NextVote) Close() (engine.Item, bool) {
	if !n.open {
		return engine.Item{}, false
	}
	n.open = false
	w := n.b.winner(len(n.items))
	return n.items[max(w, 0)], true
}

func (n *NextVote) Status() ChoiceStatus {
	st := ChoiceStatus{Enabled: n.set.Enabled, Open: n.open, CloseAt: n.closeAt}
	if n.open {
		counts := n.b.counts(len(n.items))
		for i, it := range n.items {
			st.Candidates = append(st.Candidates, Candidate{ID: it.ID, Title: it.Title, Votes: counts[i]})
		}
	}
	return st
}

// PlaylistVote picks which named playlist is played next. It is started on request, runs for the
// duration it was given (it may last hours) and activates the winner; with no votes nothing changes.
type PlaylistVote struct {
	open    bool
	names   []string
	b       ballots
	closeAt time.Time
}

func (p *PlaylistVote) Open(now time.Time, names []string, d time.Duration) error {
	if len(names) < 2 || len(names) > 10 {
		return errors.New("a playlist vote needs 2 to 10 playlists")
	}
	if d <= 0 {
		return errors.New("a playlist vote needs a positive duration")
	}
	p.names, p.closeAt, p.open = append([]string(nil), names...), now.Add(d), true
	p.b.reset()
	return nil
}

func (p *PlaylistVote) Cast(now time.Time, v Voter, candidate int) error {
	if p.open && !now.Before(p.closeAt) {
		p.open = false
	}
	if !p.open {
		return ErrClosed
	}
	if candidate < 0 || candidate >= len(p.names) {
		return fmt.Errorf("%w: %d", ErrNoSuchCandidate, candidate)
	}
	p.b.cast(v, candidate)
	return nil
}

// Tick closes the vote at its time; winner is empty when nobody voted.
func (p *PlaylistVote) Tick(now time.Time) (winner string, closed bool) {
	if !p.open || now.Before(p.closeAt) {
		return "", false
	}
	return p.Close()
}

func (p *PlaylistVote) Close() (string, bool) {
	if !p.open {
		return "", false
	}
	p.open = false
	if w := p.b.winner(len(p.names)); w >= 0 {
		return p.names[w], true
	}
	return "", true
}

func (p *PlaylistVote) Status() ChoiceStatus {
	st := ChoiceStatus{Enabled: true, Open: p.open, CloseAt: p.closeAt}
	if p.open {
		counts := p.b.counts(len(p.names))
		for i, n := range p.names {
			st.Candidates = append(st.Candidates, Candidate{ID: n, Title: n, Votes: counts[i]})
		}
	}
	return st
}
