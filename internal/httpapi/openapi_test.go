package httpapi

import (
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// go test ./internal/httpapi -run TestOpenAPIFile -update  (= make openapi) 로 파일을 다시 쓴다.
var update = flag.Bool("update", false, "api/openapi.yaml 을 다시 쓴다")

const openAPIFile = "../../api/openapi.yaml"

// api/openapi.yaml 은 코드에서 뽑은 API 설명서다. 화면(kukie-electron)이 타입을 만들 때 이 파일을 쓸 수 있다.
// 핸들러를 바꾸고 파일을 다시 만들지 않으면 이 시험이 실패한다 (CI 에서 알려 준다).
func TestOpenAPIFile(t *testing.T) {
	_, api := New(Deps{Logger: newTestLogger(), Health: NewHealth(nil, newTestLogger())})
	got, err := api.OpenAPI().YAML()
	require.NoError(t, err)

	if *update {
		require.NoError(t, os.WriteFile(openAPIFile, got, 0o644))
		return
	}
	want, err := os.ReadFile(openAPIFile)
	require.NoError(t, err, "make openapi 로 파일을 만드세요")
	require.Equal(t, string(want), string(got), "API 가 바뀌었습니다. make openapi 로 api/openapi.yaml 을 다시 만드세요")
}
