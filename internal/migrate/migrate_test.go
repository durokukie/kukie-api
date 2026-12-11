package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/durokukie/kukie-api/db"
)

// 진짜 Postgres 를 컨테이너로 띄워 시험한다. Docker 가 없거나 go test -short 면 건너뛴다.
func TestUp(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: Postgres 컨테이너 시험을 건너뜁니다")
	}
	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, "postgres:18",
		tcpostgres.WithDatabase("kukie"), tcpostgres.WithUsername("kukie"), tcpostgres.WithPassword("kukie"),
		tcpostgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, ctr)
	require.NoError(t, err)

	admin := openDB(t, ctx, ctr, "kukie")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// newDB 는 시험마다 빈 데이터베이스를 하나씩 만든다.
	newDB := func(t *testing.T, name string) *sql.DB {
		_, err := admin.ExecContext(ctx, "create database "+name)
		require.NoError(t, err)
		return openDB(t, ctx, ctr, name)
	}

	t.Run("empty db runs every migration", func(t *testing.T) {
		d := newDB(t, "fresh")
		require.NoError(t, Up(ctx, d, logger))
		assert.Equal(t, int64(FlywayLastVersion), gooseVersion(t, d))
		assert.True(t, exists(t, d, "tbl_user"))

		// 두 번째 실행은 아무것도 하지 않는다.
		require.NoError(t, Up(ctx, d, logger))
	})

	t.Run("flyway db is adopted without re-running", func(t *testing.T) {
		d := newDB(t, "flyway")
		simulateFlyway(t, d, FlywayLastVersion)

		// 옮긴 파일을 다시 돌렸다면 create table tbl_user 가 "이미 있음"으로 실패한다.
		require.NoError(t, Up(ctx, d, logger))
		assert.Equal(t, int64(FlywayLastVersion), gooseVersion(t, d))
	})

	t.Run("flyway behind is refused", func(t *testing.T) {
		d := newDB(t, "behind")
		simulateFlyway(t, d, FlywayLastVersion-1)

		err := Up(ctx, d, logger)
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("V%d", FlywayLastVersion-1))
		assert.False(t, exists(t, d, gooseTable), "거절했으면 goose 표도 남기지 않는다")
	})
}

func openDB(t *testing.T, ctx context.Context, ctr *tcpostgres.PostgresContainer, name string) *sql.DB {
	t.Helper()
	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	dsn = strings.Replace(dsn, "/kukie?", "/"+name+"?", 1)
	d, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// simulateFlyway 는 Kotlin 서버가 Flyway 로 upTo 까지 올린 DB 를 흉내 낸다.
func simulateFlyway(t *testing.T, d *sql.DB, upTo int) {
	t.Helper()
	_, err := d.ExecContext(t.Context(), `create table flyway_schema_history (
		installed_rank int primary key, version varchar(50), description varchar(200), success boolean not null)`)
	require.NoError(t, err)

	files, err := fs.Glob(db.Migrations, "migrations/*.sql")
	require.NoError(t, err)
	for i, f := range files[:upTo] {
		body, err := fs.ReadFile(db.Migrations, f)
		require.NoError(t, err)
		_, err = d.ExecContext(t.Context(), string(body))
		require.NoError(t, err, f)
		_, err = d.ExecContext(t.Context(), `insert into flyway_schema_history values ($1, $2, $3, true)`, i+1, fmt.Sprint(i+1), f)
		require.NoError(t, err)
	}
}

func gooseVersion(t *testing.T, d *sql.DB) int64 {
	t.Helper()
	var v int64
	require.NoError(t, d.QueryRowContext(t.Context(), `select max(version_id) from goose_db_version where is_applied`).Scan(&v))
	return v
}

func exists(t *testing.T, d *sql.DB, table string) bool {
	t.Helper()
	ok, err := tableExists(t.Context(), d, table)
	require.NoError(t, err)
	return ok
}
