package chat

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTitle(t *testing.T) {
	assert.True(t, titleable("  파드  상태\n알려줘 "))
	assert.False(t, titleable("   "))
	assert.False(t, titleable(" /mode edit"))

	assert.Equal(t, "파드 상태 알려줘", firstMessageTitle("  파드  상태\n알려줘 "))
	long := strings.Repeat("가", 29) + " 나다"
	assert.Equal(t, strings.Repeat("가", 29), firstMessageTitle(long), "30글자에서 자르고 끝 공백을 지운다")
	assert.Equal(t, strings.Repeat("😀", 30), firstMessageTitle(strings.Repeat("😀", 31)), "글자는 code point 로 센다")

	s := func(v string) *string { return &v }
	assert.Equal(t, "배포 점검", suggestedTitle(s(` "배포  점검" `)))
	assert.Equal(t, "", suggestedTitle(s("“새 대화”")))
	assert.Equal(t, "", suggestedTitle(s(" '' ")))
	assert.Equal(t, "", suggestedTitle(nil))
}
