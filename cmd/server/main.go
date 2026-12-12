// server 는 Kukie API 서버다.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/durokukie/kukie-api/internal/app"
	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/logging"
	"github.com/durokukie/kukie-api/internal/platform/postgres"
	"github.com/durokukie/kukie-api/internal/platform/redis"
)

func main() {
	// main 은 짧게 두고 run 이 error 를 돌려주게 한다. 그래야 defer(정리 코드)가 os.Exit 전에 다 돈다.
	if err := run(); err != nil {
		slog.Error("서버 종료", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("설정 오류: %w", err)
	}
	if err := cfg.Auth.Validate(); err != nil {
		return err
	}
	logger := logging.New(cfg)
	if cfg.Auth.GitHubClientID == "" {
		logger.Warn("GITHUB_CLIENT_ID 가 없어 GitHub 로그인은 401 OAUTH_LOGIN_FAILED 를 줍니다")
	}
	if cfg.Internal.Token == "" {
		logger.Warn("KUKIE_INTERNAL_TOKEN 이 없어 에이전트 내부 API(/internal/*)는 모두 401 INVALID_INTERNAL_TOKEN 을 줍니다")
	}

	// SIGINT(Ctrl+C)·SIGTERM(쿠버네티스가 파드를 끌 때)을 받으면 ctx 가 취소된다.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(cfg.Database.IgnoredParams) > 0 {
		logger.Warn("JDBC 주소의 매개변수 일부를 쓰지 않습니다", "params", cfg.Database.IgnoredParams)
	}
	pool, err := postgres.Open(ctx, cfg.Database.URL)
	if err != nil {
		return err
	}
	defer pool.Close()
	// DB 에 붙지 못하면 포트를 열지 않고 끝난다 (Spring 처럼). 1분이면 CNPG 의 짧은 전환은 기다린다
	if err := postgres.WaitReady(ctx, pool, time.Minute); err != nil {
		return err
	}

	rdb := redis.Open(cfg.Redis)
	defer func() { _ = rdb.Close() }()

	a, err := app.New(cfg, logger, pool, rdb)
	if err != nil {
		return err
	}

	// 종료 신호가 오면 readiness 를 먼저 내린다. 그 뒤 Echo 가 처리 중인 요청을 ShutdownTimeout 까지 기다린다.
	go func() {
		<-ctx.Done()
		a.Health.MarkShuttingDown()
		logger.Info("종료 신호를 받았습니다. 처리 중인 요청을 기다립니다", "timeout", cfg.ShutdownTimeout)
	}()

	logger.Info("서버 시작", "port", cfg.Port, "db", cfg.Database.Host, "redis", cfg.Redis.Addr)
	if cfg.ReportScheduler {
		go a.ReportScheduler.Run(ctx)
	}
	go a.Serving.RunMaintenance(ctx)
	defer a.Reports.Wait() // 만들던 보고서를 마치고 끈다 (멈추면 다른 서버의 스케줄러가 10분 뒤 다시 만든다)

	sc := echo.StartConfig{
		Address:         ":" + strconv.Itoa(cfg.Port),
		HideBanner:      true,
		HidePort:        true,
		GracefulTimeout: cfg.ShutdownTimeout,
		OnShutdownError: func(err error) { logger.Error("정상 종료 실패", "err", err) },
	}
	if err := sc.Start(ctx, a.Echo); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	logger.Info("서버를 멈췄습니다")
	return nil
}
