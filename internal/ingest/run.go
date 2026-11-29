package ingest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/NGhostClub/ghost-streaming-kit/internal/library"
)

// TargetLUFS is the integrated loudness every Item is brought to by a fixed gain.
const TargetLUFS = -16.0

var videoExt = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".mov": true, ".ts": true,
	".webm": true, ".mpg": true, ".mpeg": true, ".wmv": true, ".flv": true,
}

type Options struct {
	Root     string
	Force    bool // re-probe files whose size and mtime did not change
	Loudness bool // measure integrated loudness (decodes the whole audio track)
	Report   io.Writer

	// Prober returns `ffprobe -show_format -show_streams -show_chapters -of json`; Meter returns
	// integrated LUFS. Both default to the real tools and exist so Run can be tested.
	Prober func(ctx context.Context, path string) ([]byte, error)
	Meter  func(ctx context.Context, path string) (float64, error)
}

type Summary struct {
	New, Updated, Unchanged, Failed int
}

// Run walks Root and brings the Library in line with the files found. Files that cannot be
// probed are reported and skipped; Items whose file disappeared are left in the Library.
func Run(ctx context.Context, lib *library.Library, opt Options) (Summary, error) {
	if opt.Prober == nil {
		opt.Prober = ffprobe
	}
	if opt.Meter == nil {
		opt.Meter = ebur128
	}
	if opt.Report == nil {
		opt.Report = io.Discard
	}
	var sum Summary
	err := filepath.WalkDir(opt.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == opt.Root {
				return err // nothing to scan at all
			}
			// a folder or file that cannot be read (lost+found, a permission) must not stop the scan
			fmt.Fprintf(opt.Report, "SKIP %s: %v\n", p, err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || !videoExt[strings.ToLower(filepath.Ext(p))] {
			return nil
		}
		rel, _ := filepath.Rel(opt.Root, p)
		rel = filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		size, mtime := info.Size(), info.ModTime().Unix()

		existing, err := lib.ByPath(ctx, rel)
		known := err == nil
		if err != nil && !errors.Is(err, library.ErrNotFound) {
			return err
		}
		id := library.ItemID(rel)

		if known && !opt.Force && existing.Size == size && existing.ModTime == mtime {
			sum.Unchanged++
		} else {
			data, err := opt.Prober(ctx, p)
			var it library.Item
			if err == nil {
				it, err = Parse(rel, size, mtime, data)
			}
			if err != nil {
				sum.Failed++
				fmt.Fprintf(opt.Report, "FAIL %s: %v\n", rel, err)
				return nil
			}
			if err := lib.Upsert(ctx, it); err != nil {
				return err
			}
			if known {
				sum.Updated++
			} else {
				sum.New++
			}
			if len(it.Flags) > 0 {
				fmt.Fprintf(opt.Report, "FLAG %s: %s\n", rel, strings.Join(it.Flags, ","))
			}
			existing.GainDB = nil // the file changed, so an old measurement is stale
		}

		if opt.Loudness && (existing.GainDB == nil) {
			lufs, err := opt.Meter(ctx, p)
			if err != nil {
				fmt.Fprintf(opt.Report, "FAIL %s: loudness: %v\n", rel, err)
				return nil
			}
			return lib.SetGain(ctx, id, TargetLUFS-lufs)
		}
		return nil
	})
	return sum, err
}

func ffprobe(ctx context.Context, path string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_format", "-show_streams",
		"-show_chapters", "-of", "json", path).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return nil, fmt.Errorf("ffprobe: %s", strings.TrimSpace(string(ee.Stderr)))
	}
	return out, err
}

var integrated = regexp.MustCompile(`I:\s+(-?\d+(?:\.\d+)?) LUFS`)

func ebur128(ctx context.Context, path string) (float64, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-hide_banner", "-i", path, "-map", "0:a:0",
		"-af", "ebur128=framelog=quiet", "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("ffmpeg: %w", err)
	}
	m := integrated.FindAllStringSubmatch(stderr.String(), -1)
	if len(m) == 0 {
		return 0, errors.New("no loudness summary in ffmpeg output")
	}
	return strconv.ParseFloat(m[len(m)-1][1], 64) // the summary comes last
}
