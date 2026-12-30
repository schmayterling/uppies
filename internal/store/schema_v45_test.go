package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchema45MigrationAddsAuthStepUpState(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uppies.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	setup := strings.Join(migrations[:44], "\n") + `
		pragma user_version = 44;
		insert into users (id, username, password_hash, created_at_ms, email, role, theme, accent_hue)
			values (7, 'fixture-admin', 'fixture', 1, 'old@example.test', 'admin', 'auto', 200);`
	if _, err := old.ExecContext(ctx, setup); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if s.schema != 46 {
		t.Fatalf("schema = %d, want 46 (latest after v45 migration)", s.schema)
	}
	if _, err := os.Stat(path + ".backup-v44"); err != nil {
		t.Fatalf("version 44 backup: %v", err)
	}
	var pendingEmail, pendingHash string
	var pendingExpires int64
	if err := s.db.QueryRowContext(ctx,
		"select pending_email, pending_email_token_hash, pending_email_expires_at_ms from users where id = 7").
		Scan(&pendingEmail, &pendingHash, &pendingExpires); err != nil {
		t.Fatal(err)
	}
	if pendingEmail != "" || pendingHash != "" || pendingExpires != 0 {
		t.Fatalf("pending email defaults = (%q,%q,%d), want empty/zero", pendingEmail, pendingHash, pendingExpires)
	}
	if _, err := s.db.ExecContext(ctx,
		"insert into login_attempts (key_hash, failures, window_start_ms, updated_at_ms) values (?, 3, 1000, 2000)",
		strings.Repeat("a", 64)); err != nil {
		t.Fatalf("insert login_attempts: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		"insert into auth_stepups (token_hash, user_id, expires_at_ms) values (?, 7, 9999999999999)",
		strings.Repeat("b", 64)); err != nil {
		t.Fatalf("insert auth_stepups: %v", err)
	}
	var action string
	if err := s.db.QueryRowContext(ctx,
		"insert into oidc_transactions (state_hash, nonce, verifier, user_id, return_to, expires_at_ms) values (?, 'n', ?, 7, '/admin/profile', 9999999999999) returning action",
		strings.Repeat("c", 64), strings.Repeat("v", 43)).Scan(&action); err != nil {
		t.Fatal(err)
	}
	if action != "link" {
		t.Fatalf("default oidc transaction action = %q, want link", action)
	}
}

func TestBackendSchemaV45FilesPresent(t *testing.T) {
	for _, name := range []string{"v45_postgres.sql", "v45_mariadb.sql", "v45_turso.sql", "v45_tursopg.sql"} {
		data, err := backendSchemas.ReadFile("schema/" + name)
		if err != nil {
			t.Fatalf("backend schema %s: %v", name, err)
		}
		for _, want := range []string{"login_attempts", "auth_stepups", "pending_email", "target_issuer"} {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s does not mention %q", name, want)
			}
		}
	}
	for _, name := range []string{"postgres.sql", "mariadb.sql", "turso.sql"} {
		data, err := backendSchemas.ReadFile("schema/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"login_attempts", "auth_stepups", "pending_email", "target_subject"} {
			if !strings.Contains(string(data), want) {
				t.Errorf("base schema %s does not mention %q (fresh installs jump straight to v45)", name, want)
			}
		}
	}
	if backendSchemaVersion != 46 {
		t.Fatalf("backendSchemaVersion = %d, want 46 (latest)", backendSchemaVersion)
	}
}
