package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NGhostClub/ghost-streaming-kit/internal/store"
)

func TestTokens(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	secret, err := s.CreateToken(ctx, "twitch-bot", "moderator")
	if err != nil || !strings.HasPrefix(secret, "cs_") {
		t.Fatalf("secret = %q err %v", secret, err)
	}
	if _, err := s.CreateToken(ctx, "twitch-bot", "viewer"); !errors.Is(err, store.ErrTokenExists) {
		t.Fatalf("duplicate name: %v", err)
	}

	tok, ok, err := s.TokenBySecret(ctx, secret)
	if err != nil || !ok || tok.Name != "twitch-bot" || tok.Role != "moderator" {
		t.Fatalf("lookup = %+v ok=%v err=%v", tok, ok, err)
	}
	if _, ok, _ := s.TokenBySecret(ctx, "cs_wrong"); ok {
		t.Fatal("a wrong secret must not match")
	}

	// only the hash is stored: the secret must not appear in the database file
	s.Close()
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), secret) {
		t.Fatal("the secret is stored in clear text")
	}
	s, _ = store.Open(path)
	defer s.Close()

	list, _ := s.ListTokens(ctx)
	if len(list) != 1 || list[0].Name != "twitch-bot" {
		t.Fatalf("list = %+v", list)
	}
	if ok, _ := s.DeleteToken(ctx, "twitch-bot"); !ok {
		t.Fatal("delete reported nothing")
	}
	if _, ok, _ := s.TokenBySecret(ctx, secret); ok {
		t.Fatal("a revoked token still works")
	}
	if ok, _ := s.DeleteToken(ctx, "twitch-bot"); ok {
		t.Fatal("second delete should report false")
	}
}
