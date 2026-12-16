package migrate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"origin/migrations"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

const testDSN = "ORIGIN_MIGRATE_TEST_DSN"

func TestInvalidSchema(t *testing.T) {
	for _, schema := range []string{"", "$user", "bad\x00name", strings.Repeat("x", 64)} {
		require.ErrorContains(t, Apply("unused", schema), "invalid PostgreSQL schema name")
	}
}

func TestEmbeddedMigrations(t *testing.T) {
	// sqlc reads files lexically, while golang-migrate orders numeric versions
	// and silently skips names it cannot parse.
	files, err := filepath.Glob("../../migrations/*.sql")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	src, err := iofs.New(migrations.FS, ".")
	require.NoError(t, err)
	defer src.Close()
	var previous uint
	for _, file := range files {
		name := filepath.Base(file)
		m, err := source.Parse(name)
		require.NoError(t, err, name)
		require.Equal(t, source.Up, m.Direction)
		require.Greater(t, m.Version, previous, name)
		previous = m.Version
		r, _, err := src.ReadUp(m.Version)
		require.NoError(t, err, name)
		require.NoError(t, r.Close())
	}
}

func migrationDatabase(t *testing.T) (string, string, *pgx.Conn) {
	t.Helper()
	dsn := os.Getenv(testDSN)
	if dsn == "" {
		t.Skipf("set %s to a disposable PostgreSQL database", testDSN)
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	schema := fmt.Sprintf(`Migration "test", %d`, time.Now().UnixNano())
	quoted := pgx.Identifier{schema}.Sanitize()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		defer conn.Close(ctx)
		_, err := conn.Exec(ctx, "DROP SCHEMA IF EXISTS "+quoted+" CASCADE")
		require.NoError(t, err)
	})
	_, err = conn.Exec(t.Context(), "SET search_path TO "+quoted)
	require.NoError(t, err)
	return dsn, schema, conn
}

func TestPostgresConcurrentInstallAndRestart(t *testing.T) {
	dsn, schema, conn := migrationDatabase(t)
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- Apply(dsn, schema) }()
	}
	err1, err2 := <-results, <-results
	require.NoError(t, err1)
	require.NoError(t, err2)
	version, dirty, err := Version(dsn, schema)
	require.NoError(t, err)
	require.False(t, dirty)
	entries, err := migrations.FS.ReadDir(".")
	require.NoError(t, err)
	latest, err := source.Parse(entries[len(entries)-1].Name())
	require.NoError(t, err)
	require.Equal(t, latest.Version, version)

	ctx := t.Context()
	var before, after string
	require.NoError(t, conn.QueryRow(ctx, "SELECT xmin::text FROM schema_migrations").Scan(&before))
	_, err = conn.Exec(ctx, "INSERT INTO global_var (name, value_long) VALUES ('world', 42)")
	require.NoError(t, err)
	require.NoError(t, Apply(dsn, schema))
	require.NoError(t, conn.QueryRow(ctx, "SELECT xmin::text FROM schema_migrations").Scan(&after))
	require.Equal(t, before, after, "a restart must not rewrite the migration version")
	var saved int
	require.NoError(t, conn.QueryRow(ctx, "SELECT value_long FROM global_var WHERE name='world'").Scan(&saved))
	require.Equal(t, 42, saved)
}

func TestPostgresFailedMigrationStaysDirty(t *testing.T) {
	dsn, schema, conn := migrationDatabase(t)
	_, err := conn.Exec(t.Context(), "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()+"; CREATE TABLE character (id bigint)")
	require.NoError(t, err)
	require.Error(t, Apply(dsn, schema))
	var rolledBack bool
	require.NoError(t, conn.QueryRow(t.Context(), "SELECT to_regclass('account') IS NULL").Scan(&rolledBack))
	require.True(t, rolledBack, "the failed initial migration must roll back earlier DDL")
	version, dirty, err := Version(dsn, schema)
	require.NoError(t, err)
	require.Equal(t, uint(1), version)
	require.True(t, dirty)
	var dirtyErr migrate.ErrDirty
	require.ErrorAs(t, Apply(dsn, schema), &dirtyErr)
	require.Equal(t, 1, dirtyErr.Version)
}
