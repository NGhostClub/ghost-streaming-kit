package bot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/bot"
)

type fakeChat struct {
	mu   sync.Mutex
	said []string
}

func (f *fakeChat) Run(ctx context.Context, handle func(bot.Message)) error { <-ctx.Done(); return nil }
func (f *fakeChat) Say(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.said = append(f.said, text)
	return nil
}

type call struct{ Method, Path, Auth, Body string }

// server answers the API: every path with the given status and body (per path prefix).
type server struct {
	t     *testing.T
	mu    sync.Mutex
	calls []call
	reply map[string][2]any // path -> {status, body}
}

func newServer(t *testing.T) (*server, *bot.API) {
	s := &server{t: t, reply: map[string][2]any{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.calls = append(s.calls, call{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)})
		rep, ok := s.reply[r.URL.Path]
		s.mu.Unlock()
		if !ok {
			rep = [2]any{200, `{"ok":true}`}
		}
		w.WriteHeader(rep[0].(int))
		io.WriteString(w, rep[1].(string))
	}))
	t.Cleanup(ts.Close)
	return s, &bot.API{Base: ts.URL, Token: "cs_bot"}
}

func (s *server) last() call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[len(s.calls)-1]
}

func (s *server) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func newBot(t *testing.T) (*bot.Bot, *server, *time.Time) {
	s, api := newServer(t)
	now := time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)
	b := bot.New(bot.Config{Platform: "goodgame", Now: func() time.Time { return now }}, api, &fakeChat{})
	return b, s, &now
}

func msg(user, text string) bot.Message {
	return bot.Message{Platform: "goodgame", UserID: user, Name: "Вася", Text: text}
}

func TestSkipAndStayCastBallotsWithTheViewersIdentity(t *testing.T) {
	b, s, now := newBot(t)
	ctx := context.Background()
	for _, tc := range []struct{ text, choice string }{
		{"!skip", "for"}, {"!скип", "for"}, {"!stay", "against"}, {"!нескип", "against"}, {"!skip против", "against"}, {"!SKIP", "for"},
	} {
		*now = now.Add(time.Minute)
		if reply := b.Handle(ctx, msg("1001", tc.text)); reply != "" {
			t.Errorf("%q: a successful ballot is silent, got %q", tc.text, reply)
		}
		c := s.last()
		var body map[string]string
		json.Unmarshal([]byte(c.Body), &body)
		if c.Path != "/votes/skip" || c.Auth != "Bearer cs_bot" || body["choice"] != tc.choice || body["platform"] != "goodgame" || body["user"] != "1001" {
			t.Errorf("%q: %+v, want a %s ballot of goodgame/1001 with the bot token", tc.text, c, tc.choice)
		}
	}
}

func TestOrdinaryChatIsIgnored(t *testing.T) {
	b, s, _ := newBot(t)
	for _, text := range []string{"привет", "skip", "!", "!unknown", "  ", "!!skip"} {
		if reply := b.Handle(context.Background(), msg("1", text)); reply != "" {
			t.Errorf("%q: replied %q", text, reply)
		}
	}
	if s.count() != 0 {
		t.Fatalf("%d API calls for chatter, want none", s.count())
	}
}

func TestOneCommandPerUserCooldown(t *testing.T) {
	b, s, now := newBot(t)
	ctx := context.Background()
	b.Handle(ctx, msg("1", "!skip"))
	b.Handle(ctx, msg("1", "!skip")) // too soon
	b.Handle(ctx, msg("2", "!skip")) // another user
	if s.count() != 2 {
		t.Fatalf("calls = %d, want 2 (the repeat within the cooldown is dropped)", s.count())
	}
	*now = now.Add(3 * time.Second)
	b.Handle(ctx, msg("1", "!skip"))
	if s.count() != 3 {
		t.Fatalf("calls = %d, want 3 after the cooldown", s.count())
	}
}

func TestChoiceVotesNeedANumberAndGoToTheRightEndpoint(t *testing.T) {
	b, s, now := newBot(t)
	ctx := context.Background()
	if reply := b.Handle(ctx, msg("1", "!next")); !strings.Contains(reply, "номер") {
		t.Fatalf("no argument: %q", reply)
	}
	*now = now.Add(time.Minute)
	for _, text := range []string{"!vote 2", "!next 2", "!голос 2"} { // !next is the old name
		*now = now.Add(time.Minute)
		b.Handle(ctx, msg("1", text))
		if c := s.last(); c.Path != "/votes/next" || !strings.Contains(c.Body, `"candidate":"2"`) {
			t.Fatalf("%s: %+v", text, c)
		}
	}
	*now = now.Add(time.Minute)
	b.Handle(ctx, msg("1", "!nextpl anime"))
	if c := s.last(); c.Path != "/votes/playlist" || !strings.Contains(c.Body, `"candidate":"anime"`) {
		t.Fatalf("nextpl: %+v", c)
	}
	*now = now.Add(time.Minute)
	b.Handle(ctx, msg("1", "!плейлист horror"))
	if c := s.last(); c.Path != "/votes/playlist" || !strings.Contains(c.Body, `"candidate":"horror"`) {
		t.Fatalf("playlist: %+v", c)
	}
}

func TestApiErrorsBecomeReadableReplies(t *testing.T) {
	b, s, now := newBot(t)
	ctx := context.Background()
	for _, tc := range []struct {
		code int
		body string
		want string
	}{
		{409, `{"error":"no vote is open"}`, "голосование закрыто"},
		{403, `{"error":"this kind of vote is switched off"}`, "выключено"},
		{404, `{"error":"no such candidate: 9"}`, "нет такого варианта"},
		{400, `{"error":"x"}`, "не понял"},
		{500, `{"error":"boom"}`, "ошибка 500"},
	} {
		*now = now.Add(time.Minute)
		s.mu.Lock()
		s.reply["/votes/skip"] = [2]any{tc.code, tc.body}
		s.mu.Unlock()
		reply := b.Handle(ctx, msg("1", "!skip"))
		if !strings.HasPrefix(reply, "Вася, ") || !strings.Contains(reply, tc.want) {
			t.Errorf("%d: %q, want it to address the user and say %q", tc.code, reply, tc.want)
		}
	}
	// the runner being down is reported without technical detail
	*now = now.Add(time.Minute)
	dead := bot.New(bot.Config{Platform: "goodgame", Now: func() time.Time { return *now }}, &bot.API{Base: "http://127.0.0.1:1", Token: "x"}, &fakeChat{})
	if reply := dead.Handle(ctx, msg("1", "!skip")); !strings.Contains(reply, "недоступен") {
		t.Fatalf("runner down: %q", reply)
	}
}

func TestOnlyTheStreamerAndModeratorsMaySkip(t *testing.T) {
	b, s, now := newBot(t)
	ctx := context.Background()
	if reply := b.Handle(ctx, msg("1", "!forceskip")); !strings.Contains(reply, "стримера") || s.count() != 0 {
		t.Fatalf("viewer: %q, calls %d", reply, s.count())
	}
	for _, role := range []string{"streamer", "moderator"} {
		*now = now.Add(time.Minute)
		m := msg("9", "!форскип")
		m.Streamer, m.Moderator = role == "streamer", role == "moderator"
		if reply := b.Handle(ctx, m); reply != "" {
			t.Errorf("%s: %q", role, reply)
		}
		if c := s.last(); c.Path != "/skip" || c.Method != "POST" {
			t.Errorf("%s: %+v", role, c)
		}
	}
	*now = now.Add(time.Minute)
	m := msg("9", "!титры")
	m.Moderator = true
	b.Handle(ctx, m)
	if c := s.last(); c.Path != "/credits/skip" {
		t.Fatalf("skipcredits: %+v", c)
	}
}

func TestOnlyTheStreamerSwitchesVotingAndKeepsTheRestOfTheSettings(t *testing.T) {
	b, s, now := newBot(t)
	ctx := context.Background()
	s.reply["/votes/flags"] = [2]any{200, `{"skip":false,"next":true}`}
	s.reply["/votes"] = [2]any{200, `{"skip":{"enabled":true},"next":{"enabled":false},"playlist":{}}`}

	// moderators of the chat are not enough: it is the streamer's switch
	m := msg("1", "!голосования выкл")
	m.Moderator = true
	if reply := b.Handle(ctx, m); !strings.Contains(reply, "только стример") || s.count() != 0 {
		t.Fatalf("moderator: %q, calls %d", reply, s.count())
	}

	for _, tc := range []struct{ text, body string }{
		{"!голосования выкл пропуск", `{"skip":false}`},
		{"!voting on next", `{"next":true}`},
		{"!голосования вкл", `{"next":true,"skip":true}`},
		{"!voting off", `{"next":false,"skip":false}`},
	} {
		*now = now.Add(time.Minute)
		m := msg("9", tc.text)
		m.Streamer = true
		reply := b.Handle(ctx, m)
		c := s.last()
		if c.Path != "/votes/flags" || !jsonEqual(c.Body, tc.body) || !strings.Contains(reply, "голосования: пропуск выкл, следующий фильм вкл") {
			t.Errorf("%q: %+v reply %q, want %s", tc.text, c, reply, tc.body)
		}
	}

	*now = now.Add(time.Minute)
	m = msg("9", "!голосования")
	m.Streamer = true
	if reply := b.Handle(ctx, m); reply != "голосования: пропуск вкл, следующий фильм выкл" {
		t.Errorf("status: %q", reply)
	}
	*now = now.Add(time.Minute)
	m = msg("9", "!голосования может")
	m.Streamer = true
	if reply := b.Handle(ctx, m); !strings.Contains(reply, "вкл|выкл") {
		t.Errorf("bad argument: %q", reply)
	}
}

func jsonEqual(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && fmt.Sprint(x) == fmt.Sprint(y)
}

func TestVotesAndNowLines(t *testing.T) {
	b, s, now := newBot(t)
	ctx := context.Background()
	s.reply["/votes"] = [2]any{200, `{"skip":{"enabled":true,"open":true,"for":1,"against":0,"min_votes":3,"chance":0.8},
		"next":{"open":true,"candidates":[{"n":1,"title":"Alien","votes":2},{"n":2,"title":"Heat","votes":0}]},"playlist":{"open":false,"candidates":[]}}`}
	reply := b.Handle(ctx, msg("1", "!votes"))
	for _, want := range []string{"пропуск: 1/3 за, 0 против, шанс 80%", "следующий (!vote N): 1) Alien (2)  2) Heat (0)"} {
		if !strings.Contains(reply, want) {
			t.Errorf("votes line %q lacks %q", reply, want)
		}
	}
	s.reply["/votes"] = [2]any{200, `{"skip":{"enabled":false},"next":{"open":false},"playlist":{"open":false}}`}
	*now = now.Add(time.Minute)
	if reply := b.Handle(ctx, msg("1", "!голоса")); reply != "сейчас ничего не голосуем" {
		t.Errorf("nothing open: %q", reply)
	}

	s.reply["/status"] = [2]any{200, `{"state":"playing","current":{"title":"Alien","duration_sec":7000},"position_sec":125,"next":{"title":"Heat"}}`}
	*now = now.Add(time.Minute)
	if reply := b.Handle(ctx, msg("1", "!сейчас")); reply != "сейчас: Alien (2:05 / 1:56:40), дальше: Heat" {
		t.Errorf("now: %q", reply)
	}
	if reply := b.Handle(ctx, msg("2", "!помощь")); !strings.Contains(reply, "!skip") {
		t.Errorf("help: %q", reply)
	}
}

func TestEventsStreamParsing(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cs_bot" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, "event: snapshot\ndata: {\"state\":\"playing\"}\n\n"+
			"event: started\ndata: {\"type\":\"started\",\"item\":{\"title\":\"Alien\"}}\n\n"+
			": keep-alive\n\n"+
			"event: vote\ndata: {\"type\":\"vote\",\"vote\":{\"kind\":\"skip\",\"action\":\"passed\",\"for\":3,\"passed\":true,\"skipped\":true,\"chance\":0.8}}\n\n")
	}))
	defer ts.Close()
	var got []bot.Event
	api := &bot.API{Base: ts.URL, Token: "cs_bot"}
	if err := api.Events(context.Background(), func(e bot.Event) { got = append(got, e) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Item.Title != "Alien" || !got[1].Vote.Skipped || got[1].Vote.Chance != 0.8 {
		t.Fatalf("events = %+v, want the snapshot (no type) skipped and the two others parsed", got)
	}
	if err := (&bot.API{Base: ts.URL, Token: "wrong"}).Events(context.Background(), func(bot.Event) {}); err == nil {
		t.Fatal("a refused token must be an error")
	}
}

func TestConfigFile(t *testing.T) {
	t.Setenv("BOT_TOK", "cs_abc")
	t.Setenv("GG_TOK", "ggsecret")
	write := func(body string) string {
		p := t.TempDir() + "/bot.yaml"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := "api: {url: \"http://127.0.0.1:8080\", token: \"${BOT_TOK}\"}\ngoodgame: {channel: miker, user_id: 5, token: \"${GG_TOK}\"}\ncooldown: 3s\n"
	c, err := bot.LoadFile(write(ok))
	if err != nil || c.API.Token != "cs_abc" || c.GoodGame.Token != "ggsecret" || c.GoodGame.UserID != 5 || c.Cooldown != 3*time.Second {
		t.Fatalf("config = %+v err %v", c, err)
	}
	if _, err := bot.LoadFile(write("api: {url: \"http://127.0.0.1:8080\", token: x}\ngoodgame: {channel: miker}\n")); err != nil {
		t.Fatalf("a read-only bot (no account) must load: %v", err)
	}

	for name, body := range map[string]string{
		"remote api":       "api: {url: \"http://10.0.0.5:8080\", token: x}\ngoodgame: {channel: m}\n",
		"https":            "api: {url: \"https://127.0.0.1:8080\", token: x}\ngoodgame: {channel: m}\n",
		"no token":         "api: {url: \"http://127.0.0.1:8080\"}\ngoodgame: {channel: m}\n",
		"no channel":       "api: {url: \"http://127.0.0.1:8080\", token: x}\n",
		"id without token": "api: {url: \"http://127.0.0.1:8080\", token: x}\ngoodgame: {channel: m, user_id: 5}\n",
		"unknown key":      ok + "oops: 1\n",
		"unset variable":   "api: {url: \"http://127.0.0.1:8080\", token: \"${NOPE_NOT_SET}\"}\ngoodgame: {channel: m}\n",
	} {
		if _, err := bot.LoadFile(write(body)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestNothingTheBotSaysLooksLikeACommand(t *testing.T) {
	b, s, now := newBot(t)
	s.reply["/votes"] = [2]any{200, `{"skip":{"enabled":true,"open":true,"for":0,"min_votes":3,"chance":1},"next":{"open":true,"candidates":[{"n":1,"title":"!skip","votes":0}]},"playlist":{"open":false}}`}
	s.reply["/status"] = [2]any{200, `{"state":"playing","current":{"title":"!skip","duration_sec":10},"next":{"title":"!next 1"}}`}
	for _, text := range []string{"!help", "!votes", "!now", "!next"} {
		*now = now.Add(time.Minute)
		reply := b.Handle(context.Background(), msg("1", text))
		if strings.HasPrefix(strings.TrimSpace(reply), "!") {
			t.Errorf("%s: %q starts with the prefix: on an account the bot hears itself on, that would run as a command", text, reply)
		}
	}
}

func streamerSays(t *testing.T, b *bot.Bot, now *time.Time, text string) string {
	t.Helper()
	*now = now.Add(time.Minute)
	m := msg("9", text)
	m.Streamer = true
	return b.Handle(context.Background(), m)
}

func TestQueueGotoAndMasterAreForTheStreamerOnly(t *testing.T) {
	b, s, _ := newBot(t)
	for i, text := range []string{"!queue 5", "!очередь", "!goto 3", "!перейти 3", "!master", "!мастер"} {
		m := msg(fmt.Sprint("mod", i), text) // a user of its own each time: no cooldown in the way
		m.Moderator = true
		if reply := b.Handle(context.Background(), m); !strings.Contains(reply, "команда стримера") {
			t.Errorf("%q by a moderator: %q", text, reply)
		}
	}
	if s.count() != 0 {
		t.Fatalf("%d API calls from non-streamers, want none", s.count())
	}
}

func TestQueueCommands(t *testing.T) {
	b, s, now := newBot(t)
	s.reply["/queue"] = [2]any{200, `{"next":{"title":"N"},"queue":[{"title":"A"},{"title":"B"}],"title":"Picked"}`}
	if reply := streamerSays(t, b, now, "!очередь"); reply != "в очереди: 1) A  2) B" {
		t.Errorf("show: %q", reply)
	}
	if reply := streamerSays(t, b, now, "!queue 7"); reply != "в очереди: Picked" || s.last().Method != "POST" || !jsonEqual(s.last().Body, `{"playlist_pos":7}`) {
		t.Errorf("pick: %q %+v", reply, s.last())
	}
	if reply := streamerSays(t, b, now, "!queue убрать 2"); !strings.Contains(reply, "№2") || s.last().Method != "DELETE" || s.last().Path != "/queue/2" {
		t.Errorf("remove: %q %+v", reply, s.last())
	}
	if reply := streamerSays(t, b, now, "!очередь очистить"); reply != "очередь пуста" || s.last().Path != "/queue/clear" {
		t.Errorf("clear: %q %+v", reply, s.last())
	}
}

func TestQueueByNameSearchesTheLibrary(t *testing.T) {
	b, s, now := newBot(t)
	s.reply["/library"] = [2]any{200, `{"items":[{"id":"abc","title":"Clue"}],"total":1}`}
	if reply := streamerSays(t, b, now, "!queue Clue"); reply != "в очереди: Clue" || s.last().Path != "/queue" || !jsonEqual(s.last().Body, `{"item":"abc"}`) {
		t.Errorf("one match: %q %+v", reply, s.last())
	}
	s.reply["/library"] = [2]any{200, `{"items":[{"id":"1","title":"Dune 1984"},{"id":"2","title":"Dune 2021"}],"total":2}`}
	before := s.count()
	if reply := streamerSays(t, b, now, "!очередь Dune"); !strings.Contains(reply, "нашлось 2") || !strings.Contains(reply, "Dune 2021") || s.count() != before+1 {
		t.Errorf("several matches: %q", reply)
	}
	s.reply["/library"] = [2]any{200, `{"items":[],"total":0}`}
	if reply := streamerSays(t, b, now, "!queue Nothing"); !strings.Contains(reply, "нет") {
		t.Errorf("no match: %q", reply)
	}
}

func TestGotoAndMaster(t *testing.T) {
	b, s, now := newBot(t)
	s.reply["/playlist/goto"] = [2]any{200, `{"title":"Ep 12"}`}
	if reply := streamerSays(t, b, now, "!goto 12"); reply != "играет №12: Ep 12" || !jsonEqual(s.last().Body, `{"n":12,"now":true}`) {
		t.Errorf("goto: %q %+v", reply, s.last())
	}
	streamerSays(t, b, now, "!перейти 12 дальше")
	if !jsonEqual(s.last().Body, `{"n":12,"now":false}`) {
		t.Errorf("goto next: %+v", s.last())
	}
	if reply := streamerSays(t, b, now, "!goto abc"); !strings.Contains(reply, "номер в плейлисте") {
		t.Errorf("bad goto: %q", reply)
	}
	s.reply["/playlist/goto"] = [2]any{404, `{"error":"no such number"}`}
	if reply := streamerSays(t, b, now, "!goto 99"); !strings.Contains(reply, "нет такого номера") {
		t.Errorf("unknown number: %q", reply)
	}
	s.reply["/master"] = [2]any{200, `{"playlists":["tbbt","movies"],"current":1,"one_off":["anime"]}`}
	if reply := streamerSays(t, b, now, "!мастер"); reply != "мастер: tbbt → [movies] (один раз дальше: anime)" {
		t.Errorf("master: %q", reply)
	}
}
