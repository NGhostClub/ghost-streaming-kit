// Command runner plays one Channel.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/NGhostClub/ghost-streaming-kit/internal/config"
	"github.com/NGhostClub/ghost-streaming-kit/internal/runner"
)

func main() {
	path := flag.String("config", "channel.yaml", "Channel config file")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	cfg, err := config.Load(*path)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := runner.Run(ctx, cfg, log.With("channel", cfg.Channel)); err != nil {
		log.Error("runner", "err", err)
		os.Exit(1)
	}
}
