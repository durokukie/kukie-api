package app

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/platform/redis"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

const (
	testSecret        = "kukie-test-secret-0123456789abcdef"
	testCredentialKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
)

// testApp 은 진짜 Postgres·Redis 컨테이너에 붙은 서버 하나다.
type testApp struct {
	*App
	client
	pool   *pgxpool.Pool
	rdb    *redis.Client
	tokens *auth.Tokens
}

func newTestApp(t *testing.T, env map[string]string) testApp {
	t.Helper()
	pool := testsupport.Postgres(t)
	rdb := testsupport.Redis(t)
	all := map[string]string{"JWT_SECRET": testSecret, "GITHUB_CLIENT_ID": "cid", "GITHUB_CLIENT_SECRET": "cs", "GOOGLE_CLIENT_ID": "gid", "GOOGLE_CLIENT_SECRET": "gs",
		"KUKIE_CREDENTIAL_KEY": testCredentialKey, "MAIL_SENDER": "log"}
	for k, v := range env {
		all[k] = v
	}
	cfg, err := config.LoadFrom(func(k string) string { return all[k] })
	require.NoError(t, err)
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), pool, rdb)
	require.NoError(t, err)
	return testApp{App: a, client: client{t, a.Echo}, pool: pool, rdb: rdb, tokens: auth.NewTokens(testSecret, time.Hour, time.Hour)}
}

// user 는 회원을 하나 만들고 그 사람의 Authorization 헤더를 준다 (로그인을 거치지 않는 지름길).
func (a testApp) user(t *testing.T, name, email string) (uuid.UUID, []string) {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := a.pool.Exec(t.Context(),
		`insert into tbl_user (id, name, email, created_at, updated_at) values ($1, $2, $3, now(), now())`, id, name, email)
	require.NoError(t, err)
	tok, err := a.tokens.Access(id, "test-session")
	require.NoError(t, err)
	return id, []string{"Authorization", "Bearer " + tok}
}
