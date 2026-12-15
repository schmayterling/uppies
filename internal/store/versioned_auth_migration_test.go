package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPreContainerAuthSchemasUpgradeWithoutLosingTheirVersionedFeatures(t *testing.T) {
	ctx := context.Background()
	for version := 39; version <= 41; version++ {
		t.Run(fmt.Sprintf("from-v%d", version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "uppies.db")
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, strings.Join(migrations[:38], "\n")); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `
				insert into users (id, username, password_hash, created_at_ms)
				values (1, 'admin', 'hash', 1)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, migrations[39]); err != nil {
				t.Fatal(err)
			}
			if version >= 40 {
				if _, err := db.ExecContext(ctx, migrations[40]); err != nil {
					t.Fatal(err)
				}
			}
			if version >= 41 {
				if _, err := db.ExecContext(ctx, migrations[41]); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.ExecContext(ctx, "pragma user_version = "+strconv.Itoa(version)); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			s, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			if !sqliteHasContainerMonitors(ctx, s.db) {
				t.Fatal("the container-monitor kind check was not added")
			}
			account, err := s.UserByID(ctx, 1)
			if err != nil || account.Role != RoleAdmin || account.Theme != "auto" || account.AccentHue != 200 {
				t.Fatalf("migrated account = %+v, err=%v", account, err)
			}
		})
	}
}
