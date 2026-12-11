package cluster

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 0x00~0x1f 32바이트
const testKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="

// javaSealed 는 JDK 25 의 javax.crypto(AES/GCM/NoPadding, nonce 12, tag 128)로 Kotlin 과 같은 방식으로 만든 값이다.
// 평문: {"client_certificate_data":"Y2VydA==","client_key_data":"a2V5"}
const javaSealed = "vtDAABDwTBuy+op9rTiTKFA/4HCq0TLsiP6IcgSbQBsjE6Eb3NLs/8s5yPUfKYOUBf+4IvST/DUtMDo5AiT9CJDW6nkAeVcZNBcWJUuCbV8GoGzwQ/Lc6xqDXQ=="

func TestDecryptsWhatKotlinStored(t *testing.T) {
	c, err := NewCipher(testKey)
	require.NoError(t, err)
	got, err := c.Decrypt(javaSealed)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"client_certificate_data": "Y2VydA==", "client_key_data": "a2V5"}, got)
}

func TestRoundTripAndTamper(t *testing.T) {
	c, err := NewCipher(testKey)
	require.NoError(t, err)
	sealed, err := c.Encrypt(map[string]string{"token": "abc"})
	require.NoError(t, err)
	got, err := c.Decrypt(sealed)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"token": "abc"}, got)

	other, _ := c.Encrypt(map[string]string{"token": "abc"})
	assert.NotEqual(t, sealed, other, "nonce 가 매번 달라 같은 평문도 다른 값이 된다")

	tampered := []byte(sealed)
	tampered[20] ^= 1
	_, err = c.Decrypt(string(tampered))
	assert.Error(t, err)

	wrong, err := NewCipher(strings.Replace(testKey, "AAEC", "AQEC", 1))
	require.NoError(t, err)
	_, err = wrong.Decrypt(javaSealed)
	assert.Error(t, err, "키가 다르면 풀지 못한다")
}

func TestKeyMustBe32Bytes(t *testing.T) {
	for _, k := range []string{"", "not base64!", "AAECAwQF"} {
		_, err := NewCipher(k)
		assert.Error(t, err, k)
	}
}
