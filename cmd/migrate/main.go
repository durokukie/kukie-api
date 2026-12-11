// migrate 는 스키마를 최신으로 올리고 끝나는 명령이다.
//
// 주의: Kotlin 서버와 같은 DB 를 나눠 쓰는 동안(갈아 끼우기 전)에는 돌리지 않는다.
// 그동안 스키마의 주인은 Kotlin 서버의 Flyway 다. 자세한 것은 docs/db-migrations.md.
package main

import (
	"context"
	"database/sql"
	"log/slog"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib" // database/sql 에 "pgx" 드라이버를 등록한다 (이름 앞 _ = 부작용만 쓰는 import)

	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/logging"
	"github.com/durokukie/kukie-api/internal/migrate"
)

func main() {
	if err := run(); err != nil {
		slog.Error("마이그레이션 실패", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := logging.New(cfg)

	sqlDB, err := sql.Open("pgx", cfg.Database.URL)
	if err != nil {
		return err
	}
	defer func() { _ = sqlDB.Close() }()

	logger.Info("마이그레이션 시작", "db", cfg.Database.Host)
	return migrate.Up(context.Background(), sqlDB, logger)
}
