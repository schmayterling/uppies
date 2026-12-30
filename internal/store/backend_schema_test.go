package store

import (
	"context"
	"database/sql"
	"testing"
)

func TestBackendSchemaMetadataChecksAreSafeForOlderSchemas(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.ExecContext(ctx, "create table users (id integer primary key)"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := queries{runner: tx, backend: SQLite}
	if backendSchemaHasAccountACL(ctx, q, SQLite) {
		t.Fatal("an older schema was detected as having account ACL fields")
	}
	var one int
	if err := tx.QueryRowContext(ctx, "select 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("metadata check left the transaction unusable: value=%d err=%v", one, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
}
