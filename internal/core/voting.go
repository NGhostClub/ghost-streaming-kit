package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

var ErrVotingOff = errors.New("voting is not set up on this Channel")

// noticeFor is how long the outcome of a vote stays on screen.
const noticeFor = 10 * time.Second

// VotingConfig switches the votes on for a Channel. The callbacks are how what must outlive a
// restart (the Skip Chance, the settings, who voted) reaches the state database; all are optional.
type VotingConfig struct {
	Settings voting.Settings
	// Restrictions are what the active playlist forbids (a series playlist has no skip votes).
	Restrictions voting.Restrictions
	Chance       float64 // the Skip Chance to start from; 0 means a fresh 1
	Rand         func() float64

	SaveChance   func(float64)
	SaveSettings func(voting.Settings)
	RecordVoter  func(voting.Voter)
	// QueuePlaylist plays the winner of a Playlist Vote once, after the current playlist; the Channel does not know playlist names.
	QueuePlaylist func(ctx context.Context, name string) error
}

// VoteEvent says what happened in a vote.
type VoteEvent struct {
	Kind         string // "skip", "next" or "playlist"
	Action       string // "opened", "cast", "passed", "winner", "closed"
	For, Against int
	Passed       bool
	Skipped      bool
	Chance       float64
	Winner       string
}

type VoteStatus struct {
	Skip     voting.SkipStatus
	Next     voting.ChoiceStatus
	Playlist voting.ChoiceStatus
	// Notice is the outcome of a recent vote, shown on screen for a few seconds.
	Notice string
}

func (c *Channel) voteStatus() VoteStatus {
	if c.skip == nil {
		return VoteStatus{}
	}
	st := VoteStatus{Skip: c.skip.Status(), Next: c.nextVote.Status(), Playlist: c.plVote.Status(), Notice: c.notice}
	if st.Skip.Open && st.Skip.Deadline.Before(c.clk.Now()) {
		st.Skip.Open = false
	}
	return st
}

func (c *Channel) setNotice(text string) {
	c.notice, c.noticeUntil = text, c.clk.Now().Add(noticeFor)
}

func (c *Channel) saveChance() {
	if c.cfg.Voting.SaveChance != nil {
		c.cfg.Voting.SaveChance(c.skip.Chance())
	}
}

// itemStartedVotes opens the votes that belong to a new Item.
func (c *Channel) itemStartedVotes(ctx context.Context, it engine.Item) {
	if c.skip == nil {
		return
	}
	if c.reload {
		c.reload = false // the same Item restarted after a credits skip: its Skip Vote carries on
	} else {
		c.skip.ItemStarted(c.clk.Now())
		c.cutShort = false
		if c.skip.Status().Open {
			c.publish(Event{Type: EvVote, Vote: &VoteEvent{Kind: "skip", Action: "opened"}})
		}
	}
	c.armNextVote(it)
	c.openNextVote(c.clk.Now()) // already due, for a short Item
}

// armNextVote schedules the Next Vote of the playing Item: it opens OpenBefore ahead of its closing
// time but not while the Item's Skip Vote window is still running (the two do not overlap), and
// there is none when less than half a minute would be left.
func (c *Channel) armNextVote(it engine.Item) {
	c.nextArmed = false
	now := c.clk.Now()
	closeAt := now.Add(closePoint(it, time.Duration(c.settings.Next.CloseBefore)) - it.Offset)
	openAt := closeAt.Add(-time.Duration(c.settings.Next.OpenBefore))
	if sk := c.skip.Status(); sk.Open && sk.Deadline.After(openAt) {
		openAt = sk.Deadline
	}
	if openAt.Before(now) {
		openAt = now
	}
	if closeAt.Sub(openAt) < 30*time.Second {
		return
	}
	c.nextArmed, c.nextOpenAt, c.nextCloseAt, c.nextItem = true, openAt, closeAt, it
}

// openNextVote opens the armed Next Vote when its time has come.
func (c *Channel) openNextVote(now time.Time) {
	if !c.nextArmed || now.Before(c.nextOpenAt) {
		return
	}
	c.nextArmed = false
	if c.st.Current == nil || c.st.Current.ID != c.nextItem.ID {
		return
	}
	if c.nextVote.Open(now, c.nextCandidates(c.nextItem), c.nextCloseAt) {
		c.publish(Event{Type: EvVote, Vote: &VoteEvent{Kind: "next", Action: "opened"}})
	}
}

// closePoint is where in the file the next-vote closes: when the closing credits start, else shortly
// before the end.
func closePoint(it engine.Item, before time.Duration) time.Duration {
	for i := len(it.Credits) - 1; i >= 0; i-- {
		if it.Credits[i].OpenEnd {
			return it.Credits[i].Start
		}
	}
	return it.Duration - before
}

// nextCandidates are the Playlist Items that would come up, the one due next first. There is no
// vote while Items are queued by hand: the queue decides.
func (c *Channel) nextCandidates(cur engine.Item) []engine.Item {
	n := len(c.cfg.Playlist)
	if n == 0 || len(c.queue) > 0 || (c.next != nil && !c.next.fromPlaylist) {
		return nil
	}
	start := c.pos
	if c.next != nil {
		start = c.unpickedPos()
	}
	var out []engine.Item
	seen := map[string]bool{cur.ID: true}
	for i := 0; i < n && len(out) < c.settings.Next.Candidates; i++ {
		it := c.cfg.Playlist[(start+i)%n]
		if !seen[it.ID] {
			seen[it.ID] = true
			out = append(out, it)
		}
	}
	return out
}

func (c *Channel) itemEndedVotes(playedOut bool) {
	if c.skip == nil || c.reload {
		return
	}
	c.skip.ItemEnded(playedOut && !c.cutShort)
	c.cutShort = false
	c.nextArmed = false
	c.nextVote.Close() // an unfinished vote has no use once the Item is over
	c.saveChance()
}

func (c *Channel) tickVotes(ctx context.Context) {
	if c.skip == nil {
		return
	}
	now := c.clk.Now()
	if c.notice != "" && !now.Before(c.noticeUntil) {
		c.notice = ""
	}
	c.skip.Tick(now)
	c.openNextVote(now)
	if w, closed := c.nextVote.Tick(now); closed {
		c.applyNextWinner(ctx, w)
	}
	if name, closed := c.plVote.Tick(now); closed {
		c.finishPlaylistVote(ctx, name)
	}
}

func (c *Channel) applyNextWinner(ctx context.Context, w engine.Item) {
	c.publish(Event{Type: EvVote, Vote: &VoteEvent{Kind: "next", Action: "winner", Winner: w.Title}})
	if c.next != nil && c.next.fromPlaylist && c.next.item.ID == w.ID {
		return // the vote chose what was coming anyway
	}
	c.setNotice("next: " + w.Title)
	c.enqueue(ctx, w)
}

func (c *Channel) finishPlaylistVote(ctx context.Context, name string) {
	c.publish(Event{Type: EvVote, Vote: &VoteEvent{Kind: "playlist", Action: "winner", Winner: name}})
	if name == "" || c.cfg.Voting.QueuePlaylist == nil {
		return
	}
	if err := c.cfg.Voting.QueuePlaylist(ctx, name); err != nil {
		c.st.LastError = err
		return
	}
	c.setNotice("playlist: " + name)
}

func (c *Channel) votingDo(ctx context.Context, v voting.Voter, fn func(context.Context) error) error {
	if c.skip == nil {
		return ErrVotingOff
	}
	return c.do(ctx, func(runCtx context.Context) error {
		if err := fn(runCtx); err != nil {
			return err
		}
		if rec := c.cfg.Voting.RecordVoter; rec != nil {
			rec(v)
		}
		return nil
	})
}

// CastSkip records a ballot on skipping the current Item.
func (c *Channel) CastSkip(ctx context.Context, v voting.Voter, forSkip bool) (voting.SkipResult, error) {
	var res voting.SkipResult
	err := c.votingDo(ctx, v, func(runCtx context.Context) error {
		var err error
		if res, err = c.skip.Cast(c.clk.Now(), v, forSkip); err != nil {
			return err
		}
		ev := &VoteEvent{Kind: "skip", Action: "cast", For: res.For, Against: res.Against}
		if res.Passed {
			ev.Action, ev.Passed, ev.Skipped, ev.Chance = "passed", true, res.Skipped, res.Chance
			c.saveChance()
			if res.Skipped && c.st.State == Playing {
				c.setNotice(fmt.Sprintf("skip passed (%.0f%% chance): skipped", res.Chance*100))
				c.cutShort = true
				if err := c.eng.Skip(runCtx); err != nil {
					return err
				}
			} else {
				c.setNotice(fmt.Sprintf("skip passed but the %.0f%% chance failed", res.Chance*100))
			}
		}
		c.publish(Event{Type: EvVote, Vote: ev})
		return nil
	})
	return res, err
}

func (c *Channel) CastNext(ctx context.Context, v voting.Voter, candidate int) error {
	return c.votingDo(ctx, v, func(context.Context) error {
		if err := c.nextVote.Cast(c.clk.Now(), v, candidate); err != nil {
			return err
		}
		c.publish(Event{Type: EvVote, Vote: &VoteEvent{Kind: "next", Action: "cast"}})
		return nil
	})
}

func (c *Channel) CastPlaylist(ctx context.Context, v voting.Voter, candidate int) error {
	return c.votingDo(ctx, v, func(context.Context) error {
		if err := c.plVote.Cast(c.clk.Now(), v, candidate); err != nil {
			return err
		}
		c.publish(Event{Type: EvVote, Vote: &VoteEvent{Kind: "playlist", Action: "cast"}})
		return nil
	})
}

// OpenPlaylistVote puts the named playlists to a vote that closes after d; the winner is
// activated. Starting one replaces a vote that is still open.
func (c *Channel) OpenPlaylistVote(ctx context.Context, names []string, d time.Duration) error {
	if c.skip == nil {
		return ErrVotingOff
	}
	return c.do(ctx, func(context.Context) error {
		if err := c.plVote.Open(c.clk.Now(), names, d); err != nil {
			return err
		}
		c.publish(Event{Type: EvVote, Vote: &VoteEvent{Kind: "playlist", Action: "opened"}})
		return nil
	})
}

// ClosePlaylistVote ends the vote now and applies its result.
func (c *Channel) ClosePlaylistVote(ctx context.Context) error {
	if c.skip == nil {
		return ErrVotingOff
	}
	return c.do(ctx, func(runCtx context.Context) error {
		if name, closed := c.plVote.Close(); closed {
			c.finishPlaylistVote(runCtx, name)
		}
		return nil
	})
}

func (c *Channel) VotingSettings(ctx context.Context) (voting.Settings, error) {
	if c.skip == nil {
		return voting.Settings{}, ErrVotingOff
	}
	var s voting.Settings
	err := c.do(ctx, func(context.Context) error { s = c.settings; return nil })
	return s, err
}

// SetVotingSettings applies new settings at once; a flag turned on takes effect from the next Item.
func (c *Channel) SetVotingSettings(ctx context.Context, s voting.Settings) error {
	if c.skip == nil {
		return ErrVotingOff
	}
	s = s.WithDefaults()
	if err := s.Validate(); err != nil {
		return err
	}
	return c.do(ctx, func(context.Context) error {
		c.settings = s
		c.applySettings()
		if save := c.cfg.Voting.SaveSettings; save != nil {
			save(s)
		}
		return nil
	})
}

// applySettings hands the vote machines the Channel settings with the active playlist's
// restrictions applied.
func (c *Channel) applySettings() {
	eff := c.restrict.Apply(c.settings)
	c.skip.Configure(eff.Skip)
	c.nextVote.Configure(eff.Next)
}

// SetRestrictions says what the active playlist forbids; it takes effect from the next Item.
func (c *Channel) SetRestrictions(ctx context.Context, r voting.Restrictions) error {
	if c.skip == nil {
		return ErrVotingOff
	}
	return c.do(ctx, func(context.Context) error {
		c.restrict, c.plRestrict = r, r
		if c.next != nil && c.next.fromPlaylist {
			c.next.restrict = &r
		}
		if c.loaded != nil && c.loaded.fromPlaylist {
			c.loaded.restrict = &r
		}
		c.applySettings()
		return nil
	})
}

// SetVotingFlags switches the skip and next votes on or off (nil leaves one alone), keeping every
// other setting. It takes effect from the next Item.
func (c *Channel) SetVotingFlags(ctx context.Context, skip, next *bool) (voting.Settings, error) {
	var out voting.Settings
	err := c.do(ctx, func(context.Context) error {
		if c.skip == nil {
			return ErrVotingOff
		}
		if skip != nil {
			c.settings.Skip.Enabled = *skip
		}
		if next != nil {
			c.settings.Next.Enabled = *next
		}
		c.applySettings()
		if save := c.cfg.Voting.SaveSettings; save != nil {
			save(c.settings)
		}
		out = c.settings
		return nil
	})
	return out, err
}
