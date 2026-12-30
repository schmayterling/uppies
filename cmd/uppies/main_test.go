package main

import (
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uppies/internal/identity"
	"uppies/internal/store"
)

func TestRunStopsWhenMonitorLoadingFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "uppies.db")
	st, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), "alter table monitors rename to unavailable")
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- run("127.0.0.1:0", store.SQLite, path, "", "", false, identity.Config{}, "", "", "", "", "", nil, slog.Default())
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "no such table: monitors") {
			t.Fatalf("expected monitor load error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server stayed up after the monitor engine stopped")
	}
}

func TestResolveVersion(t *testing.T) {
	for _, tc := range []struct {
		name      string
		buildTime string
		module    string
		want      string
	}{
		{"build-time value wins", "v1.2.3", "v1.0.0", "v1.2.3"},
		{"module version", "", "v1.0.0", "v1.0.0"},
		{"devel module version", "", "(devel)", "dev"},
		{"no version at all", "", "", "dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveVersion(tc.buildTime, tc.module); got != tc.want {
				t.Fatalf("resolveVersion(%q, %q) = %q, want %q", tc.buildTime, tc.module, got, tc.want)
			}
		})
	}
}
