// Package testutil supplies isolated PostgreSQL schemas for integration tests.
package testutil

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"origin/internal/config"
	"origin/internal/migrate"
	"origin/internal/persistence"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// NewPostgres runs the server migrations in an isolated schema and drops it
// at cleanup. dsnEnv must point to a disposable PostgreSQL database.
func NewPostgres(t testing.TB, dsnEnv string) *persistence.Postgres {
	t.Helper()
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		t.Skipf("set %s to run PostgreSQL integration tests", dsnEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	admin, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	schema := fmt.Sprintf("origin_test_%d", time.Now().UnixNano())
	quoted := pgx.Identifier{schema}.Sanitize()
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, dropErr := admin.Exec(cleanupCtx, "DROP SCHEMA IF EXISTS "+quoted+" CASCADE")
		require.NoError(t, dropErr)
		require.NoError(t, admin.Close(cleanupCtx))
	})
	require.NoError(t, migrate.Apply(dsn, schema))
	db, err := persistence.NewPostgres(ctx, &config.DatabaseConfig{
		Host: cfg.Host, Port: int(cfg.Port), User: cfg.User, Password: cfg.Password,
		Database: cfg.Database, Schema: schema, MaxConns: 4,
		MaxConnLifetime: 30 * time.Minute, MaxConnIdleTime: 5 * time.Minute,
	}, zap.NewNop())
	require.NoError(t, err)
	t.Cleanup(db.Close)
	return db
}
