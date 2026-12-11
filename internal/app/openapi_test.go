package app

import (
	"flag"
	"io"
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/platform/redis"
)

// go test ./internal/app -run TestOpenAPIFile -update  (= make openapi) 로 파일을 다시 쓴다.
var update = flag.Bool("update", false, "api/openapi.yaml 을 다시 쓴다")

const openAPIFile = "../../api/openapi.yaml"

// api/openapi.yaml 은 전체 서버(모든 도메인)에서 뽑은 API 설명서다. 화면이 타입을 만들 때 쓸 수 있다.
// 핸들러를 바꾸고 파일을 다시 만들지 않으면 이 시험이 실패한다 (CI 에서 알려 준다).
func TestOpenAPIFile(t *testing.T) {
	cfg, err := config.LoadFrom(func(k string) string { return map[string]string{"KUKIE_CREDENTIAL_KEY": testCredentialKey}[k] })
	require.NoError(t, err)
	// 설명서만 뽑으므로 DB·Redis 에 실제로 붙지 않는다 (풀은 nil, Redis 는 첫 명령 때 연결한다)
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, redis.Open(cfg.Redis))
	require.NoError(t, err)
	got, err := a.API.OpenAPI().YAML()
	require.NoError(t, err)

	if *update {
		require.NoError(t, os.WriteFile(openAPIFile, got, 0o644))
		return
	}
	want, err := os.ReadFile(openAPIFile)
	require.NoError(t, err, "make openapi 로 파일을 만드세요")
	require.Equal(t, string(want), string(got), "API 가 바뀌었습니다. make openapi 로 api/openapi.yaml 을 다시 만드세요")
}
