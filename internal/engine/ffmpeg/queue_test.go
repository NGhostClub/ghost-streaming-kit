package ffmpeg

import (
	"testing"
	"time"
)

func TestQueuePushNeverBlocksAndKeepsOrder(t *testing.T) {
	q := newQueue()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100000; i++ { // nobody is popping
			q.push([]byte{byte(i)})
		}
		q.close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("push blocked without a consumer")
	}
	stop := make(chan struct{})
	for i := 0; i < 100000; i++ {
		b, ok := q.pop(stop)
		if !ok || b[0] != byte(i) {
			t.Fatalf("pop %d = %v, %v", i, b, ok)
		}
	}
	if _, ok := q.pop(stop); ok {
		t.Fatal("closed and drained queue still returned a unit")
	}
}

func TestQueuePopStopsOnStop(t *testing.T) {
	q := newQueue()
	stop := make(chan struct{})
	res := make(chan bool)
	go func() { _, ok := q.pop(stop); res <- ok }()
	close(stop)
	select {
	case ok := <-res:
		if ok {
			t.Fatal("pop returned a unit after stop")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pop ignored stop")
	}
}
