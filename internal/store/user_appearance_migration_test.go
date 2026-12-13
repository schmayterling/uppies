package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserAppearanceMigrationSeedsPreviousInstanceSettings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uppies.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := strings.Join(migrations[:40], "\n") + "\npragma user_version = 40;"
	if _, err := db.ExecContext(ctx, legacySchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		insert into users (id, username, email, role, password_hash, created_at_ms)
		values (1, 'admin', '', 'admin', 'hash', 1);
		insert into instance_settings (key, value) values ('theme', 'dark');
		insert into instance_settings (key, value) values ('accent_hue', '25');
	`); err != nil {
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
	user, err := s.UserByID(ctx, 1)
	if err != nil || user.Theme != "dark" || user.AccentHue != 25 {
		t.Fatalf("migrated user appearance = %+v, err=%v; want prior install theme dark and hue 25", user, err)
	}
}
