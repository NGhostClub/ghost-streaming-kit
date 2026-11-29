// Package goodgame connects the bot to a GoodGame.ru chat over its websocket protocol v2
// (https://github.com/GoodGame/API, Chat/protocol2.md): a plain websocket, JSON frames
// {"type": ..., "data": {...}}, auth with a user id and a token, join by numeric channel id.
package goodgame

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/NGhostClub/ghost-streaming-kit/internal/bot"
)

const Platform = "goodgame"

// Rights levels of protocol 2: 10 is a streamer's helper, 20 the streamer, 30 and up site staff.
const moderatorRights = 10

type Config struct {
	URL     string // default wss://chat-1.goodgame.ru/chat2/
	Channel string // numeric channel id as a string (see ResolveChannelID)
	// UserID and Token are the bot's own account. Without them the bot joins as a guest, which can
	// read the chat but not write.
	UserID int
	Token  string

	SendEvery  time.Duration // least gap between messages the bot sends; default 1.5 s
	MaxLen     int           // longest single message in characters; default 300
	BackoffMin time.Duration // reconnect backoff, default 1 s up to 60 s
	BackoffMax time.Duration
	Logger     *slog.Logger
}

func (c *Config) setDefaults() {
	if c.URL == "" {
		c.URL = "wss://chat-1.goodgame.ru/chat2/"
	}
	if c.SendEvery == 0 {
		c.SendEvery = 1500 * time.Millisecond
	}
	if c.MaxLen == 0 {
		c.MaxLen = 300
	}
	if c.BackoffMin == 0 {
		c.BackoffMin = time.Second
	}
	if c.BackoffMax == 0 {
		c.BackoffMax = time.Minute
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
}

type Chat struct {
	cfg Config
	out chan string

	mu     sync.Mutex
	ready  bool // joined, so sending can work
	conn   *websocket.Conn
	selfID string
	// echoes are the lines the bot just sent: the chat shows them back as messages of the bot's
	// own account, which may be the streamer's, whose own commands must still be heard.
	echoes map[string]time.Time
}

var _ bot.Chat = (*Chat)(nil)

func New(cfg Config) *Chat {
	cfg.setDefaults()
	return &Chat{cfg: cfg, out: make(chan string, 20), echoes: map[string]time.Time{}}
}

type frame struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// flex reads a number or a string from JSON: the docs show both for ids.
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" {
		s = ""
	}
	*f = flex(s)
	return nil
}

func (f flex) int() int { n, _ := strconv.Atoi(string(f)); return n }

// truthy reads a flag that real frames send as 0/1 and the docs show as true/false.
func (f flex) truthy() bool {
	switch strings.ToLower(string(f)) {
	case "", "0", "false", "null":
		return false
	}
	return true
}

type chatMessage struct {
	UserID     flex   `json:"user_id"`
	UserName   string `json:"user_name"`
	UserRights flex   `json:"user_rights"`
	Text       string `json:"text"`
	IsStatus   flex   `json:"isStatus"`
}

type joined struct {
	ChannelStreamer struct {
		ID flex `json:"id"`
	} `json:"channel_streamer"`
}

// Run keeps a session open, reconnecting with backoff, until ctx ends.
func (c *Chat) Run(ctx context.Context, handle func(bot.Message)) error {
	backoff := c.cfg.BackoffMin
	for ctx.Err() == nil {
		started := time.Now()
		err := c.session(ctx, handle)
		c.setReady(nil, false)
		if ctx.Err() != nil {
			return nil
		}
		c.cfg.Logger.Warn("chat connection lost", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if time.Since(started) > time.Minute {
			backoff = c.cfg.BackoffMin
		} else {
			backoff = min(backoff*2, c.cfg.BackoffMax)
		}
	}
	return nil
}

func (c *Chat) setReady(conn *websocket.Conn, ready bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conn, c.ready = conn, ready
}

func send(ctx context.Context, conn *websocket.Conn, typ string, data any) error {
	b, err := json.Marshal(map[string]any{"type": typ, "data": data})
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, b)
}

// session runs one connection from dial to close.
func (c *Chat) session(ctx context.Context, handle func(bot.Message)) error {
	conn, _, err := websocket.Dial(ctx, c.cfg.URL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://goodgame.ru"}},
	})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 << 10)
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// keepalive: a dead link shows up as a failed ping
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-sctx.Done():
				return
			case <-t.C:
				pctx, pcancel := context.WithTimeout(sctx, 15*time.Second)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					conn.CloseNow()
					return
				}
			}
		}
	}()

	streamerID := ""
	authenticated := c.cfg.Token != "" && c.cfg.UserID > 0
	join := func() error {
		return send(sctx, conn, "join", map[string]any{"channel_id": c.cfg.Channel, "hidden": 0, "mobile": false, "reload": false})
	}
	for {
		_, raw, err := conn.Read(sctx)
		if err != nil {
			return err
		}
		var f frame
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		switch f.Type {
		case "welcome":
			if authenticated {
				err = send(sctx, conn, "auth", map[string]any{"user_id": c.cfg.UserID, "token": c.cfg.Token})
			} else {
				err = join()
			}
			if err != nil {
				return err
			}
		case "success_auth":
			var d struct {
				UserID flex `json:"user_id"`
			}
			json.Unmarshal(f.Data, &d)
			c.mu.Lock()
			c.selfID = string(d.UserID)
			c.mu.Unlock()
			if err := join(); err != nil {
				return err
			}
		case "success_join":
			var d joined
			json.Unmarshal(f.Data, &d)
			streamerID = string(d.ChannelStreamer.ID)
			c.setReady(conn, true)
			if authenticated {
				go c.writer(sctx, conn)
			}
			c.cfg.Logger.Info("joined chat", "channel", c.cfg.Channel, "as_guest", !authenticated)
		case "message":
			var m chatMessage
			if json.Unmarshal(f.Data, &m) != nil || m.IsStatus.truthy() {
				continue
			}
			c.mu.Lock()
			self := c.selfID
			c.mu.Unlock()
			id := string(m.UserID)
			if id == "" || id == "0" {
				continue // guests cannot be told apart
			}
			if id == self && c.isEcho(html.UnescapeString(m.Text)) {
				continue // the bot's own line coming back
			}
			handle(bot.Message{
				Platform:  Platform,
				UserID:    id,
				Name:      html.UnescapeString(m.UserName),
				Text:      html.UnescapeString(m.Text),
				Streamer:  streamerID != "" && id == streamerID,
				Moderator: m.UserRights.int() >= moderatorRights,
			})
		case "error":
			var d struct {
				ErrorMsg string `json:"errorMsg"`
			}
			json.Unmarshal(f.Data, &d)
			c.cfg.Logger.Warn("chat error", "message", d.ErrorMsg)
		}
	}
}

// writer sends what Say queued, no faster than SendEvery.
func (c *Chat) writer(ctx context.Context, conn *websocket.Conn) {
	for {
		select {
		case <-ctx.Done():
			return
		case text := <-c.out:
			c.noteSent(text)
			err := send(ctx, conn, "send_message", map[string]any{
				"channel_id": c.cfg.Channel, "text": text, "color": "", "icon": "", "role": "", "mobile": 0,
			})
			if err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(c.cfg.SendEvery):
			}
		}
	}
}

const echoWindow = time.Minute

func (c *Chat) noteSent(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for t, at := range c.echoes {
		if now.Sub(at) > echoWindow {
			delete(c.echoes, t)
		}
	}
	c.echoes[strings.TrimSpace(text)] = now
}

// isEcho reports, once, that text is a line the bot sent a moment ago.
func (c *Chat) isEcho(text string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.TrimSpace(text)
	at, ok := c.echoes[key]
	if ok {
		delete(c.echoes, key)
	}
	return ok && time.Since(at) <= echoWindow
}

var ErrReadOnly = errors.New("goodgame: the bot has no account, it can only read the chat")

// Say queues a message (split into pieces that fit); when the queue is full the oldest line is
// dropped, since an old announcement is worth less than a fresh one.
func (c *Chat) Say(_ context.Context, text string) error {
	if c.cfg.Token == "" || c.cfg.UserID == 0 {
		return ErrReadOnly
	}
	for _, piece := range split(text, c.cfg.MaxLen) {
		for {
			select {
			case c.out <- piece:
			default:
				select {
				case <-c.out: // make room
				default:
				}
				continue
			}
			break
		}
	}
	return nil
}

// split cuts text into pieces of at most max characters, at spaces where it can.
func split(text string, max int) []string {
	r := []rune(strings.TrimSpace(text))
	var out []string
	for len(r) > max {
		cut := max
		for i := max; i > max/2; i-- {
			if r[i] == ' ' {
				cut = i
				break
			}
		}
		out = append(out, strings.TrimSpace(string(r[:cut])))
		r = []rune(strings.TrimSpace(string(r[cut:])))
	}
	if len(r) > 0 {
		out = append(out, string(r))
	}
	return out
}

// ResolveChannelID turns a channel name (the part after goodgame.ru/) into its numeric id; the
// channel id is also the chat id.
func ResolveChannelID(ctx context.Context, client *http.Client, base, name string) (string, error) {
	if base == "" {
		base = "https://goodgame.ru"
	}
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/api/getchannelstatus?fmt=json&id="+url.QueryEscape(name), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var doc map[string]struct {
		StreamID flex `json:"stream_id"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("channel %q: unexpected answer: %w", name, err)
	}
	for id := range doc {
		return id, nil
	}
	return "", fmt.Errorf("channel %q not found", name)
}
