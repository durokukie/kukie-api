// Package password 는 비밀번호 해시다 (Spring BCryptPasswordEncoder, 세기 10, $2a$). 두 서버가 서로의 해시를 읽는다.
package password

import "golang.org/x/crypto/bcrypt"

const cost = 10

// Hash 는 새 해시다.
func Hash(raw string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(raw), cost)
	return string(h), err
}

// Matches 는 BCryptPasswordEncoder.matches 다. 해시가 없거나 모양이 틀리면 false.
func Matches(hash *string, raw string) bool {
	return hash != nil && bcrypt.CompareHashAndPassword([]byte(*hash), []byte(raw)) == nil
}
