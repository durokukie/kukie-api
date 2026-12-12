package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 붙을 수 없는 DB 면 limit 뒤에 오류로 끝난다 (서버는 포트를 열지 않는다).
func TestWaitReadyGivesUp(t *testing.T) {
	pool, err := Open(context.Background(), "postgres://kukie:kukie@127.0.0.1:1/kukie?connect_timeout=1")
	require.NoError(t, err, "풀은 붙어 보지 않고 만들어진다")
	defer pool.Close()

	started := time.Now()
	err = WaitReady(context.Background(), pool, 3*time.Second)

	assert.ErrorContains(t, err, "postgres 에 붙지 못했습니다")
	assert.Less(t, time.Since(started), 15*time.Second)
}
