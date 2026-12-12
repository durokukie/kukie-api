package auth

import (
	"context"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// ActivityRecorder 는 인증된 요청의 사용자를 기록하는 것이다 (activity.Recorder).
type ActivityRecorder interface {
	Record(ctx context.Context, userID uuid.UUID)
}

// Authenticator 는 로그인이 필요한 작업 앞에서 토큰을 확인한다 (Kotlin AuthenticationInterceptor).
type Authenticator struct {
	tokens    *Tokens
	cookies   *Cookies
	activity  ActivityRecorder
	agentKeys AgentKeys
}

// AgentKeys 는 호스팅 에이전트 키(hk_…)의 주인을 찾는다 (Kotlin HostingAgentKeyAuthenticator). 없거나 끊었거나 만료된 키면 ok=false.
type AgentKeys interface {
	UserIDOf(ctx context.Context, key string) (uuid.UUID, bool, error)
}

// agentKeyPrefix 는 Kotlin HostingAgentKeyAuthenticator.PREFIX 다.
const agentKeyPrefix = "hk_"

// WithAgentKeys 는 에이전트 키를 확인할 곳을 붙인다.
func (a *Authenticator) WithAgentKeys(k AgentKeys) *Authenticator {
	a.agentKeys = k
	return a
}

// NewAuthenticator 를 만든다.
func NewAuthenticator(tokens *Tokens, cookies *Cookies, activity ActivityRecorder) *Authenticator {
	return &Authenticator{tokens: tokens, cookies: cookies, activity: activity}
}

// context 에 값을 넣을 때 쓰는 키. 다른 패키지의 키와 절대 겹치지 않게 비공개 타입으로 만든다.
type subjectKey struct{}

// UserFrom 은 Required 미들웨어가 넣어 둔 로그인 사용자를 꺼낸다 (Kotlin @AuthUser).
func UserFrom(ctx context.Context) (Subject, bool) {
	s, ok := ctx.Value(subjectKey{}).(Subject)
	return s, ok
}

// Required 는 Huma 작업에 붙이는 미들웨어다. 통과하면 다음 단계(핸들러)로 가고, 아니면 오류를 쓰고 멈춘다.
//
//	huma.Register(api, huma.Operation{..., Middlewares: huma.Middlewares{authn.Required(api)}}, handler)
func (a *Authenticator) Required(api huma.API) func(ctx huma.Context, next func(huma.Context)) {
	return a.required(api, false)
}

// RequiredAgent 는 접근 토큰 말고 호스팅 에이전트 키(hk_…)와 에이전트 토큰(type hosting_agent)도 받는다 (Kotlin @HostingAgentToken).
// /hosting/agent 아래 작업에만 붙인다. 에이전트 키는 대화 기록에 남을 수 있어서, 새도 앱 삭제 같은 다른 API 는 부를 수 없게 한다.
func (a *Authenticator) RequiredAgent(api huma.API) func(ctx huma.Context, next func(huma.Context)) {
	return a.required(api, true)
}

func (a *Authenticator) required(api huma.API, agent bool) func(ctx huma.Context, next func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		sub, err := a.authenticate(ctx, agent)
		if err != nil {
			// WriteErr 는 huma.NewError 를 부른다. 우리 교체본(httpapi/errors.go)이 *apperr.Error 를 그대로 쓴다.
			_ = huma.WriteErr(api, ctx, err.Status, err.Message, err)
			return
		}
		a.activity.Record(ctx.Context(), sub.UserID)
		next(huma.WithValue(ctx, subjectKey{}, sub))
	}
}

func (a *Authenticator) authenticate(ctx huma.Context, agent bool) (Subject, *apperr.Error) {
	token, err := a.resolveToken(ctx)
	if err != nil {
		return Subject{}, err
	}
	if token == "" {
		return Subject{}, ErrUnauthorized
	}
	// 에이전트 키는 에이전트 API 에서만 받는다. 다른 곳에 보내면 접근 토큰으로 읽지 않고 거절한다
	if strings.HasPrefix(token, agentKeyPrefix) {
		if !agent || a.agentKeys == nil {
			return Subject{}, ErrInvalidToken
		}
		id, ok, kerr := a.agentKeys.UserIDOf(ctx.Context(), token)
		if kerr != nil {
			return Subject{}, apperr.Internal
		}
		if !ok {
			return Subject{}, ErrInvalidToken
		}
		return Subject{UserID: id}, nil
	}
	sub, ok, perr := a.tokens.Parse(token, TypeAccess)
	if perr != nil {
		return Subject{}, asAppErr(perr)
	}
	if !ok && agent {
		if s, ok2, _ := a.tokens.Parse(token, TypeHostingAgent); ok2 {
			return Subject{UserID: s.UserID}, nil
		}
	}
	if !ok {
		return Subject{}, ErrInvalidToken
	}
	return sub, nil
}

// resolveToken: 헤더가 있으면 헤더만 본다(모양이 틀려도 쿠키로 넘어가지 않음). 헤더가 없거나 비었을 때만 쿠키.
func (a *Authenticator) resolveToken(ctx huma.Context) (string, *apperr.Error) {
	if header := strings.TrimSpace(ctx.Header("Authorization")); header != "" {
		const prefix = "bearer "
		if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
			return "", nil
		}
		return strings.TrimSpace(header[len(prefix):]), nil
	}
	v, err := a.cookies.read(ctx.Header("Cookie"), ctx.Header("Sec-Fetch-Site"), a.cookies.AccessName())
	if err != nil {
		return "", asAppErr(err)
	}
	return v, nil
}

// RefreshCookie 는 리프레시 쿠키 값을 읽는다. 규칙은 액세스 쿠키와 같다 (Sec-Fetch-Site 확인).
func (a *Authenticator) RefreshCookie(cookieHeader, secFetchSite string) (string, error) {
	return a.cookies.read(cookieHeader, secFetchSite, a.cookies.RefreshName())
}

func asAppErr(err error) *apperr.Error {
	if e, ok := err.(*apperr.Error); ok { //nolint:errorlint // 이 패키지가 직접 만든 값만 온다
		return e
	}
	return apperr.Internal
}
