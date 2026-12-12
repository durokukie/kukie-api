package modelcatalog

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin ModelCandidateRulesTest 를 옮긴 것이다. fixture 는 Kotlin ModelCatalogFixture 다.

type fixture struct {
	paramsB, usedStorageGb, weightGb *float64
	license, architecture            *string
	gated                            GatedAccess
	downloads                        int64
}

func f64(v float64) *float64 { return &v }
func str(v string) *string   { return &v }

// model 은 Kotlin ModelCatalogFixture.model 이다. 기본값: 21B, apache-2.0, LlamaForCausalLM.
func model(id string, opts ...func(*fixture)) HuggingFaceModel {
	f := fixture{paramsB: f64(21), license: str("apache-2.0"), architecture: str("LlamaForCausalLM"), gated: GatedNone}
	for _, o := range opts {
		o(&f)
	}
	bytes := func(v *float64) *int64 {
		if v == nil {
			return nil
		}
		b := int64(*v * 1e9)
		return &b
	}
	m := HuggingFaceModel{ID: id, TotalParams: bytes(f.paramsB), UsedStorageBytes: bytes(f.usedStorageGb), WeightBytes: bytes(f.weightGb),
		Architectures: []string{}, Tags: []string{}, Gated: f.gated, Likes: 10, CreatedAt: str("2026-10-01T00:00:00.000Z"),
		Downloads: f.downloads, HasChatTemplate: true}
	if f.architecture != nil {
		m.Architectures = []string{*f.architecture}
	}
	if f.license != nil {
		m.Tags = append(m.Tags, "license:"+*f.license)
	}
	m.Tags = append(m.Tags, "transformers")
	return m
}

func params(v *float64) func(*fixture)   { return func(f *fixture) { f.paramsB = v } }
func weight(v *float64) func(*fixture)   { return func(f *fixture) { f.weightGb = v } }
func storage(v float64) func(*fixture)   { return func(f *fixture) { f.usedStorageGb = &v } }
func license(v *string) func(*fixture)   { return func(f *fixture) { f.license = v } }
func arch(v *string) func(*fixture)      { return func(f *fixture) { f.architecture = v } }
func gated(v GatedAccess) func(*fixture) { return func(f *fixture) { f.gated = v } }
func downloads(v int64) func(*fixture)   { return func(f *fixture) { f.downloads = v } }

func gptOss120b() HuggingFaceModel {
	return model("openai/gpt-oss-120b", params(f64(116.829156672)), storage(195.9), weight(f64(65.2)), arch(str("GptOssForCausalLM")))
}

func keptOne(t *testing.T, m HuggingFaceModel) CollectedModel {
	t.Helper()
	s := selectModels([]HuggingFaceModel{m})
	require.Len(t, s.Kept, 1, s.Dropped)
	return s.Kept[0]
}

func idList(models []CollectedModel) []string {
	out := []string{}
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

// trendingFixture 는 2026-11-03 트렌딩 50개다. 그날은 템플릿 칸을 받지 않아 픽스처에 없다. 템플릿 규칙은 따로 본다.
func trendingFixture(t *testing.T) []HuggingFaceModel {
	t.Helper()
	raw, err := os.ReadFile("testdata/trending-2026-11-03.json")
	require.NoError(t, err)
	var entries []modelEntry
	require.NoError(t, json.Unmarshal(raw, &entries))
	out := []HuggingFaceModel{}
	for _, e := range entries {
		m, err := e.model()
		require.NoError(t, err)
		m.HasChatTemplate = true
		out = append(out, m)
	}
	return out
}

func TestSelect(t *testing.T) {
	t.Run("2026-11-03 트렌딩 50개에서 원작자의 범위 안 모델 셋만 남는다", func(t *testing.T) {
		listing := trendingFixture(t)
		s := selectModels(listing)
		assert.Len(t, listing, 50)
		assert.Equal(t, []string{"Nanbeige/Nanbeige4.3-33B", "RecursiveSI/flint", "openai/gpt-oss-120b"}, idList(s.Kept))
		assert.Len(t, s.Dropped, 47)
	})
	t.Run("그날 상위 15개의 재업로드와 소형 모델이 걸러진다", func(t *testing.T) {
		dropped := selectModels(trendingFixture(t)).Dropped
		for id, reason := range map[string]string{
			"OBLITERATUS/DeepSeek-V4.1-Flash-1017-obliterated":     "원작자 아님",
			"ISTA-DASLab/DeepSeek-V4.1-Flash-1017-GSQ-RCO-GGUF":    "원작자 아님",
			"AtomicChat/LFM3-1.7B-Uncensored-GGUF":                 "원작자 아님",
			"orcarouter/DeepSeek-V4.1-Flash-1017-abliterated-GGUF": "원작자 아님",
			"dealignai/GLM-5.3-CYBERSECURITY-FP8":                  "원작자 아님",
			"LiquidAI/LFM3-1.7B":                                   "크기 1.7B",
			"LiquidAI/LFM3-1.7B-GGUF":                              "변형 이름 (GGUF)",
			"XHToken/Spark-X2.6-4B":                                "원작자 아님",
			"nvidia/NVIDIA-Nemotron-3.5-Bolt-E4B-4GB":              "파라미터 수 없음",
			"zai-org/GLM-5.3":                                      "크기 753.3B",
			"inclusionAI/Ling-3.1-flash-1019":                      "크기 572.1B",
			"meta-llama/Llama-3.1-8B-Instruct":                     "크기 8.0B",
		} {
			assert.True(t, strings.HasPrefix(dropped[id], reason), "%s: %s", id, dropped[id])
		}
	})
	t.Run("후보에 파라미터 수와 라이선스와 vLLM 지원을 담는다", func(t *testing.T) {
		var c CollectedModel
		for _, k := range selectModels(trendingFixture(t)).Kept {
			if k.ID == "openai/gpt-oss-120b" {
				c = k
			}
		}
		assert.Equal(t, 116.8, c.ParamsB)
		assert.Nil(t, c.SizeGb)
		assert.Equal(t, "GptOssForCausalLM", c.Architecture)
		assert.Equal(t, "apache-2.0", c.License)
		assert.Nil(t, c.LicenseNote)
		assert.Equal(t, VllmUpstream, c.VllmSupport)
		assert.Equal(t, GatedNone, c.Gated)
		assert.Equal(t, time.Date(2025, 8, 4, 0, 0, 0, 0, time.UTC), *c.RegisteredOn)
	})
	t.Run("크기 범위 밖이면 버린다", func(t *testing.T) {
		for _, p := range []float64{19.9, 130.1} {
			s := selectModels([]HuggingFaceModel{model("openai/m", params(f64(p)))})
			assert.Empty(t, s.Kept)
			assert.True(t, strings.HasPrefix(s.Dropped["openai/m"], "크기"))
		}
	})
	t.Run("원작자 계정이라도 변형 이름이면 버린다", func(t *testing.T) {
		for _, v := range []string{"GGUF", "abliterated", "Uncensored", "AWQ", "mlx"} {
			s := selectModels([]HuggingFaceModel{model("Qwen/Qwen3.8-27B-" + v)})
			assert.Empty(t, s.Kept)
			assert.True(t, strings.HasPrefix(s.Dropped["Qwen/Qwen3.8-27B-"+v], "변형 이름"))
		}
	})
	t.Run("칸보다 긴 값이 있는 모델은 버려 갱신이 실패하지 않게 한다", func(t *testing.T) {
		s := selectModels([]HuggingFaceModel{
			model("openai/long-license", license(str(strings.Repeat("x", maxLicenseLength+1)))),
			model("openai/long-architecture", arch(str(strings.Repeat("x", maxArchitectureLength+1)))),
			model("openai/" + strings.Repeat("x", maxModelIDLength)),
			model("openai/ok"),
		})
		assert.Equal(t, []string{"openai/ok"}, idList(s.Kept))
		for _, reason := range s.Dropped {
			assert.Equal(t, "저장할 수 없는 긴 값", reason)
		}
	})
	t.Run("같은 모델이 두 번 오면 한 번만 남긴다", func(t *testing.T) {
		assert.Equal(t, []string{"openai/m"}, idList(selectModels([]HuggingFaceModel{model("openai/m"), model("openai/m")}).Kept))
	})
	t.Run("계정 없는 모델 id 는 버린다", func(t *testing.T) {
		s := selectModels([]HuggingFaceModel{model("google"), model("gpt2")})
		assert.Empty(t, s.Kept)
		assert.True(t, strings.HasPrefix(s.Dropped["google"], "원작자 아님"))
	})
	t.Run("원작자가 올린 FP8 은 남긴다", func(t *testing.T) {
		assert.Equal(t, VllmUpstream, keptOne(t, model("Qwen/Qwen3.8-27B-FP8", arch(str("Qwen3_5ForConditionalGeneration")))).VllmSupport)
	})
	t.Run("원작자 계정은 대소문자를 가리지 않는다", func(t *testing.T) {
		assert.Equal(t, "qwen/Qwen3-32B", keptOne(t, model("qwen/Qwen3-32B")).ID)
	})
	t.Run("비상업 라이선스는 버린다", func(t *testing.T) {
		for _, l := range []string{"cc-by-nc-4.0", "cc-by-nc-sa-4.0", "exaone", "nvidia-research"} {
			s := selectModels([]HuggingFaceModel{model("openai/m", license(str(l)))})
			assert.Empty(t, s.Kept)
			assert.Equal(t, "비상업 라이선스 ("+l+")", s.Dropped["openai/m"])
		}
	})
	t.Run("라이선스 조건을 나눈다", func(t *testing.T) {
		type pair struct {
			license string
			note    *string
		}
		var got []pair
		for _, l := range []*string{str("apache-2.0"), str("mit"), str("llama3.1"), str("gemma"), str("other"), nil} {
			c := keptOne(t, model("openai/m", license(l)))
			got = append(got, pair{c.License, c.LicenseNote})
		}
		assert.Equal(t, []pair{{"apache-2.0", nil}, {"mit", nil}, {"llama3.1", str("조건 있음")}, {"gemma", str("조건 있음")},
			{"other", str("확인 필요")}, {"?", str("확인 필요")}}, got)
	})
	t.Run("공식 vLLM 과 포크 표에 있는 구조만 남기고 지원을 나눈다", func(t *testing.T) {
		assert.Equal(t, VllmUpstream, keptOne(t, model("openai/m", arch(str("LlamaForCausalLM")))).VllmSupport)
		assert.Equal(t, VllmFork, keptOne(t, model("openai/m", arch(str("Raon1MiniForCausalLM")))).VllmSupport)
	})
	t.Run("vLLM 지원 목록에 없거나 구조를 모르는 모델은 뺀다", func(t *testing.T) {
		s := selectModels([]HuggingFaceModel{model("openai/new", arch(str("Glm5NextForConditionalGeneration"))), model("openai/unknown", arch(nil))})
		assert.Empty(t, s.Kept)
		assert.Equal(t, map[string]string{"openai/new": "vLLM 지원 목록에 없는 구조 (Glm5NextForConditionalGeneration)",
			"openai/unknown": "vLLM 지원 목록에 없는 구조 (모름)"}, s.Dropped)
	})
	t.Run("채팅 템플릿이 없는 모델은 뺀다", func(t *testing.T) {
		m := model("meta-llama/Meta-Llama-3-70B")
		m.HasChatTemplate = false
		s := selectModels([]HuggingFaceModel{m})
		assert.Empty(t, s.Kept)
		assert.Equal(t, map[string]string{"meta-llama/Meta-Llama-3-70B": "채팅 템플릿 없음"}, s.Dropped)
	})
	t.Run("이름에 Base 나 pretrained 가 붙은 사전학습 모델은 템플릿이 있어도 뺀다", func(t *testing.T) {
		s := selectModels([]HuggingFaceModel{model("baidu/ERNIE-4.5-21B-A3B-Base-PT"), model("moonshotai/Kimi-Linear-48B-A3B-Base"),
			model("upstage/solar-pro-preview-pretrained"), model("Qwen/Qwen3-32B"), model("openai/database-chat")})
		assert.Equal(t, []string{"Qwen/Qwen3-32B", "openai/database-chat"}, idList(s.Kept))
		assert.Equal(t, map[string]string{"baidu/ERNIE-4.5-21B-A3B-Base-PT": "사전학습 모델 이름 (Base)",
			"moonshotai/Kimi-Linear-48B-A3B-Base": "사전학습 모델 이름 (Base)", "upstage/solar-pro-preview-pretrained": "사전학습 모델 이름 (pretrained)"}, s.Dropped)
	})
	t.Run("gated 를 그대로 담는다", func(t *testing.T) {
		assert.Equal(t, GatedManual, keptOne(t, model("KRAFTON/Raon-1-mini-preview", gated(GatedManual))).Gated)
	})
}

func TestRepoFiles(t *testing.T) {
	t.Run("파일 크기로 내려받을 크기와 가중치 크기를 채운다", func(t *testing.T) {
		filled := withRepoFiles(keptOne(t, model("openai/gpt-oss-20b")), model("openai/gpt-oss-20b", storage(41.44), weight(f64(13.84))))
		assert.Equal(t, 41.4, *filled.SizeGb)
		assert.Equal(t, 13.8, *filled.WeightGb)
	})
	t.Run("가중치 크기로 들어가는 GPU 를 정한다", func(t *testing.T) {
		c := keptOne(t, model("openai/m"))
		var fits [][]string
		for _, w := range []float64{13.8, 35.0, 35.1, 66.2, 73.0, 79.6} {
			fits = append(fits, withRepoFiles(c, model("openai/m", weight(f64(w)))).FitsGpus)
		}
		assert.Equal(t, [][]string{{"l40s", "pro6000"}, {"l40s", "pro6000"}, {"pro6000"}, {"pro6000"}, {"pro6000"}, {}}, fits)
	})
	t.Run("가중치 크기를 모르면 들어가는 GPU 가 없다", func(t *testing.T) {
		filled := withRepoFiles(keptOne(t, model("openai/m")), model("openai/m", weight(nil)))
		assert.Empty(t, filled.FitsGpus)
		assert.Nil(t, filled.WeightGb)
	})
	t.Run("fitsGpus 는 여러 장 모델에도 1장 기준 그대로다", func(t *testing.T) {
		filled := withRepoFiles(keptOne(t, model("openai/gpt-oss-120b", params(f64(116.8)))), gptOss120b())
		assert.Equal(t, []string{"pro6000"}, filled.FitsGpus)
	})
}

func TestVerifiedModels(t *testing.T) {
	t.Run("검증된 모델은 L40S 1장 동시 32 인 gpt-oss-20b 와 4장 동시 8 인 gpt-oss-120b 다", func(t *testing.T) {
		assert.Equal(t, []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b"}, verifiedOrder)
		assert.Equal(t, VerifiedModel{GPU: "l40s", GPUs: 1, MaxConcurrency: 32, MeasuredOn: "2026-10-25"}, verifiedModels["openai/gpt-oss-20b"])
		assert.Equal(t, VerifiedModel{GPU: "l40s", GPUs: 4, MaxConcurrency: 8, MeasuredOn: "2026-11-04"}, verifiedModels["openai/gpt-oss-120b"])
	})
	t.Run("실측한 장수에 들어가는지는 GPU 1장 크기에 장수를 곱해 본다", func(t *testing.T) {
		v := VerifiedModel{GPU: "l40s", MaxConcurrency: 8, MeasuredOn: "2026-11-04", GPUs: 4}
		c := keptOne(t, model("openai/gpt-oss-120b", params(f64(116.8))))
		with := func(w *float64) CollectedModel { c.WeightGb = w; return c }
		assert.True(t, fitsMeasured(with(f64(140.0)), v))
		assert.False(t, fitsMeasured(with(f64(140.1)), v))
		assert.False(t, fitsMeasured(with(nil), v))
		unknown := v
		unknown.GPU = "unknown"
		assert.False(t, fitsMeasured(with(f64(10.0)), unknown))
	})
}

func TestSpreadAuthors(t *testing.T) {
	kept := func(models ...HuggingFaceModel) []CollectedModel { return selectModels(models).Kept }
	t.Run("회사마다 다운로드가 많은 앞 몇 개만 남기고 등수끼리 다운로드 순으로 섞는다", func(t *testing.T) {
		models := kept(model("Qwen/q-a", downloads(900)), model("Qwen/q-b", downloads(800)), model("Qwen/q-c", downloads(700)),
			model("upstage/u-a", downloads(50)), model("kakaocorp/k-a", downloads(300)), model("kakaocorp/k-b", downloads(10)))
		assert.Equal(t, []string{"Qwen/q-a", "kakaocorp/k-a", "upstage/u-a", "Qwen/q-b", "kakaocorp/k-b"}, idList(spreadAuthors(models, 2, nil)))
	})
	t.Run("검증·즐겨찾기 모델은 회사별 수에 넣지 않고 늘 남긴다", func(t *testing.T) {
		models := kept(model("Qwen/q-a", downloads(900)), model("Qwen/q-b", downloads(800)), model("Qwen/q-favorite", downloads(5)))
		assert.Equal(t, []string{"Qwen/q-a", "Qwen/q-favorite"}, idList(spreadAuthors(models, 1, map[string]bool{"Qwen/q-favorite": true})))
	})
	t.Run("다운로드 1등이 즐겨찾기여도 다른 후보의 등수를 밀어내지 않는다", func(t *testing.T) {
		models := kept(model("Qwen/q-favorite", downloads(900)), model("Qwen/q-a", downloads(800)), model("upstage/u-a", downloads(100)))
		assert.Equal(t, []string{"Qwen/q-favorite", "Qwen/q-a", "upstage/u-a"}, idList(spreadAuthors(models, 1, map[string]bool{"Qwen/q-favorite": true})))
	})
	t.Run("회사 계정 대소문자가 달라도 한 회사로 센다", func(t *testing.T) {
		models := kept(model("Qwen/q-a", downloads(9)), model("qwen/q-b", downloads(1)))
		assert.Equal(t, []string{"Qwen/q-a"}, idList(spreadAuthors(models, 1, nil)))
	})
}

func TestJavaDouble(t *testing.T) {
	assert.Equal(t, "8.0", javaDouble(8))
	assert.Equal(t, "753.3", javaDouble(753.3))
	assert.Equal(t, "1.7", javaDouble(oneDecimal(1.728801536)))
}
