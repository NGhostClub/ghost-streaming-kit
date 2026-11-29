// Command ctl is the admin client of a runner's Control API. It needs no ffmpeg.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

const usage = `usage: ctl [-socket PATH | -url URL -token TOKEN] <command>

  status                      what is playing, what is next
  skip                        skip the current item
  queue                       show the queue
  queue add <item>            queue a Library path or id
  playlist                    show the active playlist
  playlist set <item>...      replace the active playlist ("-" reads one item per line from stdin)
  library [-q TEXT] [-flag legacy|hdr|interlaced|vfr] [-limit N] [-offset N]   browse the Library
  library show <item>         everything known about an item
  playlists                   list the named playlists (* marks the active one)
  playlists show <name>
  playlists set <name> <item>...    create or replace ("-" reads items from stdin)
  playlists add <name> <item>...
  playlists remove <name> <item>...
  playlists delete <name>
  playlists activate <name>   play it from the top once the current item ends
  credits start|end           mark credits at the current position of the playing item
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
		return c.call("POST", "/queue", map[string]string{"item": rest[1]})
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
			return nil, fmt.Errorf("%s (%d)", e.Error, resp.StatusCode)
		}
		return nil, fmt.Errorf("%s", resp.Status)
	}
	return raw, nil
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
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return fmt.Errorf("usage: ctl library [-q TEXT] [-flag NAME] [-limit N] [-offset N] | ctl library show <item>")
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
				Name   string
				Items  int
				Active bool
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
			fmt.Fprintf(c.out, "%s %s (%d items)\n", mark, p.Name, p.Items)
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
	case len(args) == 2 && args[0] == "delete":
		return c.call("DELETE", path(args[1]), nil)
	case len(args) == 2 && args[0] == "activate":
		return c.call("POST", path(args[1], "/activate"), nil)
	}
	return fmt.Errorf("unknown playlists command (run ctl without arguments for help)")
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
