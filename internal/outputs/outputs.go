// Package outputs fans one MPEG-TS stream per rendition out to many Outputs. Every Output has
// its own supervised `ffmpeg -c copy`: it reconnects on its own, and one that is slow or down
// loses data instead of holding the others back (docs/adr/0005).
package outputs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const tsPacket = 188

type Spec struct {
	Name      string
	URL       string // rtmp://, rtmps://, srt://, udp://, or a file path
	Format    string // "flv" or "mpegts"; DefaultFormat(URL) when empty
	Rendition int    // which encoder rendition feeds it
}

// DefaultFormat picks the container a platform expects: RTMP wants FLV, the rest MPEG-TS.
func DefaultFormat(u string) string {
	if parsed, err := url.Parse(u); err == nil && (parsed.Scheme == "rtmp" || parsed.Scheme == "rtmps") {
		return "flv"
	}
	return "mpegts"
}

type State string

const (
	Running State = "running"
	Backoff State = "backoff" // waiting to reconnect
	Stopped State = "stopped"
)

type Status struct {
	Name      string
	Rendition int
	State     State
	Since     time.Time
	Restarts  int
	Dropped   int64 // chunks thrown away because the Output could not keep up
	LastError string
}

type Config struct {
	FFmpeg      []string // command with leading arguments; default {"ffmpeg"}
	Env         []string
	BackoffMin  time.Duration // default 1 s
	BackoffMax  time.Duration // default 30 s
	QueueChunks int           // per Output, default 512 (a few seconds)
	// StallTimeout is how long one write to an Output's ffmpeg may block before the process is
	// considered stuck and restarted; default 10 s.
	StallTimeout time.Duration
	// FlushTimeout is how long an Output's ffmpeg gets to finish after the stream ended before
	// it is killed; default 3 s.
	FlushTimeout time.Duration
	Logger       *slog.Logger
}

func (c *Config) setDefaults() {
	if len(c.FFmpeg) == 0 {
		c.FFmpeg = []string{"ffmpeg"}
	}
	if c.BackoffMin == 0 {
		c.BackoffMin = time.Second
	}
	if c.BackoffMax == 0 {
		c.BackoffMax = 30 * time.Second
	}
	if c.QueueChunks == 0 {
		c.QueueChunks = 512
	}
	if c.StallTimeout == 0 {
		c.StallTimeout = 10 * time.Second
	}
	if c.FlushTimeout == 0 {
		c.FlushTimeout = 3 * time.Second
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
}

type Fanout struct {
	cfg     Config
	pushers []*pusher
}

func New(cfg Config, specs []Spec) *Fanout {
	cfg.setDefaults()
	f := &Fanout{cfg: cfg}
	for _, s := range specs {
		if s.Format == "" {
			s.Format = DefaultFormat(s.URL)
		}
		f.pushers = append(f.pushers, &pusher{spec: s, cfg: &f.cfg, ch: make(chan []byte, cfg.QueueChunks), state: Backoff, since: time.Now()})
	}
	return f
}

// Run reads sources[i] (the stream of rendition i) and feeds every Output of that rendition. It
// returns when all sources have ended and the Outputs have flushed, or when ctx is cancelled.
func (f *Fanout) Run(ctx context.Context, sources []io.Reader) error {
	var wg sync.WaitGroup
	for _, p := range f.pushers {
		if p.spec.Rendition < 0 || p.spec.Rendition >= len(sources) {
			return fmt.Errorf("output %q: no rendition %d", p.spec.Name, p.spec.Rendition)
		}
		wg.Add(1)
		go func() { defer wg.Done(); p.run(ctx) }()
	}
	var rg sync.WaitGroup
	for i, src := range sources {
		var mine []*pusher
		for _, p := range f.pushers {
			if p.spec.Rendition == i {
				mine = append(mine, p)
			}
		}
		rg.Add(1)
		go func() { defer rg.Done(); distribute(src, mine) }()
	}
	rg.Wait() // every source ended
	for _, p := range f.pushers {
		close(p.ch) // lets each pusher drain and finish
	}
	wg.Wait()
	return ctx.Err()
}

// distribute splits the stream into whole TS packets and offers each chunk to every pusher.
func distribute(src io.Reader, to []*pusher) {
	buf := make([]byte, tsPacket*128)
	have := 0
	for {
		n, err := src.Read(buf[have:])
		have += n
		if whole := have / tsPacket * tsPacket; whole > 0 {
			chunk := append([]byte(nil), buf[:whole]...)
			for _, p := range to {
				select {
				case p.ch <- chunk:
				default:
					p.dropped.Add(1)
				}
			}
			have = copy(buf, buf[whole:have])
		}
		if err != nil {
			return
		}
	}
}

func (f *Fanout) Status() []Status {
	out := make([]Status, 0, len(f.pushers))
	for _, p := range f.pushers {
		out = append(out, p.status())
	}
	return out
}

type pusher struct {
	spec    Spec
	cfg     *Config
	ch      chan []byte
	dropped atomic.Int64

	mu       sync.Mutex
	state    State
	since    time.Time
	restarts int
	lastErr  string
}

func (p *pusher) status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Status{Name: p.spec.Name, Rendition: p.spec.Rendition, State: p.state, Since: p.since,
		Restarts: p.restarts, Dropped: p.dropped.Load(), LastError: p.lastErr}
}

func (p *pusher) set(s State, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state, p.since = s, time.Now()
	if err != nil {
		p.lastErr = oneLine(redact(err.Error(), p.spec.URL))
	}
}

// pushArgs copies the TS from stdin to the Output without re-encoding.
func pushArgs(s Spec) []string {
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostats", "-y", "-f", "mpegts", "-i", "pipe:0", "-c", "copy"}
	if s.Format == "flv" {
		// AAC in FLV needs the configuration out of band, not ADTS headers
		args = append(args, "-bsf:a", "aac_adtstoasc", "-flvflags", "no_duration_filesize")
	}
	return append(args, "-f", s.Format, s.URL)
}

func (p *pusher) run(ctx context.Context) {
	defer p.set(Stopped, nil)
	backoff := p.cfg.BackoffMin
	first := true
	for ctx.Err() == nil {
		if !first {
			p.mu.Lock()
			p.restarts++
			p.mu.Unlock()
		}
		started := time.Now()
		restart := !first
		first = false
		finished, err := p.once(ctx, restart)
		if finished || ctx.Err() != nil {
			return
		}
		p.cfg.Logger.Warn("output stopped, reconnecting", "output", p.spec.Name, "err", redact(fmt.Sprint(err), p.spec.URL), "in", backoff)
		p.set(Backoff, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if time.Since(started) > 30*time.Second {
			backoff = p.cfg.BackoffMin // it ran for a while, so this is a new problem
		} else {
			backoff = min(backoff*2, p.cfg.BackoffMax)
		}
	}
}

// once runs one ffmpeg until it exits (finished false) or the stream ended (finished true).
func (p *pusher) once(ctx context.Context, restart bool) (finished bool, err error) {
	for restart && len(p.ch) > 0 { // what piled up while the Output was down is stale
		select {
		case <-p.ch:
		default:
		}
	}
	cmd := exec.Command(p.cfg.FFmpeg[0], append(append([]string{}, p.cfg.FFmpeg[1:]...), pushArgs(p.spec)...)...)
	cmd.Env = append(os.Environ(), p.cfg.Env...)
	var stderr tail
	cmd.Stderr = &stderr
	// our own pipe, not StdinPipe: its write end takes a deadline, so a stuck ffmpeg cannot block us
	pr, stdin, err := os.Pipe()
	if err != nil {
		return false, err
	}
	cmd.Stdin = pr
	if err := cmd.Start(); err != nil {
		pr.Close()
		stdin.Close()
		return false, err
	}
	pr.Close()
	p.set(Running, nil)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	stop := func() { stdin.Close(); cmd.Process.Kill(); <-exited }
	for {
		select {
		case <-ctx.Done():
			stop()
			return false, ctx.Err()
		case err := <-exited:
			stdin.Close()
			return false, exitError(err, &stderr)
		case chunk, ok := <-p.ch:
			if !ok { // the stream ended: let ffmpeg write out what it has
				stdin.Close()
				select {
				case <-exited:
				case <-time.After(p.cfg.FlushTimeout):
					cmd.Process.Kill()
					<-exited
				}
				return true, nil
			}
			stdin.SetWriteDeadline(time.Now().Add(p.cfg.StallTimeout))
			if _, werr := stdin.Write(chunk); werr != nil {
				stop()
				if errors.Is(werr, os.ErrDeadlineExceeded) {
					werr = fmt.Errorf("output stopped reading for %v", p.cfg.StallTimeout)
				}
				return false, exitError(werr, &stderr)
			}
		}
	}
}

// oneLine folds ffmpeg's multi-line message into a short single line for status displays.
func oneLine(msg string) string {
	var lines []string
	for _, l := range strings.Split(msg, "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	msg = strings.Join(lines, " | ")
	if r := []rune(msg); len(r) > 240 {
		msg = string(r[:240]) + "…"
	}
	return msg
}

// redact hides what a stream URL carries (stream keys travel in the path or the query) in text
// that ffmpeg prints, before it reaches logs or the API.
func redact(text, rawURL string) string {
	secrets := []string{rawURL}
	if u, err := url.Parse(rawURL); err == nil {
		parts := []string{u.User.String(), strings.Trim(u.Path, "/"), path.Base(u.Path), u.RawQuery}
		for _, vals := range u.Query() {
			parts = append(parts, vals...)
		}
		for _, part := range parts {
			if len(part) >= 6 {
				secrets = append(secrets, part)
			}
		}
	}
	// longest first, so a whole URL goes before the pieces it contains
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	for _, sec := range secrets {
		text = strings.ReplaceAll(text, sec, "***")
	}
	return text
}

func exitError(err error, stderr *tail) error {
	msg := stderr.String()
	if err == nil {
		err = errors.New("exited")
	}
	if msg == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, msg)
}

// tail keeps the last bytes of a process's stderr for error messages.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 1024 {
		t.buf = t.buf[len(t.buf)-1024:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
