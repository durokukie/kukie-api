package secretmask

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// HostingSecretMaskTest 를 옮겼다.
func TestMask(t *testing.T) {
	t.Run("키·토큰처럼 보이는 값과 주소의 비밀번호를 가린다", func(t *testing.T) {
		log := `OPENAI_API_KEY=sk-abcdefghijklmnopqrstuvwx
password: "hunter2"
Authorization: Bearer abc.def
Authorization: Basic dXNlcjpwYXNzd29yZA==
proxy-authorization=Zm9vOmJhcg==
curl -H "Authorization: Basic Zm9vOmJhcg=="
using basic dXNlcjpwYXNzd29yZA== for the registry
postgres://kukie:s3cret@db:5432/app
token ghp_abcdefghijklmnopqrstuvwxyz0123`
		assert.Equal(t, `OPENAI_API_KEY=***
password: ***
Authorization: Bearer ***
Authorization: Basic ***
proxy-authorization=***
curl -H "Authorization: Basic ***"
using basic *** for the registry
postgres://***:***@db:5432/app
token ***`, Mask(log))
	})

	t.Run("원인을 알려 주는 줄은 가리지 않는다", func(t *testing.T) {
		log := "KeyError: 'DATABASE_URL'\nauthor: kukie\nbasic authentication required\nModuleNotFoundError: No module named 'flask'"
		assert.Equal(t, log, Mask(log))
	})

	t.Run("개인 키 블록은 통째로, 끝이 없으면 끝까지 가린다", func(t *testing.T) {
		assert.Equal(t, "a *** b", Mask("a -----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY----- b"))
		assert.Equal(t, "a ***", Mask("a -----BEGIN PRIVATE KEY-----\nMIIE"))
	})
}
