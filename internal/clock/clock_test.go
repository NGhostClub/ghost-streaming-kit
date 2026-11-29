package clock_test

import (
	"testing"
	"time"

	"github.com/NGhostClub/ghost-streaming-kit/internal/clock"
)

func TestFakeTickerFiresWhenDue(t *testing.T) {
	f := clock.NewFake(time.Time{})
	tk := f.NewTicker(5 * time.Second)
	f.Advance(4 * time.Second)
	select {
	case <-tk.C():
		t.Fatal("ticked early")
	default:
	}
	f.Advance(time.Second)
	select {
	case <-tk.C():
	default:
		t.Fatal("did not tick")
	}
	f.Advance(20 * time.Second) // a long jump fires once, not four times
	<-tk.C()
	select {
	case <-tk.C():
		t.Fatal("ticked twice")
	default:
	}
	tk.Stop()
	f.Advance(10 * time.Second)
	select {
	case <-tk.C():
		t.Fatal("ticked after Stop")
	default:
	}
}
