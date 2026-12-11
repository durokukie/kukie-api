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
