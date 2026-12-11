# 핸들러 쓰는 법 (Echo + Huma)

라우터는 Echo, 작업(operation) 정의는 Huma 다. 도메인 핸들러는 전부 `huma.Register` 로 올린다.
그래야 `api/openapi.yaml` 에 저절로 들어간다.

```go
type GetTeamInput struct {
	TeamID uuid.UUID `path:"teamId"`
}

type GetTeamOutput struct {
	Body TeamResponse
}

huma.Register(api, huma.Operation{
	OperationID: "get-team",
	Method:      http.MethodGet,
	Path:        "/teams/{teamId}",
	Tags:        []string{"team"},
}, func(ctx context.Context, in *GetTeamInput) (*GetTeamOutput, error) { … })
```

## Kotlin 과 같게 하려고 지키는 것

- **오류는 `*httpapi.Error` 로 돌려준다.** `{"code","message"}` 모양이고, code·message·상태 코드는 Kotlin 의 `ErrorCode` 와 같게 한다.
  Huma 가 스스로 만드는 오류(검증 실패 422, 깨진 JSON 400 …)는 `errors.go` 가 Kotlin 모양으로 바꾼다 (422 → 400 `BAD_REQUEST`).
- **요청 본문 구조체에는 모르는 필드를 허용하는 줄을 넣는다.** Huma 는 기본으로 모르는 필드를 거절하지만, Kotlin(Jackson)은 무시한다.
  ```go
  Body struct {
  	_    struct{} `json:"-" additionalProperties:"true"`
  	Name string   `json:"name"`
  }
  ```
- **필수·선택**: Huma 는 `omitempty`(또는 `required:"false"`)가 없는 필드를 필수로 본다. Kotlin DTO 의 non-null 필드 = 필수, nullable(`?`) = 선택.
- **JSON 이름은 camelCase**(`teamId`, `updatedAt`). Kotlin 서버가 그렇게 주고, 화면 `api/member.ts` 가 받아서 바꾼다.
- **시간**: Kotlin 은 시간대 없는 `LocalDateTime`을 준다(끝에 `Z` 같은 시간대가 없다). Go `time.Time` 기본 JSON 은 시간대를 붙이므로, 2단계에서 Kotlin 실제 응답을 보고 같은 모양의 타입을 만든다.
- 응답에 `$schema` 필드가 붙지 않게 Huma 의 기본 hook 을 껐다 (`server.go`).

## OpenAPI 설명서

- `api/openapi.yaml`: 코드에서 뽑아 커밋한다. 핸들러를 바꾸면 `make openapi` 로 다시 만든다. 잊으면 `TestOpenAPIFile` 이 실패한다.
- `API_DOCS_ENABLED=true` 면 서버가 `/openapi.json`, `/openapi.yaml`, `/docs`(화면) 를 연다. Kotlin 처럼 dev·로컬에서만 켠다.

## 로그인이 필요한 작업

Kotlin 의 `@Authenticated` + `@AuthUser userId: UUID` 자리다.

```go
huma.Register(api, huma.Operation{
	...
	Security:    httpapi.Authenticated,                   // OpenAPI 에 "로그인 필요" 표시
	Middlewares: huma.Middlewares{h.authn.Required(api)}, // 실제 검사
}, func(ctx context.Context, in *Input) (*Output, error) {
	sub, ok := auth.UserFrom(ctx) // sub.UserID, sub.SessionID
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	...
})
```

`Required` 는 Kotlin `AuthenticationInterceptor` 와 같은 순서로 본다.

1. `Authorization` 헤더가 있으면 헤더만 본다. `Bearer ` 가 아니면 쿠키로 넘어가지 않고 401 `UNAUTHORIZED`.
2. 헤더가 없으면 액세스 쿠키(`__Host-kukie_access`, 로컬 `kukie_access`). 쿠키가 있는데 `Sec-Fetch-Site` 가 `same-origin`·`none` 이 아니면 403 `CROSS_SITE_COOKIE`.
3. 토큰이 만료면 401 `EXPIRED_TOKEN`, 깨졌거나 access 가 아니면 401 `INVALID_TOKEN`.
4. 통과하면 활성 사용자로 기록하고(1분에 한 번, Redis HyperLogLog) 핸들러로 간다.

## 팀 역할이 필요한 작업

Kotlin 의 `@TeamRoleRequired(TeamRole.ADMIN)` 자리다. 인증 미들웨어 **뒤에** 둔다.

```go
Middlewares: huma.Middlewares{h.authn.Required(api), h.guard.Require(api, team.RoleAdmin)},
```

경로에 `{teamId}` 가 있어야 한다. UUID 가 아니면 400, 그 팀 구성원이 아니면(팀이 없어도) 403 `NOT_TEAM_MEMBER`, 역할이 모자라면 403 `INSUFFICIENT_TEAM_ROLE`.

## 경로 구조체 끼워 넣기

여러 입력이 같은 경로 변수를 쓰면 구조체를 끼워 넣는다(임베딩). **끼워 넣는 타입은 대문자(공개)여야 한다.**
비공개 타입을 끼우면 reflection 이 안쪽 필드를 채우지 못해서 Huma 가 경로 값을 넣지 못한다(빈 문자열이 된다).

```go
type TeamPath struct {
	TeamID string `path:"teamId" format:"uuid"` // 경로 UUID 는 string + format:"uuid" 로 받고 핸들러에서 uuid.Parse
}

type updateTeamInput struct {
	TeamPath
	Body teamNameBody
}
```

## 시간 JSON

DB 의 `timestamp` 는 `jsontime.DateTime`(`"2026-12-12T01:23:45.123456"`), `time` 은 `jsontime.Time`(`"18:30:00"`)으로 내보낸다. Kotlin Jackson 과 같은 모양이다.

## 빈 목록

목록 응답은 `[]T{}` 로 시작한다. Go 의 nil 슬라이스는 JSON `null` 이 되는데, Kotlin 은 `[]` 를 준다.
