package cluster

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Cipher 는 kubeconfig 자격 정보(토큰·인증서)를 DB 에 넣기 전에 암호화한다 (Kotlin AesGcmCredentialCipher).
//
// 모양을 Kotlin 과 바이트 단위로 맞췄다. 그래서 두 서버가 서로 저장한 자격 정보를 푼다.
//
//	저장 값 = base64( nonce(12바이트) + 암호문 + 인증 태그(16바이트) )
//	평문    = 키 순서로 정렬한 JSON 객체  {"token":"…"} 또는 {"client_certificate_data":"…","client_key_data":"…"}
//
// AES-GCM 은 암호화와 위변조 검사를 함께 한다. 키가 틀리거나 한 바이트라도 바뀌면 풀지 못한다.
type Cipher struct{ aead cipher.AEAD }

const nonceSize = 12

// NewCipher 는 base64 로 적은 32바이트 키로 만든다. 길이가 틀리면 오류다 (서버가 뜨지 않게).
func NewCipher(encodedKey string) (*Cipher, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encodedKey))
	if err != nil || len(key) != 32 {
		return nil, errors.New("KUKIE_CREDENTIAL_KEY 는 정확히 32바이트를 base64 로 적은 값이어야 합니다 (openssl rand -base64 32)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block) // 기본값이 nonce 12바이트·태그 16바이트로 Java 와 같다
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt 는 자격 정보를 암호화한다. Go 의 json.Marshal 은 map 키를 정렬해 쓰므로 Kotlin(toSortedMap)과 같은 평문이 된다.
func (c *Cipher) Encrypt(credential map[string]string) (string, error) {
	plain, err := json.Marshal(credential)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	// Seal(dst, …) 은 dst 뒤에 암호문+태그를 붙인다. dst 로 nonce 를 주면 nonce+암호문+태그 한 덩어리가 된다
	return base64.StdEncoding.EncodeToString(c.aead.Seal(nonce, nonce, plain, nil)), nil
}

// Decrypt 는 저장된 값을 푼다.
func (c *Cipher) Decrypt(encrypted string) (map[string]string, error) {
	raw, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil || len(raw) < nonceSize {
		return nil, errors.New("저장된 자격 정보를 풀 수 없습니다")
	}
	plain, err := c.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil {
		return nil, errors.New("저장된 자격 정보를 풀 수 없습니다 (키가 다르거나 값이 바뀌었습니다)")
	}
	var out map[string]string
	if err := json.Unmarshal(plain, &out); err != nil {
		return nil, fmt.Errorf("자격 정보 JSON 을 읽지 못했습니다: %w", err)
	}
	return out, nil
}
