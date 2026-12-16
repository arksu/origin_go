// Package migrate applies embedded PostgreSQL migrations at game server startup.
package migrate

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"origin/migrations"

	"github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Apply runs only pending up migrations. A dirty version requires manual repair.
func Apply(dsn, schema string) error {
	m, err := open(dsn, schema)
	if err != nil {
		return err
	}
	defer m.Close()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// Version returns the applied version and dirty flag for the configured schema.
func Version(dsn, schema string) (uint, bool, error) {
	m, err := open(dsn, schema)
	if err != nil {
		return 0, false, err
	}
	defer m.Close()
	return m.Version()
}

func open(dsn, schema string) (*migrate.Migrate, error) {
	// PostgreSQL expands $user even in a quoted search_path and truncates
	// identifiers past 63 bytes. Neither can safely identify a single schema.
	if schema == "" || schema == "$user" || strings.ContainsRune(schema, 0) || len(schema) > 63 {
		return nil, errors.New("invalid PostgreSQL schema name")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse migration DSN: %w", err)
	}
	src, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("open embedded migrations: %w", err)
	}

	// WithInstance reuses the preflight connection and accepts both PostgreSQL
	// URL schemes without rewriting the DSN or discarding connection options.
	cfg.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize()
	db := stdlib.OpenDB(*cfg)
	if err := ensureSchema(db, schema); err != nil {
		db.Close()
		return nil, err
	}
	driver, err := migratepgx.WithInstance(db, &migratepgx.Config{SchemaName: schema})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize migration driver: %w", err)
	}
	return migrate.NewWithInstance("iofs", src, "pgx5", driver)
}

func ensureSchema(db *sql.DB, schema string) error {
	// Existing installations may have schema ownership without CREATE on the database.
	const check = "SELECT current_schema()::text IS NOT DISTINCT FROM $1"
	var selected bool
	if err := db.QueryRow(check, schema).Scan(&selected); err != nil {
		return fmt.Errorf("check schema: %w", err)
	}
	if selected {
		return nil
	}

	// Concurrent first starts can race even with IF NOT EXISTS. Recheck that
	// unqualified SQL will use the same schema as the driver's version table.
	_, createErr := db.Exec("CREATE SCHEMA IF NOT EXISTS " + pgx.Identifier{schema}.Sanitize())
	if err := db.QueryRow(check, schema).Scan(&selected); err != nil {
		return fmt.Errorf("check created schema: %w", errors.Join(createErr, err))
	}
	if !selected {
		if createErr != nil {
			return fmt.Errorf("create schema %q: %w", schema, createErr)
		}
		return fmt.Errorf("schema %q is not accessible on the search path", schema)
	}
	return nil
}
