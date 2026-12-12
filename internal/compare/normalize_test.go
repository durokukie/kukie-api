package compare

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalize(t *testing.T) {
	n := NewNormalizer(map[string]string{"01900000-0000-7000-8000-000000000001": "user:admin"})
	got := n.Value(map[string]any{
		"b":     "01a26870-26bf-74a3-a59e-faf551eb0e00",
		"a":     []any{"01A26870-26BF-74A3-A59E-FAF551EB0E00", "01900000-0000-7000-8000-000000000001"},
		"times": []any{"2026-12-12T01:23:45.12Z", "2026-12-12T01:23:45", "2026-10-14T09:00:00.123456+00:00", "x 2026-12-12 14:08:33 (UTC)"},
		"url":   "https://x/new?state=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc-_",
		"code":  "ap-261212-0524-scale_resource",
		"n":     3.0,
	})
	assert.Equal(t, map[string]any{
		"a":     []any{"<id1>", "<user:admin>"},
		"b":     "<id1>",
		"times": []any{"<instant>", "<datetime>", "<offset-datetime>", "x <local-time> (UTC)"},
		"url":   "https://x/new?state=<jwt>",
		"code":  "ap-<minute>-scale_resource",
		"n":     3.0,
	}, got)

	assert.Empty(t, Diff(map[string]any{"a": 1.0, "b": []any{"x"}}, map[string]any{"b": []any{"x"}, "a": 1.0}))
	assert.Equal(t, []string{
		`$.a: Kotlin 1, Go 2`,
		`$.b: 길이 Kotlin 1, Go 2`,
		`$.c: Kotlin 에만 있음 ("x")`,
		`$.d: Go 에만 있음 (null)`,
	}, Diff(map[string]any{"a": 1.0, "b": []any{"x"}, "c": "x"}, map[string]any{"a": 2.0, "b": []any{"x", "y"}, "d": nil}))
}

func TestPresignedURL(t *testing.T) {
	n := NewNormalizer(nil)
	n.replace = map[string]string{"http://127.0.0.1:1234": "<fake-s3>"}
	java := "http://127.0.0.1:1234/b/k.sql.gz?response-content-disposition=attachment%3B%20filename%3D%22k.sql.gz%22&X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Date=20261212T010203Z&X-Amz-SignedHeaders=host&X-Amz-Credential=c%2F20261212%2Fap-northeast-2%2Fs3%2Faws4_request&X-Amz-Expires=600&X-Amz-Signature=abc"
	golang := "http://127.0.0.1:1234/b/k.sql.gz?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=c%2F20261212%2Fap-northeast-2%2Fs3%2Faws4_request&X-Amz-Date=20261212T010204Z&X-Amz-Expires=600&X-Amz-SignedHeaders=host&response-content-disposition=attachment%3B%20filename%3D%22k.sql.gz%22&x-id=GetObject&X-Amz-Signature=def"
	assert.Equal(t, n.String(java), n.String(golang))
	assert.Equal(t, `<fake-s3>/b/k.sql.gz?<presigned X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=600&X-Amz-SignedHeaders=host&response-content-disposition=attachment; filename="k.sql.gz">`, n.String(java))
	assert.Equal(t, "<agent-key>", n.String("hk_"+strings.Repeat("a", 43)))
	assert.Equal(t, "<export-id>", n.String("20261110T000000Z-0a1b2c3d"))
	assert.Equal(t, "20261110T000000Z-0a1b2c3", n.String("20261110T000000Z-0a1b2c3"), "배포 id(7자리)는 그대로")
}
