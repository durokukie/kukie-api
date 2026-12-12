package testsupport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// FakeHuggingFace 는 허깅페이스 모델 API 흉내다 (Kotlin FakeHuggingFaceClient 를 HTTP 로).
// 서버의 HUGGINGFACE_APIURL 을 URL+"/api" 로 두면 두 서버(Kotlin·Go)가 같은 목록을 받는다.
type FakeHuggingFace struct {
	*httptest.Server

	mu sync.Mutex
	// Popular 는 다운로드 순 목록이다. 회사별로 부르면 그 회사 모델만 순서대로 준다.
	Popular []FakeHFModel
	// Models 는 다운로드 순 목록에 없어도 id 로 찾을 수 있는 모델이다. 값의 ID 가 키와 다르면 이름이 바뀐 것이다.
	Models map[string]FakeHFModel
	// Missing 은 목록에는 있어도 id 로 읽으면 404 인 모델이다.
	Missing map[string]bool
	// Failing 이면 모든 요청이 503 이다.
	Failing bool
	// OnCall 은 요청을 받는 순간 (잠금 밖에서) 부른다. 갱신이 도는 동안의 상태를 볼 때 쓴다.
	OnCall func()

	calls     int
	authors   []string
	fetched   []string
	lastLimit int
}

// FakeHFModel 은 Kotlin ModelCatalogFixture.model 의 값이다. 빈 칸은 응답에 넣지 않는다.
type FakeHFModel struct {
	ID                               string
	ParamsB, UsedStorageGB, WeightGB *float64
	License, Architecture            *string
	// Gated 는 "", "auto", "manual" (빈 값은 false).
	Gated     string
	Downloads int64
}

// HFModel 은 Kotlin fixture 의 기본값(21B, apache-2.0, LlamaForCausalLM)으로 모델을 만든다.
func HFModel(id string) FakeHFModel {
	p, l, a := 21.0, "apache-2.0", "LlamaForCausalLM"
	return FakeHFModel{ID: id, ParamsB: &p, License: &l, Architecture: &a}
}

// GptOss20b 는 Kotlin ModelCatalogFixture.gptOss20b 다.
func GptOss20b() FakeHFModel {
	m := HFModel("openai/gpt-oss-20b")
	m.ParamsB, m.UsedStorageGB, m.WeightGB, m.Architecture = ptr(20.914757184), ptr(41.4), ptr(13.8), ptr("GptOssForCausalLM")
	return m
}

// GptOss120b 는 Kotlin ModelCatalogFixture.gptOss120b 다.
func GptOss120b() FakeHFModel {
	m := HFModel("openai/gpt-oss-120b")
	m.ParamsB, m.UsedStorageGB, m.WeightGB, m.Architecture = ptr(116.829156672), ptr(195.9), ptr(65.2), ptr("GptOssForCausalLM")
	return m
}

func ptr[T any](v T) *T { return &v }

// StartFakeHuggingFace 를 띄운다. 끝나면 Close 한다.
func StartFakeHuggingFace() *FakeHuggingFace {
	f := &FakeHuggingFace{Models: map[string]FakeHFModel{}, Missing: map[string]bool{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// APIURL 은 서버 설정에 넣을 주소다.
func (f *FakeHuggingFace) APIURL() string { return f.URL + "/api" }

// Do 는 잠근 채로 fn 을 부른다.
func (f *FakeHuggingFace) Do(fn func(f *FakeHuggingFace)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// Reset 은 목록과 기록을 비운다.
func (f *FakeHuggingFace) Reset() {
	f.Do(func(f *FakeHuggingFace) {
		f.Popular, f.Models, f.Missing, f.Failing, f.OnCall = nil, map[string]FakeHFModel{}, map[string]bool{}, false, nil
		f.calls, f.authors, f.fetched, f.lastLimit = 0, nil, nil, 0
	})
}

// Calls 는 받은 요청 수, Authors 는 목록을 달라고 한 회사 계정(부른 순서), Fetched 는 단건으로 읽은 모델 id, LastLimit 은 마지막 limit 이다.
func (f *FakeHuggingFace) Calls() (calls int, authors, fetched []string, lastLimit int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]string{}, f.authors...), append([]string{}, f.fetched...), f.lastLimit
}

func (f *FakeHuggingFace) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	onCall := f.OnCall
	f.mu.Unlock()
	if onCall != nil {
		onCall()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/models")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if rest == "" {
		author := r.URL.Query().Get("author")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		f.authors = append(f.authors, author)
		f.lastLimit = limit
		if f.Failing {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		out := []any{}
		for _, m := range f.Popular {
			if len(out) < limit && strings.EqualFold(strings.SplitN(m.ID, "/", 2)[0], author) {
				out = append(out, m.json(false))
			}
		}
		write(out)
		return
	}
	id := strings.TrimPrefix(rest, "/")
	if u, err := url.PathUnescape(id); err == nil {
		id = u
	}
	id = strings.TrimSuffix(id, "/")
	f.fetched = append(f.fetched, id)
	if f.Failing || f.Missing[id] {
		w.WriteHeader(map[bool]int{true: http.StatusServiceUnavailable, false: http.StatusNotFound}[f.Failing])
		return
	}
	if m, ok := f.Models[id]; ok {
		write(m.json(true))
		return
	}
	for _, m := range f.Popular {
		if m.ID == id {
			write(m.json(true))
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

// json 은 허깅페이스 응답 한 건이다. 목록(detail=false)은 usedStorage 를 주지 않는다.
func (m FakeHFModel) json(detail bool) map[string]any {
	out := map[string]any{"id": m.ID, "likes": 10, "downloads": m.Downloads, "createdAt": "2026-10-01T00:00:00.000Z",
		"tags": []string{"transformers"}}
	if m.License != nil {
		out["tags"] = []string{"license:" + *m.License, "transformers"}
	}
	switch m.Gated {
	case "":
		out["gated"] = false
	default:
		out["gated"] = m.Gated
	}
	if m.ParamsB != nil {
		out["safetensors"] = map[string]any{"total": int64(*m.ParamsB * 1e9)}
	}
	config := map[string]any{"tokenizer_config": map[string]any{"chat_template": "{{ messages }}"}}
	if m.Architecture != nil {
		config["architectures"] = []string{*m.Architecture}
	}
	out["config"] = config
	siblings := []any{map[string]any{"rfilename": "config.json", "size": 1000}}
	if m.WeightGB != nil {
		siblings = append(siblings, map[string]any{"rfilename": "model.safetensors", "size": int64(*m.WeightGB * 1e9)})
	}
	out["siblings"] = siblings
	if detail && m.UsedStorageGB != nil {
		out["usedStorage"] = int64(*m.UsedStorageGB * 1e9)
	}
	return out
}
