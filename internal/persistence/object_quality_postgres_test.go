package persistence_test

import (
	"math"
	"testing"

	"origin/internal/persistence/repository"
	"origin/internal/persistence/testutil"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func TestObjectQualityPostgresRangeOnBothPartitions(t *testing.T) {
	db := testutil.NewPostgres(t, "ORIGIN_OBJECT_QUALITY_TEST_DSN")
	ctx := t.Context()
	for _, region := range []int{1, 2} {
		for index, quality := range []int64{0, 32767, 32768, math.MaxInt32 + 1, math.MaxUint32} {
			params := repository.UpsertObjectParams{ID: int64(region*100 + index), TypeID: 1, Region: region, Quality: quality}
			require.NoError(t, db.Queries().UpsertObject(ctx, params))
			loaded, err := db.Queries().GetObjectByID(ctx, params.ID)
			require.NoError(t, err)
			require.Equal(t, quality, loaded.Quality)
		}
		for _, quality := range []int64{-1, math.MaxUint32 + 1, math.MaxInt64} {
			err := db.Queries().UpsertObject(ctx, repository.UpsertObjectParams{ID: int64(region*100 + 99), TypeID: 1, Region: region, Quality: quality})
			var pgError *pgconn.PgError
			require.ErrorAs(t, err, &pgError)
			require.Equal(t, "23514", pgError.Code)
		}
	}
}
