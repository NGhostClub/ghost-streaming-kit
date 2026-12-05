package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

// segment is a stretch of the program: one Item, or a short filler of the Slate (black by default) and silence.
// Both writers receive the same segments in the same order, so audio and video stay aligned.
type segment struct {
	item   engine.Item
	filler int // frames, for a filler segment
	dec    *decoder
	err    error // the decoder could not be started

	target   atomic.Int64 // frames each stream must reach; a skip lowers it to the cut
	v, a     atomic.Int64 // frames written so far
	skipped  atomic.Bool
	finished atomic.Int32 // writers that are done with the segment

	// Events must come out in order (ended before the next started) although the two writers
	// run apart: prev is the Item segment before this one, set by the video writer.
	prev      *segment
	started   atomic.Bool
	startedCh chan struct{}
	endedCh   chan struct{}
}

type Engine struct {
	cfg    Config
	events chan engine.Event

	mu      sync.Mutex
	load    *engine.Item // from Load: plays at once, ahead of pending
	pending *engine.Item // from Enqueue: plays when the current Item ends

	segV, segA chan *segment
	playing    atomic.Pointer[segment]
	wake       chan struct{}
	closing    atomic.Bool

	black, silence []byte
	slate          []byte // raw frame shown once the channel has been idle for slateAfter; nil = black
	pool           sync.Pool

	decMu sync.Mutex
	decs  map[*decoder]struct{}

	overlayPath string
	bottomPath  string
	streams     []io.Reader // MPEG-TS of each rendition, read by the Output fan-out
	vout, aout  *os.File
	enc         *exec.Cmd
	encDone     chan struct{}
	encErr      error

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

var _ engine.Engine = (*Engine)(nil)

func New(cfg Config) (*Engine, error) {
	if err := cfg.setDefaults(); err != nil {
		return nil, err
	}
	e := &Engine{
		cfg:     cfg,
		events:  make(chan engine.Event, 32),
		segV:    make(chan *segment, 2),
		segA:    make(chan *segment, 2),
		wake:    make(chan struct{}, 1),
		decs:    map[*decoder]struct{}{},
		encDone: make(chan struct{}),
	}
	fb := cfg.Encode.frameBytes()
	e.pool.New = func() any { return make([]byte, fb) }
	e.black = make([]byte, fb)
	for i := range e.black {
		if i < cfg.Encode.Width*cfg.Encode.Height {
			e.black[i] = 0x10 // luma of black
		} else {
			e.black[i] = 0x80 // neutral chroma
		}
	}
	if cfg.Slate != "" {
		if frame, err := slateFrame(&cfg); err != nil {
			cfg.Logger.Warn("slate image not used, showing black", "path", cfg.Slate, "err", err)
		} else {
			e.slate = frame
		}
	}
	e.silence = make([]byte, cfg.Encode.audioUnitBytes())
	return e, nil
}

// slateAfter is how long nothing must have been playing before the Slate replaces black: the
// gaps between Items (a skip, a cold decoder) stay black and short.
const slateAfter = 2 * time.Second

// fillerFrame is the picture for the idle-th consecutive filler frame.
func (e *Engine) fillerFrame(idle int) []byte {
	if e.slate != nil && idle >= int(slateAfter.Seconds()*float64(e.cfg.Encode.FPS)) {
		return e.slate
	}
	return e.black
}

// slateFrame renders the Slate image into one raw frame of the canonical encode (letterboxed).
func slateFrame(c *Config) ([]byte, error) {
	e := c.Encode
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black,setsar=1,format=yuv420p",
		e.Width, e.Height, e.Width, e.Height)
	args := append(append([]string{}, c.FFmpeg[1:]...), "-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", c.Slate, "-vf", vf, "-frames:v", "1", "-f", "rawvideo", "pipe:1")
	cmd := exec.Command(c.FFmpeg[0], args...)
	cmd.Env = append(os.Environ(), c.Env...)
	var stderr tail
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, stderr.String())
	}
	if len(out) != e.frameBytes() {
		return nil, fmt.Errorf("got %d bytes, want %d", len(out), e.frameBytes())
	}
	return out, nil
}

// Start creates the FIFOs, starts the encoder and begins playing filler until an Item arrives.
func (e *Engine) Start(ctx context.Context) error {
	e.ctx, e.cancel = context.WithCancel(ctx)
	vf, af := filepath.Join(e.cfg.WorkDir, "video.fifo"), filepath.Join(e.cfg.WorkDir, "audio.fifo")
	e.overlayPath = filepath.Join(e.cfg.WorkDir, "overlay.txt")
	e.bottomPath = filepath.Join(e.cfg.WorkDir, "overlay-bottom.txt")
	if err := os.MkdirAll(e.cfg.WorkDir, 0o755); err != nil {
		return err
	}
	for _, p := range []string{vf, af} {
		os.Remove(p)
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			return err
		}
	}
	if err := e.writeOverlay(engine.Overlay{}); err != nil {
		return err
	}

	args := append(append([]string{}, e.cfg.FFmpeg[1:]...), encoderArgs(&e.cfg, vf, af, e.overlayPath, e.bottomPath)...)
	e.enc = exec.Command(e.cfg.FFmpeg[0], args...)
	e.enc.Env = append(os.Environ(), e.cfg.Env...)
	e.enc.Stderr = os.Stderr
	// our own pipes, not StdoutPipe: Wait closes those, and the fan-out may still be reading the tail
	var writers []*os.File
	for i := 0; i <= len(e.cfg.Extra); i++ {
		r, w, err := os.Pipe()
		if err != nil {
			return err
		}
		e.streams = append(e.streams, r)
		writers = append(writers, w)
	}
	e.enc.Stdout = writers[0]
	e.enc.ExtraFiles = writers[1:] // descriptors 3 and up
	err := e.enc.Start()
	for _, w := range writers {
		w.Close()
	}
	if err != nil {
		return err
	}
	// O_RDWR: a write-only open would block until the encoder opens the FIFO, and the encoder
	// probes its first input before it opens the second.
	if e.vout, err = openFIFO(vf); err != nil {
		return err
	}
	if e.aout, err = openFIFO(af); err != nil {
		return err
	}
	go func() {
		e.encErr = e.enc.Wait()
		close(e.encDone)
		if !e.closing.Load() {
			e.cfg.Logger.Error("encoder exited", "err", e.encErr)
			e.cancel() // writers fail on the closed FIFOs below
			e.vout.Close()
			e.aout.Close()
		}
	}()

	e.wg.Add(3)
	go e.sequence()
	go e.writeVideo()
	go e.writeAudio()
	return nil
}

// openFIFO opens a FIFO read-write and non-blocking, so Go's poller manages it and Close can
// interrupt a Write stuck on a full FIFO (a blocking descriptor would not be interrupted).
// O_CLOEXEC matters: without it every process started later (an Output's ffmpeg lives for hours)
// inherits the write end, and the encoder never sees EOF while one of them is alive.
func openFIFO(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// Streams returns the MPEG-TS of each rendition (the canonical one first); valid after Start.
// They end when the encoder exits.
func (e *Engine) Streams() []io.Reader { return e.streams }

// Wait blocks until the encoder has exited and returns its error (nil after a clean Close).
func (e *Engine) Wait() error {
	<-e.encDone
	return e.encErr
}

// Close stops playback, lets the encoder finish its Outputs cleanly and waits for it.
func (e *Engine) Close() error {
	e.closing.Store(true)
	e.cancel()
	e.decMu.Lock()
	for d := range e.decs {
		d.kill()
	}
	e.decMu.Unlock()
	// Writers normally drain at once. One can be stuck on a FIFO the encoder no longer reads
	// (the encoder stops reading audio when video ends first), so close the FIFOs to free it;
	// that is also the EOF the encoder needs to finish its Outputs.
	drained := make(chan struct{})
	go func() { e.wg.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(time.Second):
	}
	e.vout.Close()
	e.aout.Close()
	<-drained
	select {
	case <-e.encDone:
	case <-time.After(10 * time.Second):
		e.enc.Process.Kill()
		<-e.encDone
	}
	return nil
}

func (e *Engine) Events() <-chan engine.Event { return e.events }

func (e *Engine) emit(ev engine.Event) {
	select {
	case e.events <- ev:
	case <-e.ctx.Done():
	}
}

func (e *Engine) wakeUp() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) Enqueue(_ context.Context, it engine.Item) error {
	e.mu.Lock()
	e.pending = &it
	e.mu.Unlock()
	e.wakeUp()
	return nil
}

func (e *Engine) Load(ctx context.Context, it engine.Item) error {
	e.mu.Lock()
	e.load = &it
	e.mu.Unlock()
	return e.Skip(ctx)
}

// Skip cuts the current Item at the current position; both streams are padded to the same cut.
func (e *Engine) Skip(context.Context) error {
	seg := e.playing.Load()
	if seg == nil || seg.dec == nil || seg.skipped.Load() {
		return nil
	}
	seg.target.Store(max(seg.v.Load(), seg.a.Load()))
	seg.skipped.Store(true)
	seg.dec.kill()
	e.wakeUp()
	return nil
}

func (e *Engine) SetOverlay(_ context.Context, o engine.Overlay) error { return e.writeOverlay(o) }

// writeOverlay replaces the text files atomically so drawtext never reads a partial file.
func (e *Engine) writeOverlay(o engine.Overlay) error {
	for _, f := range []struct{ path, text string }{{e.overlayPath, o.Text}, {e.bottomPath, o.Bottom}} {
		tmp := f.path + ".tmp"
		if err := os.WriteFile(tmp, []byte(f.text), 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, f.path); err != nil {
			return err
		}
	}
	return nil
}

// EncoderPID is the process id of the running encoder, 0 when there is none.
func (e *Engine) EncoderPID() int {
	if e.enc == nil || e.enc.Process == nil {
		return 0
	}
	return e.enc.Process.Pid
}

func (e *Engine) Status() engine.Status {
	seg := e.playing.Load()
	if seg == nil || seg.dec == nil {
		return engine.Status{}
	}
	it := seg.item
	return engine.Status{Current: &it, Position: it.Offset + time.Duration(seg.v.Load())*time.Second/time.Duration(e.cfg.Encode.FPS)}
}

func (e *Engine) takePending() (engine.Item, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, slot := range []**engine.Item{&e.load, &e.pending} {
		if *slot != nil {
			it := **slot
			*slot = nil
			return it, true
		}
	}
	return engine.Item{}, false
}

// sequence decides the program: the next Item is committed (and its decoder started) only when
// the current one is Prewarm from its end, so Enqueue can still replace it until then.
func (e *Engine) sequence() {
	defer e.wg.Done()
	defer close(e.segV)
	defer close(e.segA)
	var prev *segment
	for {
		if !e.waitCommit(prev) {
			return
		}
		var seg *segment
		if it, ok := e.takePending(); ok {
			seg = e.itemSegment(it)
		} else {
			seg = &segment{filler: e.cfg.FillerUnits}
		}
		for _, ch := range []chan *segment{e.segV, e.segA} {
			select {
			case ch <- seg:
			case <-e.ctx.Done():
				return
			}
		}
		prev = seg
	}
}

func (e *Engine) waitCommit(prev *segment) bool {
	if prev == nil || prev.filler > 0 {
		return e.ctx.Err() == nil // filler: the channel back-pressure paces the loop
	}
	warm := e.cfg.units(e.cfg.Prewarm)
	t := time.NewTicker(25 * time.Millisecond)
	defer t.Stop()
	for {
		if prev.skipped.Load() || prev.finished.Load() >= 2 || prev.v.Load() >= prev.target.Load()-warm {
			return e.ctx.Err() == nil
		}
		select {
		case <-e.ctx.Done():
			return false
		case <-t.C:
		case <-e.wake:
		}
	}
}

func (e *Engine) itemSegment(it engine.Item) *segment {
	seg := &segment{item: it, startedCh: make(chan struct{}), endedCh: make(chan struct{})}
	n := e.cfg.units(it.Duration - it.Offset)
	seg.target.Store(n)
	if n <= 0 {
		seg.err = fmt.Errorf("item %q has no playable duration", it.ID)
		return seg
	}
	d, err := startDecoder(&e.cfg, &e.pool, it, n)
	if err != nil {
		seg.err = err
		return seg
	}
	seg.dec = d
	e.decMu.Lock()
	e.decs[d] = struct{}{}
	e.decMu.Unlock()
	if e.closing.Load() {
		d.kill() // Close may have gone through the registry before this decoder was added
	}
	return seg
}

func (e *Engine) release(seg *segment) {
	if seg.dec == nil {
		return
	}
	e.decMu.Lock()
	delete(e.decs, seg.dec)
	e.decMu.Unlock()
}

// done marks one writer finished with seg; the second one reports how the Item ended.
func (e *Engine) done(seg *segment, failed bool) {
	if seg.finished.Add(1) != 2 {
		return
	}
	e.release(seg)
	go e.finish(seg, failed)
}

// await waits for ch, giving up when the engine stops.
func (e *Engine) await(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-e.ctx.Done():
		return false
	}
}

// finish emits the terminal event after this Item's started event and the previous Item's end.
func (e *Engine) finish(seg *segment, failed bool) {
	if seg.started.Load() && !e.await(seg.startedCh) {
		return
	}
	if seg.prev != nil && !e.await(seg.prev.endedCh) {
		return
	}
	ev := engine.Event{Kind: engine.ItemEnded, Item: seg.item}
	if failed {
		ev.Kind = engine.ItemFailed
		ev.Err = seg.err
		if ev.Err == nil && seg.dec != nil {
			<-seg.dec.exited
			ev.Err = seg.dec.err
		}
		if ev.Err == nil {
			ev.Err = errors.New("decoder produced no frames")
		}
	}
	e.emit(ev)
	close(seg.endedCh)
}

func (e *Engine) startedEvent(seg *segment) {
	if seg.prev != nil && !e.await(seg.prev.endedCh) {
		return
	}
	e.emit(engine.Event{Kind: engine.ItemStarted, Item: seg.item})
	close(seg.startedCh)
}

func (e *Engine) writeVideo() {
	defer e.wg.Done()
	w := e.vout
	var lastItem *segment
	idle := 0 // consecutive filler frames
	for seg := range e.segV {
		e.playing.Store(seg)
		if seg.filler > 0 {
			for i := 0; i < seg.filler; i++ {
				if _, err := w.Write(e.fillerFrame(idle)); err != nil {
					return
				}
				idle++
			}
			continue
		}
		idle = 0
		seg.prev, lastItem = lastItem, seg
		if seg.dec == nil {
			e.done(seg, true)
			continue
		}
		started := false
		for fr := range seg.dec.video {
			if seg.skipped.Load() || e.closing.Load() {
				e.pool.Put(fr)
				continue
			}
			if !started {
				started = true
				seg.started.Store(true)
				go e.startedEvent(seg)
			}
			_, err := w.Write(fr)
			e.pool.Put(fr)
			if err != nil {
				return
			}
			seg.v.Add(1)
		}
		failed := seg.dec.frames.Load() == 0 && !seg.skipped.Load()
		if !failed {
			for seg.v.Load() < seg.target.Load() && !e.closing.Load() {
				if _, err := w.Write(e.black); err != nil {
					return
				}
				seg.v.Add(1)
			}
		}
		e.done(seg, failed)
	}
}

func (e *Engine) writeAudio() {
	defer e.wg.Done()
	w := e.aout
	for seg := range e.segA {
		if seg.filler > 0 {
			for i := 0; i < seg.filler; i++ {
				if _, err := w.Write(e.silence); err != nil {
					return
				}
			}
			continue
		}
		if seg.dec == nil {
			e.done(seg, true)
			continue
		}
		for au := range seg.dec.audio {
			if seg.skipped.Load() || e.closing.Load() {
				continue
			}
			if _, err := w.Write(au); err != nil {
				return
			}
			seg.a.Add(1)
		}
		<-seg.dec.vdone // frames is final only once the video reader is done
		failed := seg.dec.frames.Load() == 0 && !seg.skipped.Load()
		if !failed {
			for seg.a.Load() < seg.target.Load() && !e.closing.Load() {
				if _, err := w.Write(e.silence); err != nil {
					return
				}
				seg.a.Add(1)
			}
		}
		e.done(seg, failed)
	}
}
