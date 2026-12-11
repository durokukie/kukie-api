// Package migrate 는 goose 로 스키마를 올린다. Kotlin 서버가 쓰던 Flyway 이력이 있으면 먼저 넘겨받는다.
//
// 넘겨받기(adopt): goose 기록 표(goose_db_version)가 없고 Flyway 기록 표(flyway_schema_history)가
// FlywayLastVersion 까지 성공으로 끝나 있으면, goose 표를 만들고 1~FlywayLastVersion 을 "이미 적용됨"으로 적는다.
// 그러면 goose 는 그 파일들을 다시 돌리지 않고 다음 버전부터 돌린다. 빈 DB 라면 1 부터 다 돌린다.
package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"

	"github.com/durokukie/kukie-api/db"
)

// FlywayLastVersion 은 Flyway 에서 옮겨 온 마지막 버전이다. Kotlin 서버에 V40 이 생기면 파일을 옮기고 이 값을 올린다.
const FlywayLastVersion = 40

const gooseTable = "goose_db_version"

// Up 은 넘겨받기를 하고 남은 마이그레이션을 모두 돌린다.
func Up(ctx context.Context, sqlDB *sql.DB, logger *slog.Logger) error {
	if err := adoptFlyway(ctx, sqlDB, logger); err != nil {
		return err
	}

	fsys, err := fs.Sub(db.Migrations, "migrations")
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys)
	if err != nil {
		return fmt.Errorf("goose 를 준비하지 못했습니다: %w", err)
	}
	results, err := p.Up(ctx)
	for _, r := range results {
		logger.InfoContext(ctx, "마이그레이션 적용", "version", r.Source.Version, "file", r.Source.Path, "duration", r.Duration)
	}
	if err != nil {
		return fmt.Errorf("마이그레이션 실패: %w", err)
	}
	v, err := p.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	logger.InfoContext(ctx, "스키마 최신", "version", v, "applied", len(results))
	return nil
}

func adoptFlyway(ctx context.Context, sqlDB *sql.DB, logger *slog.Logger) error {
	hasGoose, err := tableExists(ctx, sqlDB, gooseTable)
	if err != nil || hasGoose {
		return err // 이미 goose 가 맡고 있으면 할 일이 없다
	}
	hasFlyway, err := tableExists(ctx, sqlDB, "flyway_schema_history")
	if err != nil || !hasFlyway {
		return err // 빈 DB: goose 가 1 부터 돌린다
	}

	// Flyway 의 version 은 문자열이다. 실패한 줄(success=false)이 있으면 사람이 먼저 고쳐야 한다.
	var maxVersion sql.NullInt64
	var failed int
	err = sqlDB.QueryRowContext(ctx, `
		select max(version::int) filter (where success),
		       count(*) filter (where not success)
		from flyway_schema_history
		where version is not null`).Scan(&maxVersion, &failed)
	if err != nil {
		return fmt.Errorf("flyway 이력을 읽지 못했습니다: %w", err)
	}
	switch {
	case failed > 0:
		return fmt.Errorf("flyway 이력에 실패한 마이그레이션이 %d 개 있습니다. 먼저 고쳐 주세요", failed)
	case maxVersion.Int64 != FlywayLastVersion:
		return fmt.Errorf("flyway 가 V%d 까지 적용돼 있습니다. 이 서버는 V%d 까지 옮겨 왔으므로 넘겨받을 수 없습니다",
			maxVersion.Int64, FlywayLastVersion)
	}

	store, err := database.NewStore(database.DialectPostgres, gooseTable)
	if err != nil {
		return err
	}
	// 한 트랜잭션 안에서 표를 만들고 0~FlywayLastVersion 을 적는다. 중간에 실패하면 아무것도 남지 않는다.
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // Commit 뒤의 Rollback 은 아무 일도 하지 않는다

	if err := store.CreateVersionTable(ctx, tx); err != nil {
		return fmt.Errorf("goose 표를 만들지 못했습니다: %w", err)
	}
	// 버전 0 은 goose 가 표를 만들 때 스스로 넣는 시작 표시다.
	for v := int64(0); v <= FlywayLastVersion; v++ {
		if err := store.Insert(ctx, tx, database.InsertRequest{Version: v}); err != nil {
			return fmt.Errorf("goose 표에 %d 을 적지 못했습니다: %w", v, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	logger.InfoContext(ctx, "flyway 이력을 goose 로 넘겨받았습니다", "flyway_version", maxVersion.Int64)
	return nil
}

func tableExists(ctx context.Context, sqlDB *sql.DB, name string) (bool, error) {
	var regclass sql.NullString
	err := sqlDB.QueryRowContext(ctx, `select to_regclass($1)::text`, name).Scan(&regclass)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return regclass.Valid, err
}
