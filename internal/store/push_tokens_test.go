package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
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
	var plain, hash string
	if err := s.db.QueryRowContext(ctx,
		"select push_token, push_token_hash from monitors where id = ?", id).Scan(&plain, &hash); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	wantHash := hex.EncodeToString(sum[:])
	if plain != "" {
		t.Fatalf("push_token stored in plaintext: %q", plain)
	}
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

func TestPushTokenLegacyPlaintextUpgradesOnUse(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	const raw = "legacy-plaintext-secret"
	id, err := s.CreateMonitor(ctx, pushMonitor(raw), 1000)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a pre-hashing row (e.g. restored from an old backup).
	if _, err := s.db.ExecContext(ctx,
		"update monitors set push_token = ?, push_token_hash = '' where id = ?", raw, id); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPush(ctx, raw, 2000); err != nil {
		t.Fatalf("RecordPush legacy plaintext: %v", err)
	}
	var plain, hash string
	if err := s.db.QueryRowContext(ctx,
		"select push_token, push_token_hash from monitors where id = ?", id).Scan(&plain, &hash); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	if plain != "" || hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("after upgrade: plain=%q hash=%q, want cleared plaintext + sha256", plain, hash)
	}
}

func TestPushTokenBackfillOnOpen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uppies.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	const raw = "backfill-me-plaintext-secret"
	id, err := s.CreateMonitor(ctx, pushMonitor(raw), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx,
		"update monitors set push_token = ?, push_token_hash = '' where id = ?", raw, id); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	var plain, hash string
	if err := reopened.db.QueryRowContext(ctx,
		"select push_token, push_token_hash from monitors where id = ?", id).Scan(&plain, &hash); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	if plain != "" || hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("after reopen backfill: plain=%q hash=%q", plain, hash)
	}
	if err := reopened.RecordPush(ctx, raw, 3000); err != nil {
		t.Fatalf("RecordPush after backfill: %v", err)
	}
}
