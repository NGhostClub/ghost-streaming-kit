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
  playlist                    show the playlist
  playlist set <item>...      replace the playlist ("-" reads one item per line from stdin)
  credits start|end           mark credits at the current position of the playing item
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
		items := rest[1:]
		if len(items) == 1 && items[0] == "-" {
			items = nil
			sc := bufio.NewScanner(stdin)
			for sc.Scan() {
				if line := strings.TrimSpace(sc.Text()); line != "" {
					items = append(items, line)
				}
			}
			if err := sc.Err(); err != nil {
				return err
			}
		}
		return c.call("PUT", "/playlist", map[string]any{"items": items})
	case cmd == "credits" && len(rest) == 1 && (rest[0] == "start" || rest[0] == "end"):
		return c.call("POST", "/credits", map[string]string{"kind": rest[0]})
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
