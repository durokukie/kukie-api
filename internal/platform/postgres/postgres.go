// Package postgres 는 pgx 연결 풀을 만든다.
package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Open 은 연결 풀을 만든다. 풀은 처음 쓸 때 연결하므로 DB 가 아직 꺼져 있어도 여기서는 실패하지 않는다.
// (Spring 은 DB 가 없으면 아예 뜨지 않지만, 여기서는 서버를 띄우고 /actuator/health 가 DOWN 을 알리게 한다.)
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
