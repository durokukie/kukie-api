package actionplan

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSame(t *testing.T) {
	n := func(s string) json.Number { return json.Number(s) }
	assert.True(t, same(n("3"), n("3.0")), "표기만 다른 숫자")
	assert.True(t, same(n("1e2"), n("100")))
	assert.False(t, same(n("3"), n("30")))
	assert.False(t, same(n("3"), "3"), "숫자와 문자열은 다르다")
	assert.True(t, same(map[string]any{"a": n("1"), "b": []any{"x"}}, map[string]any{"b": []any{"x"}, "a": n("1.00")}))
	assert.False(t, same(map[string]any{"a": n("1")}, map[string]any{"a": n("1"), "b": nil}))
	assert.False(t, same([]any{"a", "b"}, []any{"b", "a"}), "배열은 순서를 본다")
	assert.True(t, same(nil, nil))
	assert.False(t, same(nil, map[string]any{}))
}

func TestCode(t *testing.T) {
	at := time.Date(2026, 10, 14, 9, 5, 59, 0, time.UTC)
	assert.Equal(t, "ap-261014-0905-scale_resource", codeBase(at, "scale_resource"))
	assert.Equal(t, "ap-261014-0905-a-b", codeBase(at, "a/b"))
	assert.Equal(t, "ap-261014-0905-tool", codeBase(at, "///"))
	assert.Equal(t, "ap-261014-0905-배포", codeBase(at, " 배포 "))
}
