package goodgame

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/NGhostClub/ghost-streaming-kit/internal/bot"
)

// fake is a GoodGame chat server that plays the protocol from the docs.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	conns  int
	got    []frame // everything clients sent
	script func(ctx context.Context, c *websocket.Conn, n int)
}

func newFake(t *testing.T, script func(ctx context.Context, c *websocket.Conn, n int)) *fake {
	f := &fake{t: t, script: script}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // the bot sends an Origin like a browser
		if err != nil {
			return
		}
		defer c.CloseNow()
		f.mu.Lock()
		f.conns++
		n := f.conns
		f.mu.Unlock()
		f.script(r.Context(), c, n)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) url() string { return "ws" + strings.TrimPrefix(f.srv.URL, "http") }

func (f *fake) sent() []frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]frame(nil), f.got...)
}

// read waits for the client's next frame and records it.
func (f *fake) read(ctx context.Context, c *websocket.Conn) frame {
	_, raw, err := c.Read(ctx)
	if err != nil {
		f.t.Logf("server read: %v", err)
		return frame{}
	}
	var fr frame
	json.Unmarshal(raw, &fr)
	f.mu.Lock()
	f.got = append(f.got, fr)
	f.mu.Unlock()
	return fr
}

func write(ctx context.Context, c *websocket.Conn, typ string, data string) {
	c.Write(ctx, websocket.MessageText, []byte(`{"type":"`+typ+`","data":`+data+`}`))
}

type collector struct {
	mu   sync.Mutex
	msgs []bot.Message
}

func (c *collector) handle(m bot.Message) { c.mu.Lock(); c.msgs = append(c.msgs, m); c.mu.Unlock() }

func (c *collector) wait(t *testing.T, n int) []bot.Message {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		if len(c.msgs) >= n {
			out := append([]bot.Message(nil), c.msgs...)
			c.mu.Unlock()
			return out
		}
		c.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("got %d messages, want %d", len(c.msgs), n)
	return nil
}

func start(t *testing.T, ch *Chat) (*collector, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	col := &collector{}
	done := make(chan struct{})
	go func() { ch.Run(ctx, col.handle); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return col, cancel
}

func authenticatedScript(f **fake) func(ctx context.Context, c *websocket.Conn, n int) {
	return func(ctx context.Context, c *websocket.Conn, n int) {
		write(ctx, c, "welcome", `{"protocolVersion":2}`)
		(*f).read(ctx, c) // auth
		write(ctx, c, "success_auth", `{"user_id":"777","user_name":"streambot"}`)
		(*f).read(ctx, c) // join
		write(ctx, c, "success_join", `{"channel_id":"5","channel_name":"Miker","channel_streamer":{"id":5,"name":"Miker"},"access_rights":0}`)
		write(ctx, c, "message", `{"channel_id":"5","user_id":100,"user_name":"Вася","user_rights":0,"text":"!skip","isStatus":0,"message_id":1.7e12,"timestamp":1764000000,"mobile":0,"premium":0,"staff":0}`)
		write(ctx, c, "message", `{"channel_id":"5","user_id":"5","user_name":"Miker","user_rights":20,"text":"!forceskip"}`)
		write(ctx, c, "message", `{"channel_id":"5","user_id":31,"user_name":"Мод","user_rights":30,"text":"!титры"}`)
		write(ctx, c, "message", `{"channel_id":"5","user_id":0,"user_name":"","user_rights":0,"text":"!skip"}`)
		write(ctx, c, "message", `{"channel_id":"5","user_id":9,"user_name":"x","user_rights":0,"text":"!skip","isStatus":1}`)
		write(ctx, c, "message", `{"channel_id":"5","user_id":9,"user_name":"x","user_rights":0,"text":"!skip","isStatus":true}`)
		write(ctx, c, "message", `{"channel_id":"5","user_id":101,"user_name":"A&amp;B","user_rights":0,"text":"&lt;3 !next 2"}`)
		for { // keep reading what the bot says
			if (*f).read(ctx, c).Type == "" {
				return
			}
		}
	}
}

func TestAuthJoinAndTheMessagesTheBotSees(t *testing.T) {
	var f *fake
	f = newFake(t, authenticatedScript(&f))
	ch := New(Config{URL: f.url(), Channel: "5", UserID: 777, Token: "tok-secret", SendEvery: time.Millisecond})
	col, _ := start(t, ch)

	msgs := col.wait(t, 4)
	if len(msgs) != 4 {
		t.Fatalf("messages = %+v, want guests and status lines left out", msgs)
	}
	want := []struct {
		id, name, text string
		streamer, mod  bool
	}{
		{"100", "Вася", "!skip", false, false},
		{"5", "Miker", "!forceskip", true, true},
		{"31", "Мод", "!титры", false, true},
		{"101", "A&B", "<3 !next 2", false, false}, // the server escapes HTML; the bot sees plain text
	}
	for i, w := range want {
		m := msgs[i]
		if m.Platform != "goodgame" || m.UserID != w.id || m.Name != w.name || m.Text != w.text || m.Streamer != w.streamer || m.Moderator != w.mod {
			t.Errorf("message %d = %+v, want %+v", i, m, w)
		}
	}

	frames := f.sent()
	if len(frames) < 2 || frames[0].Type != "auth" || frames[1].Type != "join" {
		t.Fatalf("client frames = %+v, want auth then join", frames)
	}
	var auth struct {
		UserID int    `json:"user_id"`
		Token  string `json:"token"`
	}
	json.Unmarshal(frames[0].Data, &auth)
	if auth.UserID != 777 || auth.Token != "tok-secret" {
		t.Fatalf("auth = %+v", auth)
	}
	var join struct {
		ChannelID string `json:"channel_id"`
	}
	json.Unmarshal(frames[1].Data, &join)
	if join.ChannelID != "5" {
		t.Fatalf("join = %s", frames[1].Data)
	}
}

func TestSayPacesAndSplitsMessages(t *testing.T) {
	var f *fake
	f = newFake(t, authenticatedScript(&f))
	ch := New(Config{URL: f.url(), Channel: "5", UserID: 777, Token: "t", SendEvery: 40 * time.Millisecond, MaxLen: 20})
	col, _ := start(t, ch)
	col.wait(t, 4) // joined

	ctx := context.Background()
	ch.Say(ctx, "привет всем зрителям нашего стрима сегодня")
	ch.Say(ctx, "второе")
	deadline := time.Now().Add(5 * time.Second)
	var texts []string
	for time.Now().Before(deadline) {
		texts = texts[:0]
		for _, fr := range f.sent() {
			if fr.Type == "send_message" {
				var d struct {
					ChannelID, Text string `json:"-"`
				}
				_ = d
				var m map[string]any
				json.Unmarshal(fr.Data, &m)
				if m["channel_id"] != "5" {
					t.Fatalf("send_message = %s", fr.Data)
				}
				texts = append(texts, m["text"].(string))
			}
		}
		if len(texts) >= 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(texts) != 4 {
		t.Fatalf("sent %v, want the long line split in three plus the second message", texts)
	}
	if strings.Join(texts[:3], " ") != "привет всем зрителям нашего стрима сегодня" {
		t.Fatalf("pieces = %v, want the line back in order", texts[:3])
	}
	for _, p := range texts {
		if len([]rune(p)) > 20 {
			t.Errorf("piece %q is longer than 20 characters", p)
		}
	}
}

func TestAGuestJoinsWithoutAuthAndCannotSay(t *testing.T) {
	var f *fake
	f = newFake(t, func(ctx context.Context, c *websocket.Conn, n int) {
		write(ctx, c, "welcome", `{"protocolVersion":2}`)
		f.read(ctx, c) // the first thing a guest sends is the join
		write(ctx, c, "success_join", `{"channel_streamer":{"id":5}}`)
		write(ctx, c, "message", `{"user_id":100,"user_name":"v","user_rights":0,"text":"!now"}`)
		for f.read(ctx, c).Type != "" {
		}
	})
	ch := New(Config{URL: f.url(), Channel: "5"})
	col, _ := start(t, ch)
	col.wait(t, 1)
	if frames := f.sent(); len(frames) != 1 || frames[0].Type != "join" {
		t.Fatalf("guest frames = %+v, want only a join", frames)
	}
	if err := ch.Say(context.Background(), "hi"); err != ErrReadOnly {
		t.Fatalf("Say as a guest = %v, want ErrReadOnly", err)
	}
}

func TestReconnectsAfterTheServerHangsUp(t *testing.T) {
	var f *fake
	f = newFake(t, func(ctx context.Context, c *websocket.Conn, n int) {
		write(ctx, c, "welcome", `{}`)
		f.read(ctx, c)
		write(ctx, c, "success_join", `{"channel_streamer":{"id":5}}`)
		write(ctx, c, "message", `{"user_id":100,"user_name":"v","user_rights":0,"text":"!now"}`)
		if n == 1 {
			c.Close(websocket.StatusGoingAway, "restart")
			return
		}
		for f.read(ctx, c).Type != "" {
		}
	})
	ch := New(Config{URL: f.url(), Channel: "5", BackoffMin: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond})
	col, _ := start(t, ch)
	col.wait(t, 2) // one message per connection
	f.mu.Lock()
	conns := f.conns
	f.mu.Unlock()
	if conns < 2 {
		t.Fatalf("connections = %d, want a reconnect", conns)
	}
}

func TestResolveChannelID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("id") {
		case "miker":
			w.Write([]byte(`{"5":{"stream_id":5,"key":"miker","status":"Live"}}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if id, err := ResolveChannelID(ctx, nil, srv.URL, "miker"); err != nil || id != "5" {
		t.Fatalf("id = %q err %v", id, err)
	}
	if _, err := ResolveChannelID(ctx, nil, srv.URL, "nobody"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown channel: %v", err)
	}
}

func TestSplit(t *testing.T) {
	if got := split("  короткий  ", 50); len(got) != 1 || got[0] != "короткий" {
		t.Fatalf("short = %q", got)
	}
	if got := split(strings.Repeat("я", 25), 10); len(got) != 3 || len([]rune(got[0])) != 10 {
		t.Fatalf("no spaces: %q", got)
	}
	if got := split("", 10); len(got) != 0 {
		t.Fatalf("empty = %q", got)
	}
}

func TestTheBotHearsItsOwnAccountButNotItsOwnEcho(t *testing.T) {
	var f *fake
	f = newFake(t, func(ctx context.Context, c *websocket.Conn, n int) {
		write(ctx, c, "welcome", `{}`)
		f.read(ctx, c)
		write(ctx, c, "success_auth", `{"user_id":"5","user_name":"Miker"}`) // the bot runs on the streamer's account
		f.read(ctx, c)
		write(ctx, c, "success_join", `{"channel_streamer":{"id":5}}`)
		for {
			fr := f.read(ctx, c)
			if fr.Type == "" {
				return
			}
			if fr.Type == "send_message" { // the chat shows the bot's line back, from its account
				var d struct{ Text string }
				json.Unmarshal(fr.Data, &d)
				write(ctx, c, "message", `{"user_id":5,"user_name":"Miker","user_rights":20,"text":"`+d.Text+`"}`)
				write(ctx, c, "message", `{"user_id":5,"user_name":"Miker","user_rights":20,"text":"!forceskip"}`)
			}
		}
	})
	ch := New(Config{URL: f.url(), Channel: "5", UserID: 5, Token: "t", SendEvery: time.Millisecond})
	col, _ := start(t, ch)
	time.Sleep(200 * time.Millisecond) // joined
	ch.Say(context.Background(), "Выбираем следующий фильм")
	msgs := col.wait(t, 1)
	time.Sleep(200 * time.Millisecond)
	msgs = col.wait(t, 1)
	if len(msgs) != 1 || msgs[0].Text != "!forceskip" || !msgs[0].Streamer {
		t.Fatalf("messages = %+v, want only the streamer's own command: the bot's echo is dropped", msgs)
	}
}
