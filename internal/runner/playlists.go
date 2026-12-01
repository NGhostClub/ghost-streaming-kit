package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sync"

	"github.com/NGhostClub/ghost-streaming-kit/internal/api"
	"github.com/NGhostClub/ghost-streaming-kit/internal/core"
	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
	"github.com/NGhostClub/ghost-streaming-kit/internal/voting"
)

const activeKey = "active_playlist"

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,63}$`)

// Playlists keeps the Channel's named playlists in its state database and tells the running
// Channel when the active one changes.
type Playlists struct {
	Store   *store.Store
	Library *library.Library
	Archive string
	Channel *core.Channel
	Log     *slog.Logger

	// AudioLanguage picks the first audio track in this language; empty means the first track.
	AudioLanguage string

	mu sync.Mutex // the rotation is read and changed by the Channel and by API requests
}

var _ api.Playlists = (*Playlists)(nil)

func (p *Playlists) Active(ctx context.Context) (string, error) {
	var name string
	_, err := p.Store.Get(ctx, activeKey, &name)
	return name, err
}

func (p *Playlists) List(ctx context.Context) ([]api.PlaylistInfo, error) {
	list, err := p.Store.ListPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	active, err := p.Active(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.PlaylistInfo, 0, len(list))
	for _, pl := range list {
		out = append(out, api.PlaylistInfo{Name: pl.Name, Items: pl.Items, Active: pl.Name == active, Restrictions: decodeOptions(pl.Options)})
	}
	return out, nil
}

// Get returns the playlist's Items; ids that left the Library are skipped.
func (p *Playlists) Get(ctx context.Context, name string) ([]engine.Item, error) {
	ids, err := p.Store.GetPlaylist(ctx, name)
	if err != nil {
		return nil, err
	}
	return p.items(ctx, ids), nil
}

func (p *Playlists) items(ctx context.Context, ids []string) []engine.Item {
	items := make([]engine.Item, 0, len(ids))
	for _, id := range ids {
		it, err := p.Library.Get(ctx, id)
		if err != nil {
			p.Log.Warn("playlist item is gone from the Library", "item", id, "err", err)
			continue
		}
		items = append(items, ItemFromLibrary(p.Archive, p.AudioLanguage, it))
	}
	return items
}

// refsToIDs resolves Library paths or ids; one that is unknown fails the whole request.
func (p *Playlists) refsToIDs(ctx context.Context, refs []string) ([]string, error) {
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		it, err := p.Library.ByPath(ctx, ref)
		if err != nil {
			it, err = p.Library.Get(ctx, ref)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ref, err)
		}
		ids = append(ids, it.ID)
	}
	return ids, nil
}

func (p *Playlists) checkName(name string) error {
	if !validName.MatchString(name) {
		return api.ErrBadName
	}
	return nil
}

// Put creates the playlist or replaces its Items.
func (p *Playlists) Put(ctx context.Context, name string, refs []string) error {
	if err := p.checkName(name); err != nil {
		return err
	}
	ids, err := p.refsToIDs(ctx, refs)
	if err != nil {
		return err
	}
	return p.save(ctx, name, ids)
}

func (p *Playlists) Add(ctx context.Context, name string, refs []string) error {
	cur, err := p.Store.GetPlaylist(ctx, name)
	if err != nil {
		return err
	}
	ids, err := p.refsToIDs(ctx, refs)
	if err != nil {
		return err
	}
	return p.save(ctx, name, append(cur, ids...))
}

// Remove drops every occurrence of the given Items.
func (p *Playlists) Remove(ctx context.Context, name string, refs []string) error {
	cur, err := p.Store.GetPlaylist(ctx, name)
	if err != nil {
		return err
	}
	drop, err := p.refsToIDs(ctx, refs)
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(cur, func(id string) bool { return slices.Contains(drop, id) })
	return p.save(ctx, name, kept)
}

// save stores the playlist and, when it is the active one, edits the running Channel.
func (p *Playlists) save(ctx context.Context, name string, ids []string) error {
	if err := p.Store.PutPlaylist(ctx, name, ids); err != nil {
		return err
	}
	active, err := p.Active(ctx)
	if err != nil || active != name {
		return err
	}
	return p.Channel.ReplacePlaylist(ctx, p.items(ctx, ids))
}

func decodeOptions(raw []byte) voting.Restrictions {
	var r voting.Restrictions
	if len(raw) > 0 {
		json.Unmarshal(raw, &r)
	}
	return r
}

// Options says which votes the playlist switches off while it is active.
func (p *Playlists) Options(ctx context.Context, name string) (voting.Restrictions, error) {
	raw, err := p.Store.PlaylistOptions(ctx, name)
	return decodeOptions(raw), err
}

// SetOptions changes what the playlist forbids; for the active playlist it applies from the next Item.
func (p *Playlists) SetOptions(ctx context.Context, name string, r voting.Restrictions) error {
	raw, _ := json.Marshal(r)
	if err := p.Store.SetPlaylistOptions(ctx, name, raw); err != nil {
		return err
	}
	if active, err := p.Active(ctx); err != nil || active != name {
		return err
	}
	if err := p.Channel.SetRestrictions(ctx, r); err != nil && !errors.Is(err, core.ErrVotingOff) {
		return err
	}
	return nil
}

// ActiveRestrictions are the restrictions of the active playlist (none when there is none).
func (p *Playlists) ActiveRestrictions(ctx context.Context) (voting.Restrictions, error) {
	active, err := p.Active(ctx)
	if err != nil || active == "" {
		return voting.Restrictions{}, err
	}
	return p.Options(ctx, active)
}

func (p *Playlists) Delete(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, err := p.loadRotation(ctx)
	if err != nil {
		return err
	}
	if active, err := p.Active(ctx); err != nil {
		return err
	} else if active == name || slices.Contains(r.Names, name) || slices.Contains(r.OneOff, name) {
		return api.ErrActive
	}
	return p.Store.DeletePlaylist(ctx, name)
}

// Activate makes the playlist the only one in the rotation: it plays from the top once the
// current Item ends and then starts over.
func (p *Playlists) Activate(ctx context.Context, name string) error {
	return p.SetRotation(ctx, []string{name})
}

// load starts playing the playlist (its votes restrictions and Items) in the Channel.
func (p *Playlists) load(ctx context.Context, name string) error {
	ids, err := p.Store.GetPlaylist(ctx, name)
	if err != nil {
		return err
	}
	if r, err := p.Options(ctx, name); err == nil {
		if err := p.Channel.SetRestrictions(ctx, r); err != nil && !errors.Is(err, core.ErrVotingOff) {
			return err
		}
	}
	return p.Channel.SetPlaylist(ctx, p.items(ctx, ids))
}

// Seed gives a new Channel its first playlist from the config file and returns the active
// playlist's Items. An existing Channel keeps what its state database says.
func (p *Playlists) Seed(ctx context.Context, configured []string) ([]engine.Item, error) {
	active, err := p.Active(ctx)
	if err != nil {
		return nil, err
	}
	if active == "" && len(configured) > 0 {
		ids, err := p.refsToIDs(ctx, configured)
		if err != nil {
			return nil, fmt.Errorf("playlist in the config: %w (run ingest first)", err)
		}
		if err := p.Store.PutPlaylist(ctx, defaultName, ids); err != nil {
			return nil, err
		}
		if err := p.Store.Put(ctx, activeKey, defaultName); err != nil {
			return nil, err
		}
		active = defaultName
	}
	if active == "" {
		return nil, nil
	}
	return p.Get(ctx, active)
}

const defaultName = "main"
