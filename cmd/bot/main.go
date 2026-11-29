// Command bot lets the viewers of a GoodGame chat vote on the stream.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/bot"
	"github.com/NGhostClub/ghost-streaming-kit/internal/bot/goodgame"
)

func main() {
	path := flag.String("config", "bot.yaml", "bot config file")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	cfg, err := bot.LoadFile(*path)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	channel := cfg.GoodGame.Channel
	if _, err := strconv.Atoi(channel); err != nil { // a name: look up its id
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		channel, err = goodgame.ResolveChannelID(rctx, nil, "", channel)
		cancel()
		if err != nil {
			log.Error("channel", "err", err)
			os.Exit(1)
		}
	}

	chat := goodgame.New(goodgame.Config{Channel: channel, UserID: cfg.GoodGame.UserID, Token: cfg.GoodGame.Token, Logger: log})
	b := bot.New(bot.Config{Platform: goodgame.Platform, Prefix: cfg.Prefix, UserCooldown: cfg.Cooldown, Logger: log},
		&bot.API{Base: cfg.API.URL, Token: cfg.API.Token}, chat)
	log.Info("bot started", "channel", channel, "can_write", cfg.GoodGame.UserID != 0)
	if err := b.Run(ctx); err != nil {
		log.Error("bot", "err", err)
		os.Exit(1)
	}
}
