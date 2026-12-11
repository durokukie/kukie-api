// Package redis 는 go-redis 클라이언트를 만든다.
package redis

import (
	"context"

	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/config"
)

// Client 는 go-redis 클라이언트에 health 검사용 Ping 을 붙인 것이다.
// 구조체 안에 다른 타입을 이름 없이 넣으면(embedding) 그 메서드를 그대로 물려받는다.
type Client struct {
	*goredis.Client
}

// Open 은 클라이언트를 만든다. 실제 연결은 첫 명령 때 한다.
func Open(cfg config.Redis) *Client {
	return &Client{goredis.NewClient(&goredis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		DB:       cfg.DB,
	})}
}

// Ping 은 health 검사가 쓰는 모양(error 하나)으로 PING 을 보낸다.
// 물려받은 Ping 은 *StatusCmd 를 돌려주는데, 같은 이름으로 다시 정의하면 이쪽이 이긴다.
func (c *Client) Ping(ctx context.Context) error {
	return c.Client.Ping(ctx).Err()
}
