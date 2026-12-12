package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin ModelCandidateIntegrationTest·ModelFavoriteIntegrationTest 를 옮긴 것이다.
// Kotlin 은 FakeHuggingFaceClient 를 끼우지만, 여기서는 진짜 HTTP 클라이언트를 가짜 허깅페이스(testsupport.FakeHuggingFace)로 보낸다.

const refreshLockKey = "model-candidate:refresh-lock"

// savedTeam 은 회원이 만든 팀에서 그 회원의 역할을 role 로 둔다 (Kotlin savedTeam).
func (a testApp) savedTeam(t *testing.T, userID uuid.UUID, h []string, role string) uuid.UUID {
	t.Helper()
	teamID := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"t-`+uuid.NewString()[:8]+`"}`, h...)).ID)
	_, err := a.pool.Exec(t.Context(), `update tbl_team_membership set role = $3 where team_id = $1 and user_id = $2`, teamID, userID, role)
	require.NoError(t, err)
	return teamID
}

type catalogEnv struct {
	testApp
	hf *testsupport.FakeHuggingFace
}

func newCatalogEnv(t *testing.T) *catalogEnv {
	hf := testsupport.StartFakeHuggingFace()
	t.Cleanup(hf.Close)
	return &catalogEnv{testApp: newTestApp(t, map[string]string{"HUGGINGFACE_APIURL": hf.APIURL()}), hf: hf}
}

// reset 은 Kotlin @BeforeEach 처럼 가짜 허깅페이스와 잠금·후보를 비우고, 순위 밖 검증 모델(gpt-oss-120b)을 둔다.
func (e *catalogEnv) reset(t *testing.T) {
	e.hf.Reset()
	e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.Models["openai/gpt-oss-120b"] = testsupport.GptOss120b() })
	require.NoError(t, e.rdb.Client.Del(t.Context(), refreshLockKey).Err())
	_, err := e.pool.Exec(t.Context(), `delete from tbl_model_candidate; delete from tbl_model_favorite`)
	require.NoError(t, err)
}

func (e *catalogEnv) teamAdmin(t *testing.T) []string {
	id, h := e.user(t, "관리자", uuid.NewString()[:8]+"@example.com")
	e.savedTeam(t, id, h, "ADMIN")
	return h
}

func (e *catalogEnv) popular(models ...testsupport.FakeHFModel) {
	e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.Popular = models })
}

func (e *catalogEnv) refresh(t *testing.T, h []string) (int, map[string]any) {
	t.Helper()
	rec := e.do("POST", "/gpu/model-candidates/refresh", "", h...)
	return rec.Code, decode[map[string]any](t, rec)
}

func (e *catalogEnv) savedIDs(t *testing.T) []string {
	t.Helper()
	rows, err := e.pool.Query(t.Context(), `select model_id from tbl_model_candidate order by display_order`)
	require.NoError(t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		out = append(out, id)
	}
	return out
}

func (e *catalogEnv) collectedAt(t *testing.T, model string) (time.Time, *time.Time) {
	t.Helper()
	var at time.Time
	var previous *time.Time
	require.NoError(t, e.pool.QueryRow(t.Context(), `select collected_at, previous_collected_at from tbl_model_candidate where model_id = $1`, model).
		Scan(&at, &previous))
	return at, previous
}

// favorite 은 새 팀의 클러스터에 즐겨찾기를 하나 넣는다 (Kotlin favorite).
func (e *catalogEnv) favorite(t *testing.T, model string) {
	t.Helper()
	id, h := e.user(t, "즐겨찾기", uuid.NewString()[:8]+"@example.com")
	teamID := e.savedTeam(t, id, h, "ADMIN")
	clusterID := e.cluster(t, teamID, id, "c-"+uuid.NewString()[:8], "GENERIC", "default")
	_, err := e.pool.Exec(t.Context(), `insert into tbl_model_favorite (id, cluster_id, model_id, created_by, created_at, updated_at)
		values ($1, $2, $3, $4, now(), now())`, uuid.Must(uuid.NewV7()), clusterID, model, id)
	require.NoError(t, err)
}

func with(m testsupport.FakeHFModel, edit func(*testsupport.FakeHFModel)) testsupport.FakeHFModel {
	edit(&m)
	return m
}

func f64(v float64) *float64 { return &v }
func strp(v string) *string  { return &v }

func candidateIDs(body map[string]any) []string {
	out := []string{}
	for _, c := range body["candidates"].([]any) {
		out = append(out, c.(map[string]any)["id"].(string))
	}
	return out
}

func TestModelCandidates(t *testing.T) {
	e := newCatalogEnv(t)

	t.Run("갱신하면 허깅페이스 후보를 거르고 저장해 약속한 형태로 준다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(
			testsupport.HFModel("OBLITERATUS/gpt-oss-20b-obliterated"),
			with(testsupport.HFModel("Qwen/Qwen3-32B"), func(m *testsupport.FakeHFModel) {
				m.ParamsB, m.UsedStorageGB, m.WeightGB, m.License, m.Downloads = f64(32.8), f64(66), f64(66), strp("llama3.1"), 500
			}),
			with(testsupport.HFModel("KRAFTON/Raon-1-mini-preview"), func(m *testsupport.FakeHFModel) {
				m.ParamsB, m.Architecture, m.Gated, m.Downloads = f64(28.8), strp("Raon1MiniForCausalLM"), "auto", 10
			}),
			with(testsupport.GptOss120b(), func(m *testsupport.FakeHFModel) { m.Downloads = 900 }),
			with(testsupport.GptOss20b(), func(m *testsupport.FakeHFModel) { m.Downloads = 800 }),
		)
		status, body := e.refresh(t, admin)
		require.Equal(t, 200, status, body)
		assert.NotNil(t, body["generatedAt"])
		c := body["candidates"].([]any)
		require.Len(t, c, 4)
		assert.Equal(t, map[string]any{"id": "openai/gpt-oss-120b", "paramsB": 116.8, "sizeGb": 195.9, "weightGb": 65.2, "license": "apache-2.0",
			"licenseNote": nil, "gated": false, "vllmNative": true, "gpus": []any{"pro6000"}, "verified": true, "maxConcurrency": 8.0,
			"measuredGpu": "l40s", "measuredGpus": 4.0}, c[0])
		assert.Equal(t, map[string]any{"id": "openai/gpt-oss-20b", "paramsB": 20.9, "sizeGb": 41.4, "weightGb": 13.8, "license": "apache-2.0",
			"licenseNote": nil, "gated": false, "vllmNative": true, "gpus": []any{"l40s", "pro6000"}, "verified": true, "maxConcurrency": 32.0,
			"measuredGpu": "l40s", "measuredGpus": 1.0}, c[1])
		assert.Equal(t, map[string]any{"id": "Qwen/Qwen3-32B", "paramsB": 32.8, "sizeGb": 66.0, "weightGb": 66.0, "license": "llama3.1",
			"licenseNote": "조건 있음", "gated": false, "vllmNative": true, "gpus": []any{"pro6000"}, "verified": false, "maxConcurrency": nil,
			"measuredGpu": nil, "measuredGpus": nil}, c[2])
		assert.Equal(t, map[string]any{"id": "KRAFTON/Raon-1-mini-preview", "paramsB": 28.8, "sizeGb": nil, "weightGb": nil, "license": "apache-2.0",
			"licenseNote": nil, "gated": true, "vllmNative": false, "gpus": []any{}, "verified": false, "maxConcurrency": nil,
			"measuredGpu": nil, "measuredGpus": nil}, c[3])
	})

	t.Run("저장된 목록을 읽을 때는 허깅페이스를 부르지 않는다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b(), testsupport.HFModel("Qwen/Qwen3-32B"))
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		calls, _, _, _ := e.hf.Calls()
		rec := e.do("GET", "/gpu/model-candidates", "", admin...)
		require.Equal(t, 200, rec.Code)
		body := decode[map[string]any](t, rec)
		assert.NotNil(t, body["generatedAt"])
		assert.Equal(t, []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b", "Qwen/Qwen3-32B"}, candidateIDs(body))
		after, _, _, _ := e.hf.Calls()
		assert.Equal(t, calls, after)
	})

	t.Run("갱신은 원작자 회사마다 다운로드 순 목록을 50개씩 받는다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b())
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		_, authors, _, limit := e.hf.Calls()
		assert.Equal(t, []string{"Qwen", "deepseek-ai", "zai-org", "KRAFTON", "openai", "google", "mistralai", "meta-llama",
			"naver-hyperclovax", "LGAI-EXAONE", "kakaocorp", "skt", "upstage", "XiaomiMiMo", "MiniMaxAI", "moonshotai", "inclusionAI",
			"stepfun-ai", "baidu", "tencent", "nvidia", "microsoft", "ibm-granite", "allenai", "CohereLabs", "LiquidAI", "Nanbeige",
			"RecursiveSI", "reflection"}, authors)
		assert.Equal(t, 50, limit)
	})

	t.Run("한 회사 모델은 3개까지만 남기고 검증·즐겨찾기 모델은 따로 남긴다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.favorite(t, "Qwen/q-favorite")
		var models []testsupport.FakeHFModel
		for i := 1; i <= 5; i++ {
			models = append(models, with(testsupport.HFModel(fmt.Sprintf("Qwen/q-%d", i)), func(m *testsupport.FakeHFModel) { m.Downloads = int64(100 - i) }))
		}
		models = append(models, with(testsupport.HFModel("Qwen/q-favorite"), func(m *testsupport.FakeHFModel) { m.Downloads = 1 }),
			with(testsupport.HFModel("upstage/solar"), func(m *testsupport.FakeHFModel) { m.Downloads = 50 }), testsupport.GptOss20b())
		e.popular(models...)
		status, body := e.refresh(t, admin)
		require.Equal(t, 200, status, body)
		assert.Equal(t, []string{"Qwen/q-1", "upstage/solar", "openai/gpt-oss-20b", "openai/gpt-oss-120b", "Qwen/q-2", "Qwen/q-3", "Qwen/q-favorite"}, e.savedIDs(t))
	})

	t.Run("다운로드 순 목록에 없는 즐겨찾기 모델도 따로 받아 후보에 남긴다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.favorite(t, "Qwen/Qwen3-32B")
		e.popular(testsupport.GptOss20b())
		e.hf.Do(func(f *testsupport.FakeHuggingFace) {
			f.Models["Qwen/Qwen3-32B"] = testsupport.HFModel("Qwen/Qwen3-32B")
		})
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		assert.ElementsMatch(t, []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b", "Qwen/Qwen3-32B"}, e.savedIDs(t))
	})

	t.Run("순위 밖 즐겨찾기는 30개까지만 따로 받는다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		for i := 1; i <= 31; i++ {
			e.favorite(t, fmt.Sprintf("gone/model-%02d", i))
		}
		e.popular(testsupport.GptOss20b())
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		_, _, fetched, _ := e.hf.Calls()
		gone := 0
		for _, id := range fetched {
			if len(id) > 5 && id[:5] == "gone/" {
				gone++
			}
		}
		assert.Equal(t, 30, gone)
	})

	t.Run("허깅페이스에서 사라진 즐겨찾기 모델은 빼고 갱신은 성공한다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.favorite(t, "gone/model-70B")
		e.popular(testsupport.GptOss20b())
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		assert.ElementsMatch(t, []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b"}, e.savedIDs(t))
	})

	t.Run("아직 갱신한 적이 없으면 빈 목록을 준다", func(t *testing.T) {
		e.reset(t)
		_, h := e.user(t, "회원", uuid.NewString()[:8]+"@example.com")
		rec := e.do("GET", "/gpu/model-candidates", "", h...)
		require.Equal(t, 200, rec.Code)
		assert.Equal(t, map[string]any{"generatedAt": nil, "candidates": []any{}}, decode[map[string]any](t, rec))
		calls, _, _, _ := e.hf.Calls()
		assert.Zero(t, calls)
	})

	t.Run("다운로드 순 목록에서 빠진 검증 모델은 따로 받아 후보에 남긴다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.HFModel("Qwen/Qwen3-32B"))
		e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.Models["openai/gpt-oss-20b"] = testsupport.GptOss20b() })
		status, body := e.refresh(t, admin)
		require.Equal(t, 200, status, body)
		assert.Equal(t, []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b", "Qwen/Qwen3-32B"}, candidateIDs(body))
	})

	t.Run("다시 갱신하면 덮어쓰고 빠진 모델을 지우며 이전 수집 시각을 남긴다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b(), testsupport.HFModel("Qwen/Qwen3-32B"))
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		first, _ := e.collectedAt(t, "openai/gpt-oss-20b")
		e.popular(with(testsupport.HFModel("google/g-30B"), func(m *testsupport.FakeHFModel) { m.ParamsB, m.Downloads = f64(30), 2 }), testsupport.GptOss20b())
		require.NoError(t, e.rdb.Client.Del(t.Context(), refreshLockKey).Err())
		status, _ = e.refresh(t, admin)
		require.Equal(t, 200, status)
		assert.Equal(t, []string{"google/g-30B", "openai/gpt-oss-20b", "openai/gpt-oss-120b"}, e.savedIDs(t))
		at, previous := e.collectedAt(t, "openai/gpt-oss-20b")
		require.NotNil(t, previous)
		assert.True(t, previous.Equal(first))
		assert.True(t, at.After(first))
		_, previous = e.collectedAt(t, "google/g-30B")
		assert.Nil(t, previous)
	})

	t.Run("크기를 읽지 못한 후보가 있으면 저장하지 않는다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b(), testsupport.HFModel("Qwen/Qwen3-32B"))
		e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.Missing["Qwen/Qwen3-32B"] = true })
		status, _ := e.refresh(t, admin)
		assert.Equal(t, 502, status)
		assert.Empty(t, e.savedIDs(t))
	})

	t.Run("허깅페이스를 읽지 못하면 502 를 주고 저장된 목록을 그대로 둔다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b())
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		before, _ := e.collectedAt(t, "openai/gpt-oss-20b")
		e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.Failing = true })
		require.NoError(t, e.rdb.Client.Del(t.Context(), refreshLockKey).Err())
		status, body := e.refresh(t, admin)
		assert.Equal(t, 502, status)
		assert.Equal(t, "MODEL_CANDIDATES_REFRESH_FAILED", body["code"])
		after, _ := e.collectedAt(t, "openai/gpt-oss-20b")
		assert.True(t, after.Equal(before))
	})

	t.Run("빈 목록이 오면 저장된 목록을 지우지 않는다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b())
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		e.popular()
		require.NoError(t, e.rdb.Client.Del(t.Context(), refreshLockKey).Err())
		status, _ = e.refresh(t, admin)
		assert.Equal(t, 502, status)
		assert.Contains(t, e.savedIDs(t), "openai/gpt-oss-20b")
	})

	for name, setup := range map[string]func(){
		"검증된 모델이 규칙에 걸리면 갱신하지 않는다": func() {
			e.popular(with(testsupport.HFModel("openai/gpt-oss-20b"), func(m *testsupport.FakeHFModel) { m.License = strp("cc-by-nc-4.0") }))
		},
		"검증된 모델이 실측한 GPU 에 안 들어간다고 나오면 갱신하지 않는다": func() {
			e.popular(with(testsupport.HFModel("openai/gpt-oss-20b"), func(m *testsupport.FakeHFModel) { m.WeightGB = f64(40) }))
		},
		"여러 장에서 잰 검증 모델이 실측한 장수에도 안 들어가면 갱신하지 않는다": func() {
			e.popular(testsupport.GptOss20b())
			e.hf.Do(func(f *testsupport.FakeHuggingFace) {
				f.Models["openai/gpt-oss-120b"] = with(testsupport.HFModel("openai/gpt-oss-120b"), func(m *testsupport.FakeHFModel) {
					m.ParamsB, m.WeightGB = f64(116.8), f64(141)
				})
			})
		},
		"이름이 바뀐 검증 모델은 갱신하지 않는다": func() {
			e.popular(testsupport.HFModel("Qwen/Qwen3-32B"))
			e.hf.Do(func(f *testsupport.FakeHuggingFace) {
				f.Models["openai/gpt-oss-20b"] = testsupport.HFModel("openai/renamed")
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e.reset(t)
			admin := e.teamAdmin(t)
			setup()
			status, body := e.refresh(t, admin)
			assert.Equal(t, 502, status, body)
			assert.Equal(t, "MODEL_CANDIDATES_REFRESH_FAILED", body["code"])
			assert.Empty(t, e.savedIDs(t))
		})
	}

	t.Run("방금 갱신했으면 허깅페이스를 다시 부르지 않고 429 를 준다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b())
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		calls, _, _, _ := e.hf.Calls()
		status, body := e.refresh(t, admin)
		assert.Equal(t, 429, status)
		assert.Equal(t, "MODEL_CANDIDATES_REFRESH_TOO_SOON", body["code"])
		after, _, _, _ := e.hf.Calls()
		assert.Equal(t, calls, after)
	})

	t.Run("팀 관리자가 아니면 허깅페이스를 부르지 않고 갱신을 거부한다", func(t *testing.T) {
		e.reset(t)
		memberID, member := e.user(t, "팀원", uuid.NewString()[:8]+"@example.com")
		e.savedTeam(t, memberID, member, "MEMBER")
		_, noTeam := e.user(t, "팀 없음", uuid.NewString()[:8]+"@example.com")
		for _, h := range [][]string{member, noTeam} {
			status, body := e.refresh(t, h)
			assert.Equal(t, 403, status)
			assert.Equal(t, "NOT_TEAM_ADMIN", body["code"])
		}
		calls, _, _, _ := e.hf.Calls()
		assert.Zero(t, calls)
	})

	t.Run("갱신에 실패하면 바로 다시 시도할 수 있다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.Failing = true })
		status, _ := e.refresh(t, admin)
		require.Equal(t, 502, status)
		e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.Failing = false })
		e.popular(testsupport.GptOss20b())
		status, body := e.refresh(t, admin)
		require.Equal(t, 200, status, body)
		assert.Equal(t, "openai/gpt-oss-20b", candidateIDs(body)[0])
	})

	t.Run("갱신이 도는 동안에는 잠금을 쥐고 성공한 뒤부터 60초를 센다", func(t *testing.T) {
		e.reset(t)
		admin := e.teamAdmin(t)
		e.popular(testsupport.GptOss20b())
		var remaining time.Duration
		second := 0
		e.hf.Do(func(f *testsupport.FakeHuggingFace) {
			f.OnCall = func() {
				e.hf.Do(func(f *testsupport.FakeHuggingFace) { f.OnCall = nil })
				remaining = e.rdb.Client.TTL(t.Context(), refreshLockKey).Val()
				second = e.do("POST", "/gpu/model-candidates/refresh", "", admin...).Code
			}
		})
		status, _ := e.refresh(t, admin)
		require.Equal(t, 200, status)
		assert.Equal(t, 429, second)
		assert.Greater(t, remaining, 60*time.Second)
		ttl := e.rdb.Client.TTL(t.Context(), refreshLockKey).Val()
		assert.Greater(t, ttl, time.Duration(0))
		assert.LessOrEqual(t, ttl, 60*time.Second)
	})

	t.Run("로그인하지 않으면 조회도 갱신도 할 수 없다", func(t *testing.T) {
		e.reset(t)
		assert.Equal(t, 401, e.do("GET", "/gpu/model-candidates", "").Code)
		assert.Equal(t, 401, e.do("POST", "/gpu/model-candidates/refresh", "").Code)
		calls, _, _, _ := e.hf.Calls()
		assert.Zero(t, calls)
	})
}

func TestModelFavorites(t *testing.T) {
	a := newTestApp(t, nil)
	clusterOf := func(role string) (string, []string) {
		id, h := a.user(t, "회원", uuid.NewString()[:8]+"@example.com")
		teamID := a.savedTeam(t, id, h, role)
		return a.cluster(t, teamID, id, "c-"+uuid.NewString()[:8], "GENERIC", "default"), h
	}
	path := func(clusterID string) string { return "/clusters/" + clusterID + "/gpu/model-favorites" }
	models := func(t *testing.T, method, clusterID, body string, h []string) []any {
		t.Helper()
		rec := a.do(method, path(clusterID), body, h...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		return decode[map[string]any](t, rec)["models"].([]any)
	}

	t.Run("팀 Admin 은 즐겨찾기를 넣고 빼고, 같은 모델을 두 번 넣어도 하나다", func(t *testing.T) {
		clusterID, h := clusterOf("ADMIN")
		models(t, "PUT", clusterID, `{"model":"openai/gpt-oss-20b"}`, h)
		models(t, "PUT", clusterID, `{"model":"openai/gpt-oss-20b"}`, h)
		assert.Len(t, models(t, "PUT", clusterID, `{"model":"Qwen/Qwen3-32B"}`, h), 2)
		assert.Equal(t, []any{"openai/gpt-oss-20b"}, models(t, "DELETE", clusterID, `{"model":"Qwen/Qwen3-32B"}`, h))
		assert.Len(t, models(t, "DELETE", clusterID, `{"model":"Qwen/Qwen3-32B"}`, h), 1)
	})

	t.Run("즐겨찾기는 클러스터마다 따로다", func(t *testing.T) {
		first, h := clusterOf("ADMIN")
		var teamID, by uuid.UUID
		require.NoError(t, a.pool.QueryRow(t.Context(), `select team_id, registered_by from tbl_cluster where id = $1`, first).Scan(&teamID, &by))
		second := a.cluster(t, teamID, by, "second", "GENERIC", "default")
		models(t, "PUT", first, `{"model":"Qwen/Qwen3-32B"}`, h)
		assert.Empty(t, models(t, "GET", second, "", h))
	})

	t.Run("팀 구성원은 즐겨찾기를 볼 수 있지만 바꿀 수 없다", func(t *testing.T) {
		clusterID, h := clusterOf("MEMBER")
		assert.Equal(t, 200, a.do("GET", path(clusterID), "", h...).Code)
		st, code := a.errCode("PUT", path(clusterID), `{"model":"Qwen/Qwen3-32B"}`, h)
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{st, code})
		st, _ = a.errCode("DELETE", path(clusterID), `{"model":"Qwen/Qwen3-32B"}`, h)
		assert.Equal(t, 403, st)
	})

	t.Run("팀 구성원이 아니면 클러스터를 찾지 못한다", func(t *testing.T) {
		clusterID, _ := clusterOf("ADMIN")
		_, outsider := a.user(t, "남", uuid.NewString()[:8]+"@example.com")
		st, code := a.errCode("GET", path(clusterID), "", outsider)
		assert.Equal(t, [2]any{404, "NOT_FOUND"}, [2]any{st, code})
	})

	t.Run("허깅페이스 조직·이름 모양이 아니면 넣지 않는다", func(t *testing.T) {
		clusterID, h := clusterOf("ADMIN")
		rec := a.do("PUT", path(clusterID), `{"model":"no-slash"}`, h...)
		assert.Equal(t, 400, rec.Code)
		assert.Equal(t, "모델은 허깅페이스의 조직/이름 형식이어야 합니다.", decode[map[string]any](t, rec)["message"])
		rec = a.do("PUT", path(clusterID), `{"model":"a/`+strings.Repeat("x", 199)+`"}`, h...)
		assert.Equal(t, "모델 이름은 3자 이상 200자 이하여야 합니다.", decode[map[string]any](t, rec)["message"])
		st, code := a.errCode("PUT", path(clusterID), `{}`, h)
		assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{st, code})
		assert.Empty(t, models(t, "GET", clusterID, "", h))
	})
}
