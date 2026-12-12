package cluster

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Kotlin ServedModelNameTest 를 옮긴 것이다.
func TestServedModelName(t *testing.T) {
	t.Run("레포 이름만 남기고 소문자로 줄인다", func(t *testing.T) {
		assert.Equal(t, "gpt-oss-20b", ServedModelName("openai/gpt-oss-20b"))
		assert.Equal(t, "qwen3-6-35b-a3b", ServedModelName("Qwen/Qwen3.6-35B-A3B"))
	})
	t.Run("이어진 기호는 하이픈 하나로 줄이고 끝의 기호는 뗀다", func(t *testing.T) {
		assert.Equal(t, "model-v1-0", ServedModelName("org/Model__v1..0_"))
	})
	t.Run("숫자로 시작하면 Service 이름이 될 수 있게 앞에 글자를 붙인다", func(t *testing.T) {
		assert.Equal(t, "m-3b-chat", ServedModelName("org/3b-chat"))
	})
	t.Run("오퍼레이터의 Job 이름이 63자를 넘지 않게 자르고 끝의 하이픈을 뗀다", func(t *testing.T) {
		name := ServedModelName("org/" + strings.Repeat("a", 44) + "-tail")
		assert.Equal(t, strings.Repeat("a", 44), name)
		assert.Len(t, name+"-download-12345678", 62)
	})
	t.Run("쿠버네티스 이름인지 본다", func(t *testing.T) {
		assert.True(t, ValidServedName("gpt-oss-20b"))
		assert.True(t, ValidServedName(strings.Repeat("a", 63)))
		for _, bad := range []string{strings.Repeat("a", 64), "Upper", "-front", "back-", "a/b", ".."} {
			assert.False(t, ValidServedName(bad), bad)
		}
	})
	t.Run("허깅페이스 조직/이름 모양인지 본다", func(t *testing.T) {
		assert.True(t, ValidModel("openai/gpt-oss-20b"))
		assert.False(t, ValidModel("no-slash"))
		assert.False(t, ValidModel("a/b/c"))
	})
}
