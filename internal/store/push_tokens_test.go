package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

func pushMonitor(token string) Monitor {
	m := newMonitor()
	m.Kind = "push"
	m.Target = "push"
	m.PushToken = token
	return m
}

func TestPushTokenHashedAtRest(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	const raw = "raw-push-secret-0123456789"
	id, err := s.CreateMonitor(ctx, pushMonitor(raw), 1000)
	if err != nil {
		t.Fatal(err)
	}
	var hash string
	if err := s.db.QueryRowContext(ctx,
		"select push_token_hash from monitors where id = ?", id).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	wantHash := hex.EncodeToString(sum[:])
	if hash != wantHash {
		t.Fatalf("push_token_hash = %q, want sha256(raw) %q", hash, wantHash)
	}
	// Loaded monitors expose the hash, never the plaintext.
	loaded, err := s.Monitor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PushToken != "" || loaded.PushTokenHash != wantHash {
		t.Fatalf("loaded monitor token fields = (%q, %q), want empty plaintext + hash", loaded.PushToken, loaded.PushTokenHash)
	}
	if err := s.RecordPush(ctx, raw, 2000); err != nil {
		t.Fatalf("RecordPush with raw token: %v", err)
	}
	if err := s.RecordPush(ctx, "not-the-token", 2000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RecordPush wrong token: err=%v, want ErrNotFound", err)
	}
	if err := s.RecordPush(ctx, "", 2000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RecordPush empty token: err=%v, want ErrNotFound", err)
	}
}
