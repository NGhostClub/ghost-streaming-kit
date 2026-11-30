// Command ctl is the admin client of a runner's Control API. It needs no ffmpeg.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"sort"
	"strconv"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

const usage = `usage: ctl [-socket PATH | -url URL -token TOKEN] <command>

  status                      what is playing, what is next
  skip                        skip the current item
  queue                       show the queue
  queue add <item>            queue a Library path, id or part of the name (plays right after the current item, the playlist is not touched)
  queue pick <N>              queue the N-th item of the playing playlist
  queue remove <N>            drop the N-th queued item (numbers as in "queue")
  queue clear                 empty the queue
  playlist                    show the active playlist
  playlist goto <N> [next]    play the N-th item of the playing playlist now (with "next": after the current one); the playlist goes on after it
  playlist set <item>...      replace the active playlist ("-" reads one item per line from stdin)
  library [-q TEXT] [-flag legacy|hdr|interlaced|vfr] [-limit N] [-offset N] [-paths]   browse the Library (-paths: only the paths, all matches, for piping into: playlists set NAME -)
  library show <item>         everything known about an item
  playlists                   list the named playlists (* marks the active one)
  playlists show <name>
  playlists set <name> <item>...    create or replace ("-" reads items from stdin)
  playlists add <name> <item>...
  playlists remove <name> <item>...
  playlists delete <name>
  playlists activate <name>   play only this playlist, from the top once the current item ends (same as: master set <name>)
  playlists options <name> [skip=on|off] [next=on|off]   switch skip and next votes off for a playlist (series, cartoons)
  master                      the rotation: playlists in the order they play, round and round
  master set <name>...        play these playlists in this order, each to its end, from the first one
  credits start|end           mark credits at the current position of the playing item
  credits skip                skip past the credits the playing item is in
  votes                       what is being voted on, with the tallies
  vote skip for|against <platform> <user>      cast a ballot (chat bots use the API for this)
  vote next|playlist <candidate> <platform> <user>   candidate: its number, id or name
  vote playlist open [-d 30m] [name...]        put playlists to a vote (default: all inactive ones)
  vote playlist close                          end it now and apply the result
  vote flags [skip=on|off] [next=on|off]       switch the skip and next votes
  settings                    show the voting settings
  settings set key=value...   e.g. skip.enabled=true skip.window=5m next.candidates=7
  outputs                     how each Output is doing
  events                      follow events until interrupted
  token list                  list API tokens (unix socket only)
  token create <name> <role>  make a token for admin, moderator or viewer
  token revoke <name>

The socket defaults to $CINEMA_SOCKET; -url and -token default to $CINEMA_URL and $CINEMA_TOKEN.
`

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ctl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	socket := fs.String("socket", os.Getenv("CINEMA_SOCKET"), "runner's unix socket")
	url := fs.String("url", os.Getenv("CINEMA_URL"), "runner's 127.0.0.1 address, e.g. http://127.0.0.1:8080")
	token := fs.String("token", os.Getenv("CINEMA_TOKEN"), "API token for -url")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 || (*socket == "" && *url == "") {
		fs.Usage()
		return 2
	}
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	// a flag beats the environment: -url given without -socket means "use the network address"
	useSocket := *socket != "" && !(explicit["url"] && !explicit["socket"])

	c := &client{token: *token, out: stdout}
	if useSocket {
		c.base = "http://unix"
		c.http = &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", *socket)
			}}}
	} else {
		c.base, c.http = strings.TrimRight(*url, "/"), http.DefaultClient
	}

	err := c.dispatch(rest, stdin)
	if err != nil {
		fmt.Fprintln(stderr, "ctl:", err)
		return 1
	}
	return 0
}

type client struct {
	base, token string
	http        *http.Client
	out         io.Writer
}

func (c *client) dispatch(args []string, stdin io.Reader) error {
	cmd, rest := args[0], args[1:]
	switch {
	case cmd == "status" && len(rest) == 0:
		return c.status()
	case cmd == "skip" && len(rest) == 0:
		return c.call("POST", "/skip", nil)
	case cmd == "queue" && len(rest) == 0:
		return c.call("GET", "/queue", nil)
	case cmd == "queue" && len(rest) == 2 && rest[0] == "add":
		return c.queueAdd(rest[1])
	case cmd == "queue" && len(rest) == 2 && rest[0] == "pick":
		n, err := number(rest[1])
		if err != nil {
			return err
		}
		return c.call("POST", "/queue", map[string]int{"playlist_pos": n})
	case cmd == "queue" && len(rest) == 2 && rest[0] == "remove":
		n, err := number(rest[1])
		if err != nil {
			return err
		}
		return c.call("DELETE", "/queue/"+strconv.Itoa(n), nil)
	case cmd == "queue" && len(rest) == 1 && rest[0] == "clear":
		return c.call("POST", "/queue/clear", nil)
	case cmd == "playlist" && (len(rest) == 2 || len(rest) == 3 && rest[2] == "next") && rest[0] == "goto":
		n, err := number(rest[1])
		if err != nil {
			return err
		}
		return c.call("POST", "/playlist/goto", map[string]any{"n": n, "now": len(rest) == 2})
	case cmd == "playlist" && len(rest) == 0:
		return c.call("GET", "/playlist", nil)
	case cmd == "playlist" && len(rest) >= 2 && rest[0] == "set":
		items, err := itemArgs(rest[1:], stdin)
		if err != nil {
			return err
		}
		return c.call("PUT", "/playlist", map[string]any{"items": items})
	case cmd == "library":
		return c.library(rest)
	case cmd == "playlists":
		return c.playlists(rest, stdin)
	case cmd == "master":
		return c.master(rest)
	case cmd == "credits" && len(rest) == 1 && rest[0] == "skip":
		return c.call("POST", "/credits/skip", nil)
	case cmd == "votes" && len(rest) == 0:
		return c.votes()
	case cmd == "vote":
		return c.vote(rest)
	case cmd == "settings":
		return c.settings(rest)
	case cmd == "credits" && len(rest) == 1 && (rest[0] == "start" || rest[0] == "end"):
		return c.call("POST", "/credits", map[string]string{"kind": rest[0]})
	case cmd == "outputs" && len(rest) == 0:
		return c.outputs()
	case cmd == "events" && len(rest) == 0:
		return c.events()
	case cmd == "token" && len(rest) == 1 && rest[0] == "list":
		return c.call("GET", "/tokens", nil)
	case cmd == "token" && len(rest) == 3 && rest[0] == "create":
		return c.call("POST", "/tokens", map[string]string{"name": rest[1], "role": rest[2]})
	case cmd == "token" && len(rest) == 2 && rest[0] == "revoke":
		return c.call("DELETE", "/tokens/"+rest[1], nil)
	}
	return fmt.Errorf("unknown command %q (run ctl without arguments for help)", strings.Join(args, " "))
}

func (c *client) do(method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return c.http.Do(req)
}

// call prints the JSON answer, or fails with the server's error message.
func (c *client) call(method, path string, body any) error {
	raw, err := c.fetch(method, path, body)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") != nil {
		pretty.Reset()
		pretty.Write(raw)
	}
	fmt.Fprintln(c.out, strings.TrimSpace(pretty.String()))
	return nil
}

type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string { return e.msg }

// queueAdd queues a Library path or id; when nothing has that name it searches the Library by text:
// one match is queued, several are listed, none is said so.
func (c *client) queueAdd(ref string) error {
	err := c.call("POST", "/queue", map[string]string{"item": ref})
	var se *statusError
	if !errors.As(err, &se) || se.code != http.StatusNotFound {
		return err
	}
	raw, ferr := c.fetch("GET", "/library?limit=10&q="+neturl.QueryEscape(ref), nil)
	if ferr != nil {
		return ferr
	}
	var out struct {
		Items []struct{ ID, Path string }
		Total int
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	switch {
	case out.Total == 0:
		return fmt.Errorf("nothing in the Library matches %q", ref)
	case out.Total == 1:
		return c.call("POST", "/queue", map[string]string{"item": out.Items[0].ID})
	}
	fmt.Fprintf(c.out, "%d matches for %q, be more precise or give the full path:\n", out.Total, ref)
	for _, it := range out.Items {
		fmt.Fprintln(c.out, "  "+it.Path)
	}
	if out.Total > len(out.Items) {
		fmt.Fprintf(c.out, "  ... and %d more\n", out.Total-len(out.Items))
	}
	return nil
}

func (c *client) fetch(method, path string, body any) ([]byte, error) {
	resp, err := c.do(method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return nil, &statusError{code: resp.StatusCode, msg: fmt.Sprintf("%s (%d)", e.Error, resp.StatusCode)}
		}
		return nil, fmt.Errorf("%s", resp.Status)
	}
	return raw, nil
}

func number(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%q is not a number from 1", s)
	}
	return n, nil
}

type item struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	DurationSec float64 `json:"duration_sec"`
}

func (c *client) status() error {
	raw, err := c.fetch("GET", "/status", nil)
	if err != nil {
		return err
	}
	var st struct {
		State       string  `json:"state"`
		Current     *item   `json:"current"`
		PositionSec float64 `json:"position_sec"`
		Next        *item   `json:"next"`
		Queue       []item  `json:"queue"`
		LastError   string  `json:"last_error"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "state:   %s\n", st.State)
	if st.Current != nil {
		fmt.Fprintf(c.out, "playing: %s  %s / %s\n", st.Current.Title, clock(st.PositionSec), clock(st.Current.DurationSec))
	}
	if st.Next != nil {
		fmt.Fprintf(c.out, "next:    %s\n", st.Next.Title)
	}
	if len(st.Queue) > 0 {
		titles := make([]string, len(st.Queue))
		for i, it := range st.Queue {
			titles[i] = it.Title
		}
		fmt.Fprintf(c.out, "queue:   %s\n", strings.Join(titles, ", "))
	}
	if st.LastError != "" {
		fmt.Fprintf(c.out, "error:   %s\n", st.LastError)
	}
	return nil
}

func clock(sec float64) string {
	s := int(sec)
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

// events copies the SSE stream to the output until the server or the user ends it.
func (c *client) events() error {
	resp, err := c.do("GET", "/events", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			fmt.Fprintln(c.out, strings.TrimPrefix(line, "data: "))
		}
	}
	return sc.Err()
}

// itemArgs returns the items named on the command line, or one per line from stdin for "-".
func itemArgs(args []string, stdin io.Reader) ([]string, error) {
	if len(args) != 1 || args[0] != "-" {
		return args, nil
	}
	var items []string
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			items = append(items, line)
		}
	}
	return items, sc.Err()
}

func (c *client) library(args []string) error {
	if len(args) == 2 && args[0] == "show" {
		return c.call("GET", "/library/item?ref="+neturl.QueryEscape(args[1]), nil)
	}
	fs := flag.NewFlagSet("library", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	q := fs.String("q", "", "")
	fl := fs.String("flag", "", "")
	limit := fs.Int("limit", 0, "")
	offset := fs.Int("offset", 0, "")
	paths := fs.Bool("paths", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return fmt.Errorf("usage: ctl library [-q TEXT] [-flag NAME] [-limit N] [-offset N] [-paths] | ctl library show <item>")
	}
	if *paths && *limit == 0 {
		*limit = 100000 // every match: the list is meant to feed a playlist
	}
	v := neturl.Values{}
	v.Set("q", *q)
	v.Set("flag", *fl)
	if *limit > 0 {
		v.Set("limit", fmt.Sprint(*limit))
	}
	if *offset > 0 {
		v.Set("offset", fmt.Sprint(*offset))
	}
	raw, err := c.fetch("GET", "/library?"+v.Encode(), nil)
	if err != nil {
		return err
	}
	var out struct {
		Items []struct {
			Path        string   `json:"path"`
			DurationSec float64  `json:"duration_sec"`
			Flags       []string `json:"flags"`
		}
		Total int
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if *paths {
		for _, it := range out.Items {
			fmt.Fprintln(c.out, it.Path)
		}
		return nil
	}
	for _, it := range out.Items {
		line := fmt.Sprintf("%8s  %s", clock(it.DurationSec), it.Path)
		if len(it.Flags) > 0 {
			line += "  [" + strings.Join(it.Flags, ",") + "]"
		}
		fmt.Fprintln(c.out, line)
	}
	fmt.Fprintf(c.out, "%d of %d\n", len(out.Items), out.Total)
	return nil
}

func (c *client) playlists(args []string, stdin io.Reader) error {
	path := func(name string, tail ...string) string {
		return "/playlists/" + neturl.PathEscape(name) + strings.Join(tail, "")
	}
	switch {
	case len(args) == 0:
		raw, err := c.fetch("GET", "/playlists", nil)
		if err != nil {
			return err
		}
		var out struct {
			Playlists []struct {
				Name       string
				Items      int
				Active     bool
				NoSkipVote bool `json:"no_skip_vote"`
				NoNextVote bool `json:"no_next_vote"`
			}
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		for _, p := range out.Playlists {
			mark := " "
			if p.Active {
				mark = "*"
			}
			note := ""
			if p.NoSkipVote || p.NoNextVote {
				var off []string
				if p.NoSkipVote {
					off = append(off, "skip")
				}
				if p.NoNextVote {
					off = append(off, "next")
				}
				note = "  [no " + strings.Join(off, "/") + " vote]"
			}
			fmt.Fprintf(c.out, "%s %s (%d items)%s\n", mark, p.Name, p.Items, note)
		}
		return nil
	case len(args) == 2 && args[0] == "show":
		raw, err := c.fetch("GET", path(args[1]), nil)
		if err != nil {
			return err
		}
		var out struct {
			Name   string
			Active bool
			Items  []item
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s%s\n", out.Name, map[bool]string{true: " (active)", false: ""}[out.Active])
		for i, it := range out.Items {
			fmt.Fprintf(c.out, "%4d  %8s  %s\n", i+1, clock(it.DurationSec), it.Title)
		}
		return nil
	case len(args) >= 3 && (args[0] == "set" || args[0] == "add" || args[0] == "remove"):
		items, err := itemArgs(args[2:], stdin)
		if err != nil {
			return err
		}
		body := map[string]any{"items": items}
		switch args[0] {
		case "set":
			return c.call("PUT", path(args[1]), body)
		case "add":
			return c.call("POST", path(args[1], "/items"), body)
		}
		return c.call("POST", path(args[1], "/remove"), body)
	case len(args) >= 3 && args[0] == "options":
		// "skip=off" means: no skip votes while this playlist plays
		body, err := onOffArgs(args[2:], map[string]string{"skip": "no_skip_vote", "next": "no_next_vote"})
		if err != nil {
			return err
		}
		for k, on := range body {
			body[k] = !on
		}
		return c.call("PUT", path(args[1], "/options"), body)
	case len(args) == 2 && args[0] == "delete":
		return c.call("DELETE", path(args[1]), nil)
	case len(args) == 2 && args[0] == "activate":
		return c.call("POST", path(args[1], "/activate"), nil)
	}
	return fmt.Errorf("unknown playlists command (run ctl without arguments for help)")
}

func (c *client) master(args []string) error {
	if len(args) >= 2 && args[0] == "set" {
		if _, err := c.fetch("PUT", "/master", map[string]any{"playlists": args[1:]}); err != nil {
			return err
		}
	} else if len(args) != 0 {
		return fmt.Errorf("usage: master [set <name>...]")
	}
	raw, err := c.fetch("GET", "/master", nil)
	if err != nil {
		return err
	}
	var out struct {
		Playlists []string
		Current   int
		OneOff    []string `json:"one_off"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if len(out.Playlists) == 0 {
		fmt.Fprintln(c.out, "no rotation yet: activate a playlist or run: master set <name>...")
		return nil
	}
	for i, n := range out.Playlists {
		mark := " "
		if i == out.Current {
			mark = "*"
		}
		fmt.Fprintf(c.out, "%s %d. %s\n", mark, i+1, n)
	}
	if len(out.OneOff) > 0 {
		fmt.Fprintf(c.out, "next, once: %s\n", strings.Join(out.OneOff, ", "))
	}
	return nil
}

func (c *client) outputs() error {
	raw, err := c.fetch("GET", "/outputs", nil)
	if err != nil {
		return err
	}
	var out struct {
		Outputs []struct {
			Name      string
			Rendition int
			State     string
			Restarts  int
			Dropped   int64
			LastError string `json:"last_error"`
		}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	for _, o := range out.Outputs {
		line := fmt.Sprintf("%-16s %-8s rendition %d  restarts %d  dropped %d", o.Name, o.State, o.Rendition, o.Restarts, o.Dropped)
		if o.LastError != "" {
			line += "\n                 last error: " + o.LastError
		}
		fmt.Fprintln(c.out, line)
	}
	return nil
}

func onOffArgs(args []string, names map[string]string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		field, known := names[k]
		if !ok || !known || (v != "on" && v != "off") {
			return nil, fmt.Errorf("%q: want one of %s as name=on|off", a, strings.Join(sortedKeys(names), ", "))
		}
		out[field] = v == "on"
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func (c *client) vote(args []string) error {
	switch {
	case len(args) >= 2 && args[0] == "flags":
		body, err := onOffArgs(args[1:], map[string]string{"skip": "skip", "next": "next"})
		if err != nil {
			return err
		}
		return c.call("POST", "/votes/flags", body)
	case len(args) == 4 && args[0] == "skip":
		return c.call("POST", "/votes/skip", map[string]string{"choice": args[1], "platform": args[2], "user": args[3]})
	case len(args) == 4 && (args[0] == "next" || args[0] == "playlist") && args[1] != "open" && args[1] != "close":
		return c.call("POST", "/votes/"+args[0], map[string]string{"candidate": args[1], "platform": args[2], "user": args[3]})
	case len(args) == 2 && args[0] == "playlist" && args[1] == "close":
		return c.call("POST", "/votes/playlist/close", nil)
	case len(args) >= 2 && args[0] == "playlist" && args[1] == "open":
		fs := flag.NewFlagSet("vote playlist open", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		d := fs.String("d", "", "")
		if err := fs.Parse(args[2:]); err != nil {
			return fmt.Errorf("usage: ctl vote playlist open [-d 30m] [name...]")
		}
		return c.call("POST", "/votes/playlist/open", map[string]any{"duration": *d, "playlists": fs.Args()})
	}
	return fmt.Errorf("unknown vote command (run ctl without arguments for help)")
}

func (c *client) votes() error {
	raw, err := c.fetch("GET", "/votes", nil)
	if err != nil {
		return err
	}
	var v struct {
		Skip struct {
			Enabled, Open bool
			For, Against  int
			MinVotes      int `json:"min_votes"`
			Chance        float64
		}
		Next, Playlist struct {
			Open       bool
			Candidates []struct {
				N     int
				Title string
				Votes int
			}
		}
		Notice string
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	switch {
	case !v.Skip.Enabled:
		fmt.Fprintf(c.out, "skip vote:     off (chance %.0f%%)\n", v.Skip.Chance*100)
	case v.Skip.Open:
		fmt.Fprintf(c.out, "skip vote:     open, %d/%d for, %d against, chance %.0f%%\n", v.Skip.For, v.Skip.MinVotes, v.Skip.Against, v.Skip.Chance*100)
	default:
		fmt.Fprintf(c.out, "skip vote:     closed (chance %.0f%%)\n", v.Skip.Chance*100)
	}
	for _, ch := range []struct {
		name string
		v    struct {
			Open       bool
			Candidates []struct {
				N     int
				Title string
				Votes int
			}
		}
	}{{"next vote", v.Next}, {"playlist vote", v.Playlist}} {
		if !ch.v.Open {
			fmt.Fprintf(c.out, "%-14s closed\n", ch.name+":")
			continue
		}
		fmt.Fprintf(c.out, "%-14s open\n", ch.name+":")
		for _, cand := range ch.v.Candidates {
			fmt.Fprintf(c.out, "  %d  %-40s %d\n", cand.N, cand.Title, cand.Votes)
		}
	}
	if v.Notice != "" {
		fmt.Fprintf(c.out, "notice:        %s\n", v.Notice)
	}
	return nil
}

// settings shows or changes the voting settings: "set a.b=value" edits one field, typed like the
// value it replaces.
func (c *client) settings(args []string) error {
	if len(args) == 0 {
		return c.call("GET", "/settings", nil)
	}
	if args[0] != "set" || len(args) < 2 {
		return fmt.Errorf("usage: ctl settings | ctl settings set key=value...")
	}
	raw, err := c.fetch("GET", "/settings", nil)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for _, kv := range args[1:] {
		path, val, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("%q is not key=value", kv)
		}
		if err := setPath(doc, strings.Split(path, "."), val); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return c.call("PUT", "/settings", doc)
}

func setPath(doc map[string]any, path []string, val string) error {
	cur, ok := doc[path[0]]
	if !ok {
		return fmt.Errorf("no such setting")
	}
	if len(path) > 1 {
		sub, ok := cur.(map[string]any)
		if !ok {
			return fmt.Errorf("no such setting")
		}
		return setPath(sub, path[1:], val)
	}
	switch cur.(type) {
	case bool:
		b, err := strconv.ParseBool(val)
		if err != nil {
			return fmt.Errorf("want true or false")
		}
		doc[path[0]] = b
	case float64:
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return fmt.Errorf("want a number")
		}
		doc[path[0]] = f
	case string:
		doc[path[0]] = val
	default:
		return fmt.Errorf("not a single setting")
	}
	return nil
}
