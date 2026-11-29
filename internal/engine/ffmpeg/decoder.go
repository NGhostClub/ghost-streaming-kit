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
	go func() {
		defer close(adone)
		defer close(d.audio)
		d.pump(ar, d.audio, func() []byte { return make([]byte, c.Encode.audioUnitBytes()) }, nil, nil)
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
