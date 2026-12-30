package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchema46DropsPlaintextPushTokenAfterBackfill(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uppies.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// A v45 database with a legacy plaintext push token (as a restored
	// pre-v44 backup would carry into the upgrade).
	setup := strings.Join(migrations[:45], "\n") + `
		pragma user_version = 45;
		insert into monitors (name, kind, target, interval_s, timeout_ms, retries,
			retry_interval_s, recovery_checks, status_since_ms, created_at_ms, push_token)
			values ('job', 'push', 'push', 3600, 10000, 0, 60, 1, 1000, 1000, 'legacy-secret-1234567890');`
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
		t.Fatalf("schema = %d, want 46", s.schema)
	}
	// The plaintext column is gone and the hash survived the drop.
	var hash string
	if err := s.db.QueryRowContext(ctx, "select push_token_hash from monitors where name = 'job'").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("legacy-secret-1234567890"))
	if hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("push_token_hash after upgrade = %q, want sha256 of legacy token", hash)
	}
	var plainCount int
	if err := s.db.QueryRowContext(ctx,
		"select count(*) from pragma_table_info('monitors') where name = 'push_token'").Scan(&plainCount); err != nil {
		t.Fatal(err)
	}
	if plainCount != 0 {
		t.Fatal("push_token column still exists after v46")
	}
	// The original URL credential still works.
	if err := s.RecordPush(ctx, "legacy-secret-1234567890", 5000); err != nil {
		t.Fatalf("RecordPush with pre-drop credential: %v", err)
	}
}

func TestBackendSchemaV46FilesPresent(t *testing.T) {
	for _, name := range []string{"v46_postgres.sql", "v46_mariadb.sql", "v46_turso.sql", "v46_tursopg.sql"} {
		data, err := backendSchemas.ReadFile("schema/" + name)
		if err != nil {
			t.Fatalf("backend schema %s: %v", name, err)
		}
		if !strings.Contains(string(data), "drop column") || !strings.Contains(string(data), "push_token") {
			t.Errorf("%s does not drop the push_token column:\n%s", name, data)
		}
	}
	for _, name := range []string{"postgres.sql", "mariadb.sql", "turso.sql"} {
		data, err := backendSchemas.ReadFile("schema/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "push_token text") || strings.Contains(string(data), "push_token longtext") {
			t.Errorf("base schema %s still defines the plaintext push_token column", name)
		}
	}
	if backendSchemaVersion != 46 {
		t.Fatalf("backendSchemaVersion = %d, want 46", backendSchemaVersion)
	}
}
