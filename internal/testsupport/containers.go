// Package testsupport 는 통합 시험용 진짜 Postgres·Redis 컨테이너를 띄운다 (testcontainers-go).
// go test -short 면 이 시험들을 건너뛴다.
package testsupport

import (
	"database/sql"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/migrate"
	"github.com/durokukie/kukie-api/internal/platform/postgres"
	"github.com/durokukie/kukie-api/internal/platform/redis"
)

// SkipIfShort 는 -short 면 시험을 건너뛴다.
func SkipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("-short: 컨테이너 시험을 건너뜁니다")
	}
}

// Postgres 는 Postgres 18 을 띄우고 스키마(goose 00001~)를 올린 연결 풀을 준다. 시험이 끝나면 지운다.
func Postgres(t *testing.T) *pgxpool.Pool {
	t.Helper()
	SkipIfShort(t)
	ctx := t.Context()
	ctr, err := tcpostgres.Run(ctx, "postgres:18",
		tcpostgres.WithDatabase("kukie"), tcpostgres.WithUsername("kukie"), tcpostgres.WithPassword("kukie"),
		tcpostgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, ctr)
	require.NoError(t, err)

	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	sqlDB, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	require.NoError(t, migrate.Up(ctx, sqlDB, slog.New(slog.NewTextHandler(io.Discard, nil))))

	pool, err := postgres.Open(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// Redis 는 Redis 8 을 띄운 클라이언트를 준다.
func Redis(t *testing.T) *redis.Client {
	t.Helper()
	SkipIfShort(t)
	ctr, err := tcredis.Run(t.Context(), "redis:8")
	testcontainers.CleanupContainer(t, ctr)
	require.NoError(t, err)

	endpoint, err := ctr.Endpoint(t.Context(), "")
	require.NoError(t, err)
	rdb := redis.Open(config.Redis{Addr: endpoint})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}
