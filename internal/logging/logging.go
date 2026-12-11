// Package logging 은 slog 로거를 만든다. slog 는 Go 1.21 부터 표준 라이브러리에 있는 구조화 로그다.
package logging

import (
	"log/slog"
	"os"

	"github.com/durokukie/kukie-api/internal/config"
)

// New 는 설정에 맞는 로거를 만들고 전역 기본값(slog.Default)으로도 둔다.
func New(cfg config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	var h slog.Handler = slog.NewJSONHandler(os.Stdout, opts)
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stdout, opts)
	}
	logger := slog.New(h).With("service", "kukie-api")
	slog.SetDefault(logger)
	return logger
}
