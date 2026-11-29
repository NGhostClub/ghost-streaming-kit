package voting_test

import (
	"errors"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

func items(ids ...string) []engine.Item {
	var out []engine.Item
	for _, id := range ids {
		out = append(out, engine.Item{ID: id, Title: id})
	}
	return out
}

func nextSettings() voting.NextSettings {
	s := voting.DefaultSettings().Next
	s.Enabled = true
	return s
}

func TestNextVoteWinnerTiesAndAnEmptyVote(t *testing.T) {
	n := voting.NewNextVote(nextSettings())
	closeAt := t0.Add(time.Minute)
	if !n.Open(t0, items("a", "b", "c"), closeAt) {
		t.Fatal("did not open")
	}
	n.Cast(t0, user("1"), 2)
	n.Cast(t0, user("2"), 2)
	n.Cast(t0, user("3"), 1)
	if w, closed := n.Tick(closeAt.Add(-time.Second)); closed {
		t.Fatalf("closed early with winner %v", w)
	}
	if w, closed := n.Tick(closeAt); !closed || w.ID != "c" {
		t.Fatalf("winner = %v closed = %v, want c", w.ID, closed)
	}
	if _, closed := n.Tick(closeAt.Add(time.Hour)); closed {
		t.Fatal("a closed vote must not close twice")
	}

	n.Open(t0, items("a", "b", "c"), closeAt)
	n.Cast(t0, user("1"), 1)
	n.Cast(t0, user("2"), 2) // 1 for b, 1 for c
	if w, _ := n.Close(); w.ID != "b" {
		t.Fatalf("tie went to %s, want the earlier candidate b", w.ID)
	}

	n.Open(t0, items("a", "b", "c"), closeAt)
	if w, _ := n.Close(); w.ID != "a" {
		t.Fatalf("with no votes the winner is %s, want the first candidate a (what plays next anyway)", w.ID)
	}
}

func TestNextVoteRules(t *testing.T) {
	set := nextSettings()
	set.Candidates = 3
	n := voting.NewNextVote(set)
	if n.Open(t0, items("a"), t0.Add(time.Minute)) {
		t.Fatal("one candidate is not a vote")
	}
	if n.Open(t0, items("a", "b"), t0) {
		t.Fatal("a vote that closes at once must not open")
	}
	n.Open(t0, items("a", "b", "c", "d", "e"), t0.Add(time.Minute))
	if st := n.Status(); len(st.Candidates) != 3 {
		t.Fatalf("candidates = %d, want them cut to the setting (3)", len(st.Candidates))
	}
	if err := n.Cast(t0, user("1"), 3); !errors.Is(err, voting.ErrNoSuchCandidate) {
		t.Fatalf("candidate 3 of 3: %v", err)
	}
	n.Cast(t0, user("1"), 0)
	n.Cast(t0, user("1"), 2) // changes the vote
	if st := n.Status(); st.Candidates[0].Votes != 0 || st.Candidates[2].Votes != 1 {
		t.Fatalf("status = %+v", st)
	}
	if err := n.Cast(t0.Add(time.Minute), user("2"), 0); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("after the closing time: %v", err)
	}

	off := nextSettings()
	off.Enabled = false
	n.Configure(off)
	if err := n.Cast(t0, user("1"), 0); !errors.Is(err, voting.ErrDisabled) {
		t.Fatalf("flag off: %v", err)
	}
	if n.Open(t0, items("a", "b"), t0.Add(time.Minute)) {
		t.Fatal("must not open while off")
	}
}

func TestPlaylistVote(t *testing.T) {
	var p voting.PlaylistVote
	if err := p.Open(t0, []string{"only"}, time.Hour); err == nil {
		t.Fatal("want an error for one playlist")
	}
	if err := p.Open(t0, []string{"a", "b"}, 0); err == nil {
		t.Fatal("want an error for no duration")
	}
	if err := p.Open(t0, []string{"horror", "anime", "docs"}, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	p.Cast(t0, user("1"), 1)
	p.Cast(t0.Add(time.Hour), user("2"), 1)
	p.Cast(t0.Add(time.Hour), user("3"), 2)
	if _, closed := p.Tick(t0.Add(time.Hour)); closed {
		t.Fatal("closed before its time")
	}
	if w, closed := p.Tick(t0.Add(2 * time.Hour)); !closed || w != "anime" {
		t.Fatalf("winner = %q closed = %v, want anime", w, closed)
	}
	if err := p.Cast(t0.Add(3*time.Hour), user("4"), 0); !errors.Is(err, voting.ErrClosed) {
		t.Fatalf("after closing: %v", err)
	}

	p.Open(t0, []string{"a", "b"}, time.Hour)
	if w, closed := p.Close(); !closed || w != "" {
		t.Fatalf("an empty vote: winner %q closed %v, want no winner", w, closed)
	}
}
