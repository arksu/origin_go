package migrate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"origin/internal/persistence/testutil"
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
	// iofs silently skips malformed filenames. Check every SQL file except the
	// sqlc snapshot, including files that would miss the go:embed pattern.
	files, err := filepath.Glob("../../migrations/*.sql")
	require.NoError(t, err)
	src, err := iofs.New(migrations.FS, ".")
	require.NoError(t, err)
	defer src.Close()
	for _, file := range files {
		name := filepath.Base(file)
		if name == "schema.sql" {
			continue
		}
		m, err := source.Parse(name)
		require.NoError(t, err, name)
		require.Equal(t, source.Up, m.Direction)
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
	require.GreaterOrEqual(t, version, uint(9))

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

func TestPostgresPendingMigrations(t *testing.T) {
	dsn, schema, conn := migrationDatabase(t)
	m, err := open(dsn, schema)
	require.NoError(t, err)
	err = m.Steps(1)
	m.Close()
	require.NoError(t, err)
	ctx := t.Context()
	_, err = conn.Exec(ctx, `
		INSERT INTO object (region, id, type_id, x, y, layer, chunk_x, chunk_y, hp, quality, create_tick, last_tick)
		VALUES (2, 1, 1, 0, 0, 0, 0, 0, 123, 32767, 1, 1)`)
	require.NoError(t, err)
	require.NoError(t, Apply(dsn, schema))
	var valid bool
	require.NoError(t, conn.QueryRow(ctx, `
		SELECT hp = 123 AND quality = 32767 AND pg_typeof(hp) = 'double precision'::regtype
			AND pg_typeof(quality) = 'bigint'::regtype
			AND to_regclass('spot') IS NOT NULL AND to_regclass('character_hearth') IS NOT NULL
		FROM object WHERE region = 2 AND id = 1`).Scan(&valid))
	require.True(t, valid)
}

func TestPostgresAdoptsUnversionedSnapshot(t *testing.T) {
	db := testutil.NewPostgres(t, testDSN, "../../migrations/schema.sql")
	ctx := t.Context()
	var schema string
	require.NoError(t, db.Pool().QueryRow(ctx, "SELECT current_schema()").Scan(&schema))
	_, err := db.Pool().Exec(ctx, `
		INSERT INTO object (region, id, type_id, x, y, layer, chunk_x, chunk_y, hp, quality, create_tick, last_tick)
		VALUES (1, 1, 1, 0, 0, 0, 0, 0, 0.25, 4294967295, 1, 1)`)
	require.NoError(t, err)
	require.NoError(t, Apply(os.Getenv(testDSN), schema))
	obj, err := db.Queries().GetObjectByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 0.25, obj.Hp.Float64)
	require.Equal(t, int64(4294967295), obj.Quality)
}

func TestPostgresFailedMigrationStaysDirty(t *testing.T) {
	dsn, schema, conn := migrationDatabase(t)
	_, err := conn.Exec(t.Context(), "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()+"; CREATE TABLE account (id bigint)")
	require.NoError(t, err)
	require.Error(t, Apply(dsn, schema))
	version, dirty, err := Version(dsn, schema)
	require.NoError(t, err)
	require.Equal(t, uint(1), version)
	require.True(t, dirty)
	var dirtyErr migrate.ErrDirty
	require.ErrorAs(t, Apply(dsn, schema), &dirtyErr)
	require.Equal(t, 1, dirtyErr.Version)
}
