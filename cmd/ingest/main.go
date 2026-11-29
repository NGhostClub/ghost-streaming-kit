// Command ingest scans an archive with ffprobe and fills the Library.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/NGhostClub/ghost-streaming-kit/internal/ingest"
	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
)

func main() {
	root := flag.String("root", "", "archive root to scan (required)")
	db := flag.String("db", "library.db", "Library database file")
	loudness := flag.Bool("loudness", false, "measure loudness (decodes all audio, slow)")
	force := flag.Bool("force", false, "re-probe files that did not change")
	flag.Parse()
	if *root == "" {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	lib, err := library.Open(*db)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ingest:", err)
		os.Exit(1)
	}
	defer lib.Close()

	sum, err := ingest.Run(ctx, lib, ingest.Options{
		Root: *root, Force: *force, Loudness: *loudness, Report: os.Stdout,
	})
	fmt.Printf("new=%d updated=%d unchanged=%d failed=%d\n", sum.New, sum.Updated, sum.Unchanged, sum.Failed)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ingest:", err)
		os.Exit(1)
	}
}
