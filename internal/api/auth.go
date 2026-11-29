// Package api is the Control API: HTTP/JSON Commands and SSE events over a Channel. What a
// caller may do depends on its Role, which comes from the Authenticator of the listener it
// arrived on; the core and the role matrix never see the transport.
package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

type Role string

const (
	Admin     Role = "admin"
	Moderator Role = "moderator"
	Viewer    Role = "viewer"
)

type Command string

const (
	CmdStatus   Command = "status"
	CmdEvents   Command = "events"
	CmdSkip     Command = "skip"
	CmdEnqueue  Command = "enqueue"
	CmdPlaylist Command = "playlist"
	CmdCredits  Command = "credits"
	CmdTokens   Command = "tokens"
	// CmdVote is a viewer casting a ballot; the voter's identity comes in the request, vouched for
	// by whoever holds the token (a chat bot, later the Portal).
	CmdVote        Command = "vote"
	CmdVoteManage  Command = "votemanage" // open or close a playlist vote
	CmdCreditsSkip Command = "creditsskip"
	CmdSettings    Command = "settings"
	// CmdVoteFlags switches the skip and next votes on or off (the chat bot's admin command).
	CmdVoteFlags Command = "voteflags"
)

// Principal is who is calling. Local is true only for the unix socket: Commands that change
// trust (tokens) are refused to anyone else, whatever their role.
type Principal struct {
	Name  string
	Role  Role
	Local bool
}

// Authenticator turns a request into a Principal; false means unauthenticated.
type Authenticator func(r *http.Request) (Principal, bool)

// LocalSocket trusts whoever can open the unix socket (its file permissions are the gate).
func LocalSocket() Authenticator {
	return func(*http.Request) (Principal, bool) {
		return Principal{Name: "local", Role: Admin, Local: true}, true
	}
}

// TokenLookup finds the Role of a presented secret.
type TokenLookup func(ctx context.Context, secret string) (name string, role Role, ok bool, err error)

// BearerToken authenticates `Authorization: Bearer <secret>` against stored tokens.
func BearerToken(lookup TokenLookup) Authenticator {
	return func(r *http.Request) (Principal, bool) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || secret == "" {
			return Principal{}, false
		}
		name, role, ok, err := lookup(r.Context(), secret)
		if err != nil || !ok {
			return Principal{}, false
		}
		return Principal{Name: name, Role: role}, true
	}
}

// Matrix says which Roles may issue which Commands.
type Matrix map[Command][]Role

func DefaultMatrix() Matrix {
	return Matrix{
		CmdStatus:   {Admin, Moderator, Viewer},
		CmdEvents:   {Admin, Moderator, Viewer},
		CmdSkip:     {Admin, Moderator},
		CmdEnqueue:  {Admin, Moderator},
		CmdPlaylist: {Admin, Moderator},
		CmdCredits:  {Admin, Moderator},
		CmdTokens:   {Admin},

		CmdVote:        {Admin, Moderator, Viewer},
		CmdVoteManage:  {Admin, Moderator},
		CmdCreditsSkip: {Admin, Moderator},
		CmdSettings:    {Admin},
		CmdVoteFlags:   {Admin, Moderator},
	}
}

// WithOverrides returns a copy with the given Commands' Roles replaced (from the config file).
func (m Matrix) WithOverrides(over map[string][]string) (Matrix, error) {
	out := Matrix{}
	for c, r := range m {
		out[c] = r
	}
	for name, roles := range over {
		cmd := Command(name)
		if _, ok := m[cmd]; !ok {
			return nil, fmt.Errorf("unknown command %q in permissions", name)
		}
		var rs []Role
		for _, r := range roles {
			switch Role(r) {
			case Admin, Moderator, Viewer:
				rs = append(rs, Role(r))
			default:
				return nil, fmt.Errorf("unknown role %q for command %q", r, name)
			}
		}
		out[cmd] = rs
	}
	return out, nil
}

func (m Matrix) allows(p Principal, c Command) bool {
	for _, r := range m[c] {
		if r == p.Role {
			return true
		}
	}
	return false
}
