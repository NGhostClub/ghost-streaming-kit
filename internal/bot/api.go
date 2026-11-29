package bot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Voter is who casts a ballot; the runner counts votes per platform and user.
type Voter struct{ Platform, User string }

type HTTPError struct {
	Code    int
	Message string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%s (%d)", e.Message, e.Code) }

// API is the bot's view of the runner's Control API: a base address on 127.0.0.1 and a token.
type API struct {
	Base  string
	Token string
	HTTP  *http.Client
}

func (a *API) client() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return http.DefaultClient
}

func (a *API) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.Base, "/")+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	return a.client().Do(req)
}

// do calls the API and decodes a JSON answer into out (when not nil).
func (a *API) do(ctx context.Context, method, path string, body, out any) error {
	resp, err := a.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return &HTTPError{Code: resp.StatusCode, Message: e.Error}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type SkipResult struct {
	For, Against int
	Passed       bool
	Skipped      bool
	Chance       float64
}

func (a *API) VoteSkip(ctx context.Context, v Voter, choice string) (SkipResult, error) {
	var r SkipResult
	err := a.do(ctx, "POST", "/votes/skip", map[string]string{"platform": v.Platform, "user": v.User, "choice": choice}, &r)
	return r, err
}

// VoteChoice votes in the "next" or "pl" (playlist) vote for the candidate (number, id or name).
func (a *API) VoteChoice(ctx context.Context, kind string, v Voter, candidate string) error {
	path := "/votes/next"
	if kind == "pl" {
		path = "/votes/playlist"
	}
	return a.do(ctx, "POST", path, map[string]string{"platform": v.Platform, "user": v.User, "candidate": candidate}, nil)
}

func (a *API) Skip(ctx context.Context) error { return a.do(ctx, "POST", "/skip", nil, nil) }
func (a *API) SkipCredits(ctx context.Context) error {
	return a.do(ctx, "POST", "/credits/skip", nil, nil)
}

type choiceVote struct {
	Enabled    bool
	Open       bool
	Candidates []struct {
		N     int
		Title string
		Votes int
	}
}

type votesDoc struct {
	Skip struct {
		Enabled, Open bool
		For, Against  int
		MinVotes      int `json:"min_votes"`
		Chance        float64
	}
	Next, Playlist choiceVote
	Notice         string
}

func onOff(v bool) string {
	if v {
		return "вкл"
	}
	return "выкл"
}

// VotingLine says whether the skip and next votes are switched on.
func (a *API) VotingLine(ctx context.Context) (string, error) {
	var v votesDoc
	if err := a.do(ctx, "GET", "/votes", nil, &v); err != nil {
		return "", err
	}
	return fmt.Sprintf("голосования: пропуск %s, следующий фильм %s", onOff(v.Skip.Enabled), onOff(v.Next.Enabled)), nil
}

// SetVotingFlags switches the named votes ("skip", "next") and says how they stand now.
func (a *API) SetVotingFlags(ctx context.Context, kinds []string, on bool) (string, error) {
	body := map[string]bool{}
	for _, k := range kinds {
		body[k] = on
	}
	var out struct{ Skip, Next bool }
	if err := a.do(ctx, "POST", "/votes/flags", body, &out); err != nil {
		return "", err
	}
	return fmt.Sprintf("голосования: пропуск %s, следующий фильм %s (с следующего фильма)", onOff(out.Skip), onOff(out.Next)), nil
}

func (c choiceVote) line() string {
	var parts []string
	for _, cand := range c.Candidates {
		parts = append(parts, fmt.Sprintf("%d) %s (%d)", cand.N, cand.Title, cand.Votes))
	}
	return strings.Join(parts, "  ")
}

// VotesLine says what can be voted on right now, in one chat line.
func (a *API) VotesLine(ctx context.Context) (string, error) {
	var v votesDoc
	if err := a.do(ctx, "GET", "/votes", nil, &v); err != nil {
		return "", err
	}
	var parts []string
	if v.Skip.Enabled && v.Skip.Open {
		parts = append(parts, fmt.Sprintf("пропуск: %d/%d за, %d против, шанс %.0f%% (!skip / !stay)", v.Skip.For, v.Skip.MinVotes, v.Skip.Against, v.Skip.Chance*100))
	}
	if v.Next.Open {
		parts = append(parts, "следующий (!vote N): "+v.Next.line())
	}
	if v.Playlist.Open {
		parts = append(parts, "плейлист (!nextpl N): "+v.Playlist.line())
	}
	if len(parts) == 0 {
		return "сейчас ничего не голосуем", nil
	}
	return strings.Join(parts, " | "), nil
}

// NowLine says what is playing and what comes next.
func (a *API) NowLine(ctx context.Context) (string, error) {
	var st struct {
		State   string
		Current *struct {
			Title       string
			DurationSec float64 `json:"duration_sec"`
		}
		PositionSec float64 `json:"position_sec"`
		Next        *struct{ Title string }
	}
	if err := a.do(ctx, "GET", "/status", nil, &st); err != nil {
		return "", err
	}
	if st.Current == nil {
		return "сейчас заставка", nil
	}
	line := fmt.Sprintf("сейчас: %s (%s / %s)", st.Current.Title, clock(st.PositionSec), clock(st.Current.DurationSec))
	if st.Next != nil {
		line += ", дальше: " + st.Next.Title
	}
	return line, nil
}

func clock(sec float64) string {
	s := int(sec)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// Event is one thing that happened on the Channel, as the bot needs it.
type Event struct {
	Type string
	Item *struct{ Title string }
	Vote *struct {
		Kind, Action string
		For, Against int
		Passed       bool
		Skipped      bool
		Chance       float64
		Winner       string
	}
}

// Events follows the /events stream and calls fn for each event until the stream ends.
func (a *API) Events(ctx context.Context, fn func(Event)) error {
	resp, err := a.request(ctx, "GET", "/events", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Code: resp.StatusCode, Message: resp.Status}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev Event
		if json.Unmarshal([]byte(data), &ev) == nil && ev.Type != "" {
			fn(ev)
		}
	}
	return sc.Err()
}
