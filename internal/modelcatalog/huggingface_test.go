package modelcatalog

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin RestHuggingFaceClientTest 를 옮긴 것이다. MockRestServiceServer 대신 httptest 서버가 받은 요청을 본다.

type hfCall struct {
	path, rawQuery, authorization string
}

func hfServer(t *testing.T, status int, body string) (*RestHuggingFace, *[]hfCall) {
	t.Helper()
	var calls []hfCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, hfCall{r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization")})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return NewRestHuggingFace(srv.URL+"/api", "", slog.New(slog.NewTextHandler(io.Discard, nil))), &calls
}

const listing = `[
  {"id": "KRAFTON/Raon-1-mini-preview", "likes": 12, "downloads": 1234567, "gated": "auto", "createdAt": "2026-10-01T00:00:00.000Z",
   "tags": ["license:apache-2.0", "transformers"], "usedStorage": 60000000000,
   "safetensors": {"parameters": {"BF16": 28800000000}, "total": 28800000000},
   "config": {"architectures": ["Raon1MiniForCausalLM"], "model_type": "raon", "tokenizer_config": {"chat_template": [{"name": "default", "template": "{{ x }}"}]}},
   "trendingScore": 3},
  {"id": "meta-llama/Llama-3.3-70B", "gated": "manual", "siblings": [{"rfilename": "chat_template.jinja"}, {"rfilename": "model.safetensors"}]},
  {"id": "openai/no-metadata", "gated": false}
]`

func TestHuggingFacePopular(t *testing.T) {
	t.Run("회사 계정의 다운로드 순 목록을 받아 필요한 칸을 읽는다", func(t *testing.T) {
		hf, calls := hfServer(t, 200, listing)
		models, err := hf.FetchPopular(context.Background(), "KRAFTON", 50)
		require.NoError(t, err)
		c := (*calls)[0]
		assert.Equal(t, "/api/models", c.path)
		for _, q := range []string{"author=KRAFTON", "pipeline_tag=text-generation", "sort=downloads", "direction=-1", "limit=50", "safetensors", "siblings"} {
			assert.Contains(t, c.rawQuery, q)
		}
		assert.NotContains(t, c.rawQuery, "usedStorage")
		assert.Empty(t, c.authorization)

		auto, manual, open := models[0], models[1], models[2]
		assert.Equal(t, "KRAFTON/Raon-1-mini-preview", auto.ID)
		assert.Equal(t, int64(28_800_000_000), *auto.TotalParams)
		assert.Equal(t, int64(60_000_000_000), *auto.UsedStorageBytes)
		assert.Equal(t, []string{"Raon1MiniForCausalLM"}, auto.Architectures)
		assert.Equal(t, []string{"license:apache-2.0", "transformers"}, auto.Tags)
		assert.Equal(t, GatedAuto, auto.Gated)
		assert.Equal(t, 12, auto.Likes)
		assert.Equal(t, int64(1_234_567), auto.Downloads)
		assert.Equal(t, "2026-10-01T00:00:00.000Z", *auto.CreatedAt)
		assert.Equal(t, GatedManual, manual.Gated)
		assert.Equal(t, GatedNone, open.Gated)
		assert.Nil(t, open.TotalParams)
		assert.Nil(t, open.UsedStorageBytes)
		assert.Empty(t, open.Architectures)
		assert.Equal(t, 0, open.Likes)
		assert.True(t, auto.HasChatTemplate)
		assert.True(t, manual.HasChatTemplate)
		assert.False(t, open.HasChatTemplate)
		assert.Equal(t, int64(0), open.Downloads)
	})
	t.Run("설정한 토큰을 Bearer 로 보내고 빈 토큰은 보내지 않는다", func(t *testing.T) {
		hf, calls := hfServer(t, 200, "[]")
		hf.token = "hf_test_token"
		_, err := hf.FetchPopular(context.Background(), "KRAFTON", 50)
		require.NoError(t, err)
		hf.token = ""
		_, err = hf.FetchPopular(context.Background(), "KRAFTON", 50)
		require.NoError(t, err)
		assert.Equal(t, "Bearer hf_test_token", (*calls)[0].authorization)
		assert.Empty(t, (*calls)[1].authorization)
	})
	t.Run("호출 제한이나 서버 오류면 갱신 실패로 알린다", func(t *testing.T) {
		for _, status := range []int{429, 503} {
			hf, _ := hfServer(t, status, "")
			_, err := hf.FetchPopular(context.Background(), "KRAFTON", 50)
			assert.ErrorIs(t, err, errRefresh)
		}
	})
	t.Run("응답이 깨졌으면 갱신 실패로 알린다", func(t *testing.T) {
		hf, _ := hfServer(t, 200, "<html>")
		_, err := hf.FetchPopular(context.Background(), "KRAFTON", 50)
		assert.ErrorIs(t, err, errRefresh)
	})
	t.Run("칸의 타입이 다르거나 id 가 없으면 갱신 실패로 알린다", func(t *testing.T) {
		for _, body := range []string{`[{"id": "openai/m", "likes": "많음"}]`, `[{"likes": 1}]`} {
			hf, _ := hfServer(t, 200, body)
			_, err := hf.FetchPopular(context.Background(), "KRAFTON", 50)
			assert.ErrorIs(t, err, errRefresh, body)
		}
	})
}

func siblings(files ...any) string {
	var entries []string
	for i := 0; i < len(files); i += 2 {
		entries = append(entries, fmt.Sprintf(`{"rfilename": %q, "size": %d000000000}`, files[i], files[i+1]))
	}
	return `{"id": "m/m", "siblings": [` + strings.Join(entries, ",") + `]}`
}

func TestHuggingFaceModel(t *testing.T) {
	t.Run("모델 하나를 id 로 받을 때는 레포 크기와 루트의 가중치 파일 크기까지 받는다", func(t *testing.T) {
		hf, calls := hfServer(t, 200, `{"id": "openai/gpt-oss-20b", "gated": false, "usedStorage": 41400000000, "siblings": [
			{"rfilename": "model-00001.safetensors", "size": 9000000000}, {"rfilename": "model-00002.safetensors", "size": 4800000000},
			{"rfilename": "original/model.safetensors", "size": 13800000000}, {"rfilename": "config.json", "size": 1000}]}`)
		m, err := hf.FetchModel(context.Background(), "openai/gpt-oss-20b")
		require.NoError(t, err)
		c := (*calls)[0]
		assert.Equal(t, "/api/models/openai/gpt-oss-20b", c.path)
		assert.Contains(t, c.rawQuery, "usedStorage")
		assert.Contains(t, c.rawQuery, "siblings")
		assert.Contains(t, c.rawQuery, "blobs=true")
		assert.Equal(t, "openai/gpt-oss-20b", m.ID)
		assert.Equal(t, int64(41_400_000_000), *m.UsedStorageBytes)
		assert.Equal(t, int64(13_800_000_000), *m.WeightBytes)
	})
	t.Run("가중치를 consolidated 와 model 두 벌로 올린 레포는 한 벌만 더한다", func(t *testing.T) {
		hf, _ := hfServer(t, 200, siblings("consolidated.safetensors", 48, "model-00001-of-00002.safetensors", 24, "model-00002-of-00002.safetensors", 24))
		m, err := hf.FetchModel(context.Background(), "mistralai/Mistral-Small")
		require.NoError(t, err)
		assert.Equal(t, int64(48_000_000_000), *m.WeightBytes)
	})
	t.Run("consolidated 만 있거나 이름이 다른 조각이면 그대로 더한다", func(t *testing.T) {
		hf, _ := hfServer(t, 200, siblings("consolidated-00001-of-00002.safetensors", 5, "consolidated-00002-of-00002.safetensors", 5))
		m, err := hf.FetchModel(context.Background(), "mistralai/Large")
		require.NoError(t, err)
		assert.Equal(t, int64(10_000_000_000), *m.WeightBytes)
		hf, _ = hfServer(t, 200, siblings("layers-0.safetensors", 10, "layers-1.safetensors", 20))
		m, err = hf.FetchModel(context.Background(), "Qwen/Layers")
		require.NoError(t, err)
		assert.Equal(t, int64(30_000_000_000), *m.WeightBytes)
	})
	t.Run("슬래시 없는 id 도 예외 없이 부른다", func(t *testing.T) {
		hf, calls := hfServer(t, 404, "")
		_, err := hf.FetchModel(context.Background(), "gpt2")
		assert.ErrorIs(t, err, errRefresh)
		assert.Equal(t, "/api/models/gpt2/", (*calls)[0].path)
	})
	t.Run("네트워크 오류면 갱신 실패로 알린다", func(t *testing.T) {
		hf := NewRestHuggingFace("http://127.0.0.1:1/api", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
		_, err := hf.FetchModel(context.Background(), "openai/m")
		assert.ErrorIs(t, err, errRefresh)
	})
}
