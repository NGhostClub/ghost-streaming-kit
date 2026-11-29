package store_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

type value struct {
	Name  string
	Items []string
}

func TestPutGetOverwriteAndMissing(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var got value
	if ok, err := s.Get(ctx, "k", &got); ok || err != nil {
		t.Fatalf("missing key: ok=%v err=%v", ok, err)
	}
	if err := s.Put(ctx, "k", value{"a", []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "k", value{"b", []string{"y", "z"}}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = store.Open(path) // the value survives a reopen, as it must across a crash
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ok, err := s.Get(ctx, "k", &got); !ok || err != nil {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if want := (value{"b", []string{"y", "z"}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
