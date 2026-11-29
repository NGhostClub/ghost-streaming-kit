package runner

import (
	"context"
	"errors"
	"slices"

	"github.com/NGhostClub/ghost-streaming-kit/internal/api"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
)

const rotationKey = "rotation"

// rotation is the order playlists play in: each one to its end, then the next, round and round.
// A one-playlist rotation is the plain "activate": that playlist alone, over and over.
type rotation struct {
	Names  []string `json:"names"`
	Idx    int      `json:"idx"`               // the rotation entry that played last
	OneOff []string `json:"one_off,omitempty"` // playlists that play once before the rotation goes on
}

// loadRotation reads the rotation; a Channel that never had one rotates its active playlist.
func (p *Playlists) loadRotation(ctx context.Context) (rotation, error) {
	var r rotation
	ok, err := p.Store.Get(ctx, rotationKey, &r)
	if err != nil || ok {
		return r, err
	}
	active, err := p.Active(ctx)
	if active != "" {
		r.Names = []string{active}
	}
	return r, err
}

// Rotation is what the master list says now.
func (p *Playlists) Rotation(ctx context.Context) (api.Rotation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, err := p.loadRotation(ctx)
	return api.Rotation{Names: r.Names, Current: r.Idx, OneOff: r.OneOff}, err
}

// SetRotation makes the playlists play in the given order, starting from the first once the
// current Item ends.
func (p *Playlists) SetRotation(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return api.ErrNoRotation
	}
	if err := p.storeRotation(ctx, names); err != nil {
		return err
	}
	// not under the lock: the Channel may be asking for the next playlist meanwhile
	return p.load(ctx, names[0])
}

func (p *Playlists) storeRotation(ctx context.Context, names []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, n := range names {
		if _, err := p.Store.GetPlaylist(ctx, n); err != nil {
			return err
		}
	}
	if err := p.Store.Put(ctx, rotationKey, rotation{Names: slices.Clone(names)}); err != nil {
		return err
	}
	return p.Store.Put(ctx, activeKey, names[0])
}

// QueuePlaylist makes the playlist play once, right after the one that is playing; the rotation
// then goes on from where it was.
func (p *Playlists) QueuePlaylist(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, err := p.Store.GetPlaylist(ctx, name); err != nil {
		return err
	}
	r, err := p.loadRotation(ctx)
	if err != nil {
		return err
	}
	r.OneOff = append(r.OneOff, name)
	return p.Store.Put(ctx, rotationKey, r)
}

// Next is what the Channel asks when its playlist is exhausted: a queued playlist, else the next
// one of the rotation that has Items. It reports false when there is none (the playlist starts over).
func (p *Playlists) Next(ctx context.Context) (core.Step, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, err := p.loadRotation(ctx)
	if err != nil {
		p.Log.Error("reading the rotation", "err", err)
		return core.Step{}, false
	}
	for tries := len(r.OneOff) + len(r.Names); tries > 0; tries-- {
		var name string
		if len(r.OneOff) > 0 {
			name, r.OneOff = r.OneOff[0], r.OneOff[1:]
		} else {
			r.Idx = (r.Idx + 1) % len(r.Names)
			name = r.Names[r.Idx]
		}
		items, err := p.Get(ctx, name)
		if err != nil {
			p.Log.Warn("rotation skips a playlist", "playlist", name, "err", err)
			continue
		}
		if len(items) == 0 {
			continue
		}
		opts, _ := p.Options(ctx, name)
		if err := errors.Join(p.Store.Put(ctx, rotationKey, r), p.Store.Put(ctx, activeKey, name)); err != nil {
			p.Log.Error("saving the rotation", "err", err)
		}
		return core.Step{Items: items, Restrictions: opts}, true
	}
	return core.Step{}, false
}
