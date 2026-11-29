// Package voting holds the vote state machines of a Channel. They are plain values driven by
// the Channel's owner goroutine (time is passed in), so they need no locks and run on a fake
// clock in tests.
package voting

import (
	"fmt"
	"time"
)

// Duration is a time.Duration that reads and writes as text ("10m") in YAML and JSON.
type Duration time.Duration

func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = Duration(v)
	return err
}

type SkipSettings struct {
	// Enabled is the hot-plug flag: while on, a Skip Vote is open for Window at the start of every Item.
	Enabled bool     `yaml:"enabled" json:"enabled"`
	Window  Duration `yaml:"window" json:"window"`
	// MinVotes "for" votes and a share of Ratio "for" among all votes cast make the vote pass.
	MinVotes int     `yaml:"min_votes" json:"min_votes"`
	Ratio    float64 `yaml:"ratio" json:"ratio"`
	// A passed vote multiplies the Skip Chance by Decay (never below Floor); an Item that plays
	// out without a passed vote adds Recovery (never above 1).
	Decay    float64 `yaml:"decay" json:"decay"`
	Floor    float64 `yaml:"floor" json:"floor"`
	Recovery float64 `yaml:"recovery" json:"recovery"`
}

type NextSettings struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// Candidates is how many Playlist Items are put to the vote.
	Candidates int `yaml:"candidates" json:"candidates"`
	// CloseBefore is how long before the end of the Item the vote closes (credits start earlier
	// when the Item has an open-ended credits segment).
	CloseBefore Duration `yaml:"close_before" json:"close_before"`
	// OpenBefore is how long before it closes the vote opens; the Skip Vote of the Item ends then.
	OpenBefore Duration `yaml:"open_before" json:"open_before"`
}

type Settings struct {
	Skip SkipSettings `yaml:"skip" json:"skip"`
	Next NextSettings `yaml:"next" json:"next"`
}

func DefaultSettings() Settings {
	return Settings{
		Skip: SkipSettings{Window: Duration(10 * time.Minute), MinVotes: 3, Ratio: 0.6, Decay: 0.8, Floor: 0.1, Recovery: 0.1},
		Next: NextSettings{Candidates: 5, CloseBefore: Duration(30 * time.Second), OpenBefore: Duration(10 * time.Minute)},
	}
}

// WithDefaults fills the fields left at zero with the defaults, so a config file can name only
// what it changes. Enabled flags stay as given.
func (s Settings) WithDefaults() Settings {
	d := DefaultSettings()
	if s.Skip.Window == 0 {
		s.Skip.Window = d.Skip.Window
	}
	if s.Skip.MinVotes == 0 {
		s.Skip.MinVotes = d.Skip.MinVotes
	}
	if s.Skip.Ratio == 0 {
		s.Skip.Ratio = d.Skip.Ratio
	}
	if s.Skip.Decay == 0 {
		s.Skip.Decay = d.Skip.Decay
	}
	if s.Skip.Floor == 0 {
		s.Skip.Floor = d.Skip.Floor
	}
	if s.Skip.Recovery == 0 {
		s.Skip.Recovery = d.Skip.Recovery
	}
	if s.Next.Candidates == 0 {
		s.Next.Candidates = d.Next.Candidates
	}
	if s.Next.CloseBefore == 0 {
		s.Next.CloseBefore = d.Next.CloseBefore
	}
	if s.Next.OpenBefore == 0 {
		s.Next.OpenBefore = d.Next.OpenBefore
	}
	return s
}

// Validate rejects values that would make a vote meaningless.
func (s Settings) Validate() error {
	k := s.Skip
	switch {
	case k.Window <= 0:
		return fmt.Errorf("skip.window must be positive")
	case k.MinVotes < 1:
		return fmt.Errorf("skip.min_votes must be at least 1")
	case k.Ratio <= 0 || k.Ratio > 1:
		return fmt.Errorf("skip.ratio must be in (0, 1]")
	case k.Decay <= 0 || k.Decay > 1:
		return fmt.Errorf("skip.decay must be in (0, 1]")
	case k.Floor <= 0 || k.Floor > 1:
		return fmt.Errorf("skip.floor must be in (0, 1]")
	case k.Recovery < 0 || k.Recovery > 1:
		return fmt.Errorf("skip.recovery must be in [0, 1]")
	case s.Next.Candidates < 2 || s.Next.Candidates > 10:
		return fmt.Errorf("next.candidates must be 2 to 10")
	case s.Next.CloseBefore < 0:
		return fmt.Errorf("next.close_before cannot be negative")
	case s.Next.OpenBefore <= 0:
		return fmt.Errorf("next.open_before must be positive")
	}
	return nil
}

// Voter is who cast a vote: identities exist per platform only.
type Voter struct {
	Platform string `json:"platform"`
	ID       string `json:"id"`
}

// Restrictions are what the active playlist forbids: a series or cartoons playlist, where skipping
// an episode or choosing the next one makes no sense, switches those votes off.
type Restrictions struct {
	NoSkipVote bool `json:"no_skip_vote"`
	NoNextVote bool `json:"no_next_vote"`
}

// Apply returns the settings with the restrictions applied.
func (r Restrictions) Apply(s Settings) Settings {
	if r.NoSkipVote {
		s.Skip.Enabled = false
	}
	if r.NoNextVote {
		s.Next.Enabled = false
	}
	return s
}
