package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"
)

//go:embed schema/*.sql
var backendSchemas embed.FS

const backendSchemaVersion = 46

const schemaTable = `create table if not exists uppies_schema (
	id integer primary key check (id = 1),
	version integer not null
)`

func (s *Store) migrateBackend(ctx context.Context) error {
	if s.Backend() == TursoSQLite {
		var version int
		if err := s.db.QueryRowContext(ctx, "pragma user_version").Scan(&version); err != nil {
			return err
		}
		if version != 0 {
			return errors.New("turso-sqlite requires a separate database file from sqlite")
		}
	}
	if _, err := s.db.ExecContext(ctx, schemaTable); err != nil {
		return err
	}

	initialize := "insert into uppies_schema (id, version) values (1, 0) on conflict (id) do nothing"
	if s.Backend() == MariaDB {
		initialize = "insert into uppies_schema (id, version) values (1, 0) on duplicate key update id = 1"
	}
	if _, err := s.db.ExecContext(ctx, initialize); err != nil {
		return err
	}

	if s.Backend() == MariaDB {
		// MariaDB commits DDL implicitly. Schema statements are idempotent so
		// startup can resume a partially installed schema or upgrade.
		if err := s.applyBackendSchema(ctx, s.db); err != nil {
			return err
		}
	} else if err := s.write(ctx, func(tx *transaction) error {
		return s.applyBackendSchema(ctx, tx.queries)
	}); err != nil {
		return err
	}
	s.schema = backendSchemaVersion
	if s.Backend() == TursoPG {
		return s.verifyTursoPGForeignKeys(ctx)
	}
	return nil
}

func (s *Store) applyBackendSchema(ctx context.Context, q queries) error {
	var version int
	if err := q.QueryRowContext(ctx, "select version from uppies_schema where id = 1").Scan(&version); err != nil {
		return err
	}
	if (version == 27 || version == 28) &&
		backendSchemaHasObject(ctx, q, s.Backend(), "table", "oidc_identities", "") &&
		!backendSchemaHasObject(ctx, q, s.Backend(), "column", "projects", "description") {
		// This branch used versions 27–28 for OIDC and ACL. Rewind to the
		// common schema so upstream migrations 27–38 are not skipped.
		if _, err := q.ExecContext(ctx, "update uppies_schema set version = 26 where id = 1"); err != nil {
			return err
		}
		version = 26
	}
	dialect := map[Backend]string{
		Postgres: "postgres", TursoPG: "postgres",
		MariaDB: "mariadb", TursoSQLite: "turso",
	}[s.Backend()]
	upgradeDialect := dialect
	if s.Backend() == TursoPG {
		upgradeDialect = "tursopg"
	}
	oldVersionedAuthSchema := version >= 39 && version <= 41 &&
		backendSchemaHasObject(ctx, q, s.Backend(), "table", "oidc_identities", "") &&
		!backendSchemaHasContainerMonitor(ctx, q, s.Backend())
	if oldVersionedAuthSchema {
		// Before container monitors, this branch used versions 39–41 for OIDC,
		// account ACL and appearance. Apply the upstream v39 migration first.
		if err := applySchemaFile(ctx, q, "schema/v39_"+upgradeDialect+".sql"); err != nil {
			return err
		}
	}
	for version != backendSchemaVersion {
		var filename string
		target := backendSchemaVersion
		switch {
		case version == 0:
			filename = "schema/" + dialect + ".sql"
		case version >= 22 && version < backendSchemaVersion:
			target = version + 1
			filename = fmt.Sprintf("schema/v%d_%s.sql", target, upgradeDialect)
		default:
			return fmt.Errorf("schema version %d is unsupported for %s by this build (expected %d)", version, s.Backend(), backendSchemaVersion)
		}
		if version > 0 && target == 40 &&
			backendSchemaHasObject(ctx, q, s.Backend(), "table", "oidc_identities", "") {
			if _, err := q.ExecContext(ctx, "update uppies_schema set version = ? where id = 1", target); err != nil {
				return err
			}
			version = target
			continue
		}
		if version > 0 && target == 41 && backendSchemaHasAccountACL(ctx, q, s.Backend()) {
			if _, err := q.ExecContext(ctx, "update uppies_schema set version = ? where id = 1", target); err != nil {
				return err
			}
			version = target
			continue
		}
		if version > 0 && target == 42 && backendSchemaHasUserAppearance(ctx, q, s.Backend()) {
			if _, err := q.ExecContext(ctx, "update uppies_schema set version = ? where id = 1", target); err != nil {
				return err
			}
			version = target
			continue
		}
		// MariaDB may have committed the v46 DROP before the version
		// update. Never mistake a metadata error for an absent column.
		backfill := version == 45
		if backfill && s.Backend() == MariaDB {
			var err error
			backfill, err = mariaDBColumnExists(ctx, q, "monitors", "push_token")
			if err != nil {
				return fmt.Errorf("check legacy push token column: %w", err)
			}
		}
		if backfill {
			if err := backfillPushTokens(ctx, q); err != nil {
				return fmt.Errorf("hash legacy push tokens before schema v46: %w", err)
			}
		}
		if err := applySchemaFile(ctx, q, filename); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, "update uppies_schema set version = ? where id = 1", target); err != nil {
			return err
		}
		version = target
	}
	return nil
}

func backendSchemaHasObject(ctx context.Context, q queries, backend Backend, kind, table, name string) bool {
	var query string
	switch kind {
	case "table":
		switch backend {
		case SQLite, TursoSQLite:
			query = "select exists (select 1 from sqlite_master where type = 'table' and name = ?)"
		case Postgres, TursoPG:
			query = "select exists (select 1 from information_schema.tables where table_schema = current_schema() and table_name = ?)"
		case MariaDB:
			query = "select exists (select 1 from information_schema.tables where table_schema = database() and table_name = ?)"
		default:
			return false
		}
		var exists bool
		return q.QueryRowContext(ctx, query, table).Scan(&exists) == nil && exists
	case "column":
		switch backend {
		case SQLite, TursoSQLite:
			query = "select exists (select 1 from pragma_table_info(?) where name = ?)"
		case Postgres, TursoPG:
			query = "select exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = ? and column_name = ?)"
		case MariaDB:
			exists, err := mariaDBColumnExists(ctx, q, table, name)
			return err == nil && exists
		default:
			return false
		}
		var exists bool
		return q.QueryRowContext(ctx, query, table, name).Scan(&exists) == nil && exists
	default:
		return false
	}
}

func mariaDBColumnExists(ctx context.Context, q queries, table, name string) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `
		select exists (select 1 from information_schema.columns
		where table_schema = database() and table_name = ? and column_name = ?)`,
		table, name).Scan(&exists)
	return exists, err
}

func backendSchemaHasAccountACL(ctx context.Context, q queries, backend Backend) bool {
	return backendSchemaHasObject(ctx, q, backend, "column", "users", "email") &&
		backendSchemaHasObject(ctx, q, backend, "column", "users", "role") &&
		backendSchemaHasObject(ctx, q, backend, "table", "password_resets", "")
}

func backendSchemaHasUserAppearance(ctx context.Context, q queries, backend Backend) bool {
	return backendSchemaHasObject(ctx, q, backend, "column", "users", "theme") &&
		backendSchemaHasObject(ctx, q, backend, "column", "users", "accent_hue")
}

func backendSchemaHasContainerMonitor(ctx context.Context, q queries, backend Backend) bool {
	switch backend {
	case SQLite, TursoSQLite:
		var definition string
		err := q.QueryRowContext(ctx,
			"select sql from sqlite_master where type = 'table' and name = 'monitors'").Scan(&definition)
		return err == nil && strings.Contains(definition, "'container'")
	case Postgres, TursoPG:
		var exists bool
		err := q.QueryRowContext(ctx, `
			select exists (
				select 1
				from information_schema.table_constraints tc
				join information_schema.check_constraints cc
				  on tc.constraint_schema = cc.constraint_schema
				 and tc.constraint_name = cc.constraint_name
				where tc.table_schema = current_schema()
				  and tc.table_name = 'monitors'
				  and tc.constraint_type = 'CHECK'
				  and cc.check_clause like '%container%'
			)`).Scan(&exists)
		return err == nil && exists
	case MariaDB:
		var exists bool
		err := q.QueryRowContext(ctx, `
			select exists (
				select 1
				from information_schema.table_constraints tc
				join information_schema.check_constraints cc
				  on tc.constraint_schema = cc.constraint_schema
				 and tc.constraint_name = cc.constraint_name
				where tc.table_schema = database()
				  and tc.table_name = 'monitors'
				  and tc.constraint_type = 'CHECK'
				  and cc.check_clause like '%container%'
			)`).Scan(&exists)
		return err == nil && exists
	default:
		return false
	}
}

func applySchemaFile(ctx context.Context, q queries, filename string) error {
	body, err := backendSchemas.ReadFile(filename)
	if err != nil {
		return err
	}
	for i, statement := range strings.Split(strings.TrimSpace(string(body)), "\n\n") {
		if _, err := q.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("%s statement %d: %w", filename, i+1, err)
		}
	}
	return nil
}

func (s *Store) verifyTursoPGForeignKeys(ctx context.Context) error {
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Uppies only allocates positive IDs. The write is always rolled back.
	_, err = tx.ExecContext(ctx, "insert into page_monitors (project_id, monitor_id, position) values (0, 0, 0)")
	rollback := tx.Rollback()
	if isForeignKey(err) && rollback == nil {
		return nil
	}
	return errors.Join(errors.New("tursopg must enforce foreign keys; use the Uppies Compose server build"), err, rollback)
}
