package mail

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTemplates(t *testing.T) {
	subject, body, err := VerificationCode("012345", 3)
	require.NoError(t, err)
	assert.Equal(t, "[kukie] 이메일 인증 코드입니다.", subject)
	assert.Contains(t, body, "<title>인증 코드 안내</title>")
	assert.Contains(t, body, ">012345")
	assert.Contains(t, body, ">3분</span>")
	assert.Contains(t, body, "3분간 유효합니다")

	subject, body, err = PasswordResetCode("999999", 3)
	require.NoError(t, err)
	assert.Equal(t, "[kukie] 비밀번호 재설정 코드입니다.", subject)
	assert.Contains(t, body, ">999999")

	subject, body, err = TeamInvitation("bob@example.com", "K<팀>", "관리자", false, 7, "https://kukie.test/?go=inbox&invitation=abc")
	require.NoError(t, err)
	assert.Equal(t, "[kukie] 관리자님이 K<팀> 팀에 초대했습니다.", subject)
	assert.Contains(t, body, "K&lt;팀&gt; 팀에 초대받았습니다", "글은 HTML 로 이스케이프한다")
	assert.Contains(t, body, "bob@example.com 주소로 가입하면")
	assert.Contains(t, body, `href="https://kukie.test/?go=inbox&amp;invitation=abc"`)
	assert.False(t, regexp.MustCompile(`\sth:[a-z]`).MatchString(body), "Thymeleaf 속성이 남지 않는다")
}
