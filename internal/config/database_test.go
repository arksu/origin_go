package config

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestDatabaseDSN(t *testing.T) {
	cfg := DatabaseConfig{
		Host: "::1", Port: 5430, Database: "game #1",
		User: "user@host", Password: "p@ss:/?#%&+", Schema: `World "A", public`,
	}
	pool, err := pgxpool.ParseConfig(cfg.DSN())
	require.NoError(t, err)
	conn := pool.ConnConfig
	require.Equal(t, cfg.Host, conn.Host)
	require.Equal(t, cfg.Port, int(conn.Port))
	require.Equal(t, cfg.Database, conn.Database)
	require.Equal(t, cfg.User, conn.User)
	require.Equal(t, cfg.Password, conn.Password)
	require.Equal(t, `"World ""A"", public"`, conn.RuntimeParams["search_path"])
}
