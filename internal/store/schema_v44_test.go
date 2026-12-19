package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchema44MigrationAddsAuthLifecycleColumns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uppies.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := old.Close(); err != nil {
			t.Error(err)
		}
	}()
	const created = int64(1_700_000_000_000)
	const expires = created + 2592000000 // created + 30 days, as startSession mints
	setup := strings.Join(migrations[:43], "\n") + `
		pragma user_version = 43;
		insert into users (id, username, password_hash, created_at_ms, email, role, theme, accent_hue)
			values (7, 'fixture-admin', 'fixture', 1, '', 'admin', 'auto', 200);
		insert into sessions (token_hash, user_id, expires_at_ms) values ('v43-session', 7, ` +
		"1702592000000" + `);
		insert into api_tokens (id, user_id, name, token_hash, created_at_ms, expires_at_ms)
			values (3, 7, 'ci', '` + strings.Repeat("a", 64) + `', 1000, 2000);`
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
	if s.schema != 45 {
		t.Fatalf("schema = %d, want 45 (latest after v44 migration)", s.schema)
	}
	if _, err := os.Stat(path + ".backup-v43"); err != nil {
		t.Fatalf("version 43 backup: %v", err)
	}
	if id, err := s.SessionUser(ctx, "v43-session", created+1000); id != 7 || err != nil {
		t.Fatalf("pre-v44 session after migration: user=%d err=%v, want 7", id, err)
	}
	var createdMs, lastSeenMs int64
	if err := s.db.QueryRowContext(ctx,
		"select created_at_ms, last_seen_at_ms from sessions where token_hash = 'v43-session'").Scan(&createdMs, &lastSeenMs); err != nil {
		t.Fatal(err)
	}
	// SessionUser above establishes the idle baseline on the sentinel row.
	if createdMs != created || lastSeenMs != created+1000 {
		t.Fatalf("backfilled session = created_at_ms %d last_seen_at_ms %d, want %d and %d (baseline set on first use)", createdMs, lastSeenMs, created, created+1000)
	}
	var lastUsed sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "select last_used_at_ms from api_tokens where id = 3").Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	if lastUsed.Valid {
		t.Fatalf("last_used_at_ms = %d, want NULL (never used)", lastUsed.Int64)
	}
	var pendingSecret, secret string
	var enrolledAt, lastStep int64
	if err := s.db.QueryRowContext(ctx,
		`select totp_pending_secret_enc, totp_secret_enc, totp_enrolled_at_ms, totp_last_used_step
		 from users where id = 7`).Scan(&pendingSecret, &secret, &enrolledAt, &lastStep); err != nil {
		t.Fatal(err)
	}
	if pendingSecret != "" || secret != "" || enrolledAt != 0 || lastStep != 0 {
		t.Fatalf("MFA defaults = (%q,%q,%d,%d), want empty/zero", pendingSecret, secret, enrolledAt, lastStep)
	}
	if _, err := s.db.ExecContext(ctx,
		"insert into mfa_pending_logins (token_hash, user_id, expires_at_ms, attempts) values (?, 7, 9999999999999, 0)",
		strings.Repeat("b", 64)); err != nil {
		t.Fatalf("insert pending MFA login: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		"insert into mfa_recovery_codes (code_hash, user_id, created_at_ms, used_at_ms) values (?, 7, 1000, null)",
		strings.Repeat("c", 64)); err != nil {
		t.Fatalf("insert recovery code: %v", err)
	}
	var pushHash string
	if err := s.db.QueryRowContext(ctx, "select push_token_hash from monitors limit 1").Scan(&pushHash); err != nil {
		// No monitors yet is fine; the column just has to exist for inserts.
		if !strings.Contains(err.Error(), "no rows") {
			t.Fatal(err)
		}
	}
}

func TestBackendSchemaV44FilesPresent(t *testing.T) {
	for _, name := range []string{"v44_postgres.sql", "v44_mariadb.sql", "v44_turso.sql", "v44_tursopg.sql"} {
		data, err := backendSchemas.ReadFile("schema/" + name)
		if err != nil {
			t.Fatalf("backend schema %s: %v", name, err)
		}
		for _, want := range []string{"last_seen_at_ms", "last_used_at_ms", "push_token_hash", "totp_secret_enc", "mfa_pending_logins", "mfa_recovery_codes"} {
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
		for _, want := range []string{"last_seen_at_ms", "last_used_at_ms", "push_token_hash", "totp_secret_enc", "mfa_pending_logins"} {
			if !strings.Contains(string(data), want) {
				t.Errorf("base schema %s does not mention %q (fresh installs jump straight to v44)", name, want)
			}
		}
	}
	if backendSchemaVersion != 45 {
		t.Fatalf("backendSchemaVersion = %d, want 45 (latest)", backendSchemaVersion)
	}
}
