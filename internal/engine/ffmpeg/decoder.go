package ffmpeg

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/NGhostClub/ghost-streaming-kit/internal/engine"
)

// decoder is one ffmpeg process turning an Item into raw frames and audio units. Frames and
// units are queued in bounded channels; a full channel blocks the process (back-pressure),
// which is what parks a warmed-up decoder.
type decoder struct {
	cmd    *exec.Cmd
	video  chan []byte // one frame each; return to the pool after use
	audio  chan []byte // one frame's worth of audio each
	frames atomic.Int64
	stderr tail

	stop   chan struct{}
	once   sync.Once
	vdone  chan struct{} // video reader finished
	exited chan struct{} // process reaped; err is set
	err    error
}

type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2048 {
		t.buf = t.buf[len(t.buf)-2048:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

func startDecoder(c *Config, pool *sync.Pool, it engine.Item, n int64) (*decoder, error) {
	ar, aw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	args := append(append([]string{}, c.FFmpeg[1:]...), decoderArgs(c, it, n, 3)...)
	d := &decoder{
		cmd:    exec.Command(c.FFmpeg[0], args...),
		video:  make(chan []byte, max(int(c.Buffer.Seconds()*float64(c.Encode.FPS)), 1)),
		audio:  make(chan []byte, max(int(c.Buffer.Seconds()*float64(c.Encode.FPS)), 1)),
		stop:   make(chan struct{}),
		vdone:  make(chan struct{}),
		exited: make(chan struct{}),
	}
	d.cmd.Env = append(os.Environ(), c.Env...)
	d.cmd.ExtraFiles = []*os.File{aw} // file descriptor 3 in the child
	d.cmd.Stderr = &d.stderr
	stdout, err := d.cmd.StdoutPipe()
	if err != nil {
		ar.Close()
		aw.Close()
		return nil, err
	}
	if err := d.cmd.Start(); err != nil {
		ar.Close()
		aw.Close()
		return nil, err
	}
	aw.Close()

	adone := make(chan struct{})
	// Audio goes through an unbounded queue: when the video track is shorter than the audio, ffmpeg
	// pads the tail and only closes the video pipe after the audio is read, while the encoder waits
	// for that video. A bounded audio channel there is a deadlock.
	q := newQueue()
	go func() {
		defer q.close()
		unit := c.Encode.audioUnitBytes()
		for {
			buf := make([]byte, unit)
			if _, err := io.ReadFull(ar, buf); err != nil {
				return
			}
			q.push(buf)
		}
	}()
	go func() {
		defer close(adone)
		defer close(d.audio)
		for {
			buf, ok := q.pop(d.stop)
			if !ok {
				return
			}
			select {
			case d.audio <- buf:
			case <-d.stop:
				return
			}
		}
	}()
	go func() {
		defer close(d.vdone)
		defer close(d.video)
		d.pump(stdout, d.video, func() []byte { return pool.Get().([]byte) }, pool, &d.frames)
	}()
	go func() {
		<-d.vdone
		<-adone
		ar.Close()
		if err := d.cmd.Wait(); err != nil && d.frames.Load() == 0 {
			d.err = fmt.Errorf("%w: %s", err, d.stderr.String())
		}
		close(d.exited)
	}()
	return d, nil
}

// queue is an unbounded FIFO of audio units; push never blocks.
type queue struct {
	mu     sync.Mutex
	wake   chan struct{}
	items  [][]byte
	closed bool
}

func newQueue() *queue { return &queue{wake: make(chan struct{}, 1)} }

func (q *queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *queue) push(b []byte) {
	q.mu.Lock()
	q.items = append(q.items, b)
	q.mu.Unlock()
	q.signal()
}

func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.signal()
}

// pop waits for the next unit; false once the queue is closed and drained, or stop is closed.
func (q *queue) pop(stop <-chan struct{}) ([]byte, bool) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			b := q.items[0]
			q.items[0] = nil
			q.items = q.items[1:]
			q.mu.Unlock()
			return b, true
		}
		closed := q.closed
		q.mu.Unlock()
		if closed {
			return nil, false
		}
		select {
		case <-q.wake:
		case <-stop:
			return nil, false
		}
	}
}

// pump reads whole units from r into out until EOF or stop.
func (d *decoder) pump(r io.Reader, out chan<- []byte, get func() []byte, pool *sync.Pool, count *atomic.Int64) {
	for {
		buf := get()
		if _, err := io.ReadFull(r, buf); err != nil {
			if pool != nil {
				pool.Put(buf)
			}
			return
		}
		if count != nil {
			count.Add(1)
		}
		select {
		case out <- buf:
		case <-d.stop:
			if pool != nil {
				pool.Put(buf)
			}
			return
		}
	}
}

// kill stops the process; the readers see EOF and close the channels.
func (d *decoder) kill() {
	d.once.Do(func() {
		close(d.stop)
		d.cmd.Process.Kill()
	})
}
