package llm

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin OssLlmTarget 의 규칙. 저장된 설정 > 환경 변수, 저장된 provider 가 OPENAI 면 끔, 읽지 못하면 환경 변수.
func TestTargetsCurrent(t *testing.T) {
	testsupport.SkipIfShort(t)
	rdb := testsupport.Redis(t).Client
	ctx := context.Background()
	env := Config{BaseURL: "http://env/v1", Model: "env-model"}
	targets := Targets{Redis: rdb, Config: env, Logger: slog.New(slog.DiscardHandler)}
	set := func(v string) { rdb.Set(ctx, settingsKey, v, 0) }

	assert.Equal(t, &Target{"http://env/v1", "env-model"}, targets.Current(ctx), "저장된 값이 없으면 환경 변수")
	assert.Nil(t, Targets{Redis: rdb, Logger: targets.Logger}.Current(ctx), "환경 변수도 없으면 꺼짐")

	set(`{"provider":"OSS","baseUrl":"http://saved/v1","model":"saved-model"}`)
	assert.Equal(t, &Target{"http://saved/v1", "saved-model"}, targets.Current(ctx))

	set(`{"provider":"OSS","model":"saved-model"}`)
	assert.Equal(t, &Target{"http://env/v1", "saved-model"}, targets.Current(ctx), "빈 칸은 환경 변수로 채운다")

	set(`{"provider":"OSS","model":"saved-model"}`)
	assert.Nil(t, Targets{Redis: rdb, Logger: targets.Logger}.Current(ctx), "채워도 주소가 없으면 꺼짐")

	set(`{"provider":"OPENAI"}`)
	assert.Nil(t, targets.Current(ctx), "원래 모델만 쓰기로 저장됐으면 꺼짐")

	for _, broken := range []string{`not json`, `{"provider":"GEMINI"}`} {
		set(broken)
		assert.Equal(t, &Target{"http://env/v1", "env-model"}, targets.Current(ctx), "읽지 못하면 환경 변수: "+broken)
	}
}
