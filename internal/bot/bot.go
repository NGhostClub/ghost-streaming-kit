// Package bot lets chat viewers use the Control API: they vote and ask what is playing, and the
// streamer and moderators of the chat can skip. It talks to the runner as an API client with a
// token, and to a chat platform through the Chat interface, so one bot serves any platform.
package bot

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Message is one chat line, already tied to the platform that sent it.
type Message struct {
	Platform  string
	UserID    string // stable id on the platform; votes are counted per (Platform, UserID)
	Name      string // for replies only
	Text      string
	Streamer  bool // the owner of the channel
	Moderator bool
}

// Chat is a chat platform. Run delivers messages until ctx ends, reconnecting by itself.
type Chat interface {
	Run(ctx context.Context, handle func(Message)) error
	Say(ctx context.Context, text string) error
}

type Config struct {
	Platform string
	// Prefix starts a command; default "!".
	Prefix string
	// UserCooldown is the least time between two commands of one user; default 2 s.
	UserCooldown time.Duration
	// Now is the clock; default time.Now.
	Now func() time.Time
	// Logger gets one line per command heard (user id and command, never the chat text).
	Logger *slog.Logger
}

type Bot struct {
	cfg  Config
	api  *API
	chat Chat

	mu   sync.Mutex
	last map[string]time.Time

	playlist string // the playlist of the last announced Item; only the announce loop touches it
}

func New(cfg Config, api *API, chat Chat) *Bot {
	if cfg.Prefix == "" {
		cfg.Prefix = "!"
	}
	if cfg.UserCooldown == 0 {
		cfg.UserCooldown = 2 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &Bot{cfg: cfg, api: api, chat: chat, last: map[string]time.Time{}}
}

// Run reads the chat and announces what happens on the Channel until ctx ends.
func (b *Bot) Run(ctx context.Context) error {
	go b.announce(ctx)
	return b.chat.Run(ctx, func(m Message) {
		if reply := b.Handle(ctx, m); reply != "" {
			b.chat.Say(ctx, reply)
		}
	})
}

// command aliases: every command has English and Russian names, as chat users type them. A new
// command must get both (TestEveryCommandHasEnglishAndRussianAliases enforces it).
var aliases = map[string]string{
	// skip: vote for skipping the current film
	"skip": "skip", "скип": "skip", "пропуск": "skip",
	// stay: vote against skipping
	"stay": "stay", "keep": "stay", "noskip": "stay", "нескип": "stay", "остаться": "stay", "оставить": "stay",
	// next: vote for the next film
	"vote": "next", "next": "next", "голос": "next", "дальше": "next", "следующий": "next",
	// pl: vote for the next playlist
	"nextpl": "pl", "nextplaylist": "pl", "playlist": "pl", "pl": "pl", "следплейлист": "pl", "плейлист": "pl",
	// voting: the streamer's switch for the skip and next votes
	"voting": "voting", "votemode": "voting", "голосования": "voting",
	// votes: what can be voted on now
	"votes": "votes", "polls": "votes", "голоса": "votes",
	// now: what is playing
	"now": "now", "current": "now", "playing": "now", "сейчас": "now", "играет": "now",
	// forceskip: the streamer's and moderators' skip
	"forceskip": "forceskip", "fskip": "forceskip", "форскип": "forceskip",
	// skipcredits: jump past the credits
	"skipcredits": "skipcredits", "credits": "skipcredits", "титры": "skipcredits", "скиптитры": "skipcredits",
	// queue: the streamer's queue (add by name or playlist number, remove, clear)
	"queue": "queue", "q": "queue", "очередь": "queue",
	// goto: the streamer's jump to a playlist position
	"goto": "goto", "jump": "goto", "перейти": "goto", "прыжок": "goto",
	// master: the rotation of playlists
	"master": "master", "rotation": "master", "мастер": "master", "ротация": "master",
	// help
	"help": "help", "commands": "help", "помощь": "help", "команды": "help",
}

// helpText must not start with the prefix: the bot may speak from an account whose own lines it
// hears, and a line that looks like a command would be run as one.
const helpText = "Команды: !skip — за пропуск, !stay — против, !vote N — за следующий фильм, !nextpl N — за плейлист, !votes — голосования, !now — что идет"

// Handle runs one chat line and returns what to say back (empty for nothing).
func (b *Bot) Handle(ctx context.Context, m Message) string {
	text := strings.TrimSpace(m.Text)
	if !strings.HasPrefix(text, b.cfg.Prefix) {
		return ""
	}
	fields := strings.Fields(strings.TrimPrefix(text, b.cfg.Prefix))
	if len(fields) == 0 {
		return ""
	}
	cmd, ok := aliases[strings.ToLower(fields[0])]
	if !ok {
		return ""
	}
	if !b.allow(m) {
		return ""
	}
	args := fields[1:]
	b.cfg.Logger.Info("command", "user", m.UserID, "command", cmd, "streamer", m.Streamer, "moderator", m.Moderator)
	who := Voter{Platform: m.Platform, User: m.UserID}
	if who.Platform == "" {
		who.Platform = b.cfg.Platform
	}

	var reply string
	var err error
	switch cmd {
	case "skip", "stay":
		choice := "for"
		if cmd == "stay" || (len(args) > 0 && (args[0] == "against" || args[0] == "против")) {
			choice = "against"
		}
		_, err = b.api.VoteSkip(ctx, who, choice)
	case "next", "pl":
		if len(args) != 1 {
			return mention(m, "номер варианта: !"+fields[0]+" 2")
		}
		err = b.api.VoteChoice(ctx, cmd, who, args[0])
	case "votes":
		reply, err = b.api.VotesLine(ctx)
	case "voting":
		if !m.Streamer {
			return mention(m, "включать и выключать голосования может только стример")
		}
		reply, err = b.setVoting(ctx, args)
	case "now":
		reply, err = b.api.NowLine(ctx)
	case "queue", "goto", "master":
		if !m.Streamer {
			return mention(m, "это команда стримера")
		}
		reply, err = b.streamerPlaylist(ctx, cmd, args)
	case "help":
		return helpText
	case "forceskip", "skipcredits":
		if !m.Streamer && !m.Moderator {
			return mention(m, "это для стримера и модераторов")
		}
		if cmd == "forceskip" {
			err = b.api.Skip(ctx)
		} else {
			err = b.api.SkipCredits(ctx)
		}
	}
	if err != nil {
		b.cfg.Logger.Warn("command failed", "user", m.UserID, "command", cmd, "err", err)
		return mention(m, explain(err))
	}
	return reply
}

// Words after !queue and !goto, in both languages.
var (
	clearWords  = map[string]bool{"clear": true, "очистить": true, "сброс": true}
	removeWords = map[string]bool{"remove": true, "del": true, "убрать": true, "удалить": true}
	nextWords   = map[string]bool{"next": true, "дальше": true, "следующим": true}
)

// streamerPlaylist runs the streamer's queue, jump and rotation commands.
func (b *Bot) streamerPlaylist(ctx context.Context, cmd string, args []string) (string, error) {
	switch cmd {
	case "master":
		return b.api.MasterLine(ctx)
	case "goto":
		n, ok := position(args)
		if !ok || len(args) > 2 || len(args) == 2 && !nextWords[strings.ToLower(args[1])] {
			return "номер в плейлисте: !goto 12 (сразу) или !goto 12 дальше", nil
		}
		title, err := b.api.Goto(ctx, n, len(args) == 1)
		if err != nil {
			return "", err
		}
		return "играет №" + strconv.Itoa(n) + ": " + title, nil
	}
	switch {
	case len(args) == 0:
		return b.api.QueueLine(ctx)
	case clearWords[strings.ToLower(args[0])] && len(args) == 1:
		return "очередь пуста", b.api.QueueClear(ctx)
	case removeWords[strings.ToLower(args[0])] && len(args) == 2:
		n, ok := position(args[1:])
		if !ok {
			return "номер в очереди: !queue убрать 2", nil
		}
		return "убрал из очереди №" + strconv.Itoa(n), b.api.QueueRemove(ctx, n)
	}
	// a number is a place in the playlist, anything else is searched in the Library
	if n, ok := position(args); ok && len(args) == 1 {
		title, err := b.api.QueuePick(ctx, n)
		if err != nil {
			return "", err
		}
		return "в очереди: " + title, nil
	}
	return b.api.QueueSearch(ctx, strings.Join(args, " "))
}

// position reads the first argument as a number from 1.
func position(args []string) (int, bool) {
	if len(args) == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(args[0])
	return n, err == nil && n >= 1
}

// setVoting switches the skip and next votes: "on"/"off" (вкл/выкл) for both, or for one of "skip"
// (пропуск) and "next" (следующий). Without arguments it says how they stand.
func (b *Bot) setVoting(ctx context.Context, args []string) (string, error) {
	var on *bool
	var kinds []string
	for _, a := range args {
		switch strings.ToLower(a) {
		case "on", "вкл", "включить":
			t := true
			on = &t
		case "off", "выкл", "выключить":
			f := false
			on = &f
		case "skip", "пропуск":
			kinds = append(kinds, "skip")
		case "next", "vote", "следующий":
			kinds = append(kinds, "next")
		default:
			return "команда: !голосования вкл|выкл [пропуск|следующий]", nil
		}
	}
	if on == nil {
		return b.api.VotingLine(ctx)
	}
	if len(kinds) == 0 {
		kinds = []string{"skip", "next"}
	}
	return b.api.SetVotingFlags(ctx, kinds, *on)
}

// allow limits how often one user can trigger the bot.
func (b *Bot) allow(m Message) bool {
	key := m.Platform + "/" + m.UserID
	now := b.cfg.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.last[key]; ok && now.Sub(t) < b.cfg.UserCooldown {
		return false
	}
	b.last[key] = now
	if len(b.last) > 10000 { // forget old users instead of growing forever
		for k, t := range b.last {
			if now.Sub(t) > time.Minute {
				delete(b.last, k)
			}
		}
	}
	return true
}

func mention(m Message, text string) string {
	if m.Name == "" {
		return text
	}
	return m.Name + ", " + text
}

// explain turns an API error into something a viewer understands.
func explain(err error) string {
	var he *HTTPError
	if !errors.As(err, &he) {
		return "сервер стрима сейчас недоступен"
	}
	switch he.Code {
	case 403:
		if strings.Contains(he.Message, "switched off") {
			return "такое голосование выключено"
		}
		return "это действие недоступно"
	case 404:
		if strings.Contains(he.Message, "no such number") {
			return "нет такого номера"
		}
		return "нет такого варианта"
	case 409:
		return "сейчас так нельзя: " + shortReason(he.Message)
	case 400:
		return "не понял команду"
	}
	return "ошибка " + strconv.Itoa(he.Code)
}

func shortReason(msg string) string {
	switch {
	case strings.Contains(msg, "no vote is open"):
		return "голосование закрыто"
	case strings.Contains(msg, "nothing is playing"):
		return "ничего не играет"
	case strings.Contains(msg, "credits"):
		return "сейчас не титры"
	}
	return msg
}
