// Package postgres 는 pgx 연결 풀을 만든다.
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Open 은 연결 풀을 만든다. 풀은 처음 쓸 때 연결하므로 여기서는 DB 에 붙어 보지 않는다 — 붙어 보는 것은 WaitReady 다.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("postgres 주소를 읽지 못했습니다: %w", err)
	}
	// Hikari 기본값(최대 10개)과 맞춘다.
	cfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres 연결 풀을 만들지 못했습니다: %w", err)
	}
	return pool, nil
}

// WaitReady 는 뜰 때 DB 에 붙어 본다. limit 동안 2초마다 다시 해 보고, 끝내 안 되면 오류다 (서버는 포트를 열지 않고 끝난다).
// Spring 도 DB 에 붙지 못하면 뜨지 않는다. 포트를 먼저 열면 DB 주소가 틀린 파드가 Ready 로 서서 롤아웃이 멈추지 않는다
// (kukie-manifest 의 startupProbe 는 liveness 경로라 DB 를 보지 않는다).
func WaitReady(ctx context.Context, pool *pgxpool.Pool, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := pool.Ping(attempt)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("postgres 에 붙지 못했습니다: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
