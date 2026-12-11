package team

import (
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// LinkCodec 은 초대 메일 링크에 싣는 초대 id 를 서명하고 확인한다 (Kotlin JwtTeamInvitationLinkCodec).
//
// 로그인 토큰과 같은 키(JWT_SECRET)로 서명하지만 type 이 "team_invitation" 이라 서로 바꿔 쓸 수 없다.
// 만료는 초대의 기한(expires_at)이 정하므로 토큰에는 넣지 않는다.
// 초대 id 를 그대로 싣지 않는 까닭: 초대한 팀의 관리자가 아는 값이라, 서명이 없으면 링크를 지어낼 수 있다.
type LinkCodec struct{ key []byte }

const linkType = "team_invitation"

// NewLinkCodec 을 만든다.
func NewLinkCodec(secret string) *LinkCodec { return &LinkCodec{key: []byte(secret)} }

type linkClaims struct {
	jwt.RegisteredClaims
	Type string `json:"type"`
}

// Encode 는 초대 id 로 링크 토큰을 만든다.
func (c *LinkCodec) Encode(invitationID uuid.UUID) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, linkClaims{
		RegisteredClaims: jwt.RegisteredClaims{Subject: invitationID.String()},
		Type:             linkType,
	}).SignedString(c.key)
}

// Decode 는 서명이 맞고 초대 링크용 토큰이면 초대 id 를 준다. 아니면 ok=false.
func (c *LinkCodec) Decode(token string) (uuid.UUID, bool) {
	var claims linkClaims
	_, err := jwt.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return c.key, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || claims.Type != linkType {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(claims.Subject)
	return id, err == nil
}
