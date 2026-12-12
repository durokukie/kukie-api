// Package modelcatalog 는 GPU 화면의 모델 후보(허깅페이스에서 거른 목록)와 클러스터별 즐겨찾기다 (Kotlin modelcatalog).
package modelcatalog

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// GatedAccess 는 허깅페이스 gated 값이다 (Kotlin GatedAccess).
type GatedAccess string

// 허깅페이스 gated 값
const (
	GatedNone   GatedAccess = "NONE"
	GatedAuto   GatedAccess = "AUTO"
	GatedManual GatedAccess = "MANUAL"
)

// VllmSupport 는 vLLM 이 그 구조를 띄울 수 있는지다 (Kotlin VllmSupport).
type VllmSupport string

// vLLM 지원
const (
	VllmUpstream VllmSupport = "UPSTREAM"
	VllmFork     VllmSupport = "FORK"
	VllmUnknown  VllmSupport = "UNKNOWN"
)

// HuggingFaceModel 은 허깅페이스 API 가 주는 값 가운데 거르기에 쓰는 칸이다 (Kotlin HuggingFaceModel).
type HuggingFaceModel struct {
	ID               string
	TotalParams      *int64
	UsedStorageBytes *int64
	// WeightBytes 는 레포 루트의 safetensors 파일 크기 합이다. 파일 정보를 받지 않았거나 파일이 없으면 nil.
	WeightBytes   *int64
	Architectures []string
	Tags          []string
	Gated         GatedAccess
	Likes         int
	CreatedAt     *string
	// Downloads 는 최근 30일 다운로드 수다. 회사가 다른 후보끼리 순서를 정할 때만 쓴다.
	Downloads int64
	// HasChatTemplate 은 tokenizer_config.json 의 chat_template 이나 루트의 chat_template 파일이 있는지다.
	HasChatTemplate bool
}

// CollectedModel 은 거른 뒤 저장할 후보다 (Kotlin CollectedModel).
type CollectedModel struct {
	ID           string
	ParamsB      float64
	SizeGb       *float64
	WeightGb     *float64
	Architecture string
	License      string
	LicenseNote  *string
	VllmSupport  VllmSupport
	Gated        GatedAccess
	FitsGpus     []string
	Likes        int
	RegisteredOn *time.Time
	Downloads    int64
}

// ModelSelection 은 select 의 결과다. Dropped 는 모델 id → 걸러진 이유, DroppedOrder 는 걸러진 순서다.
type ModelSelection struct {
	Kept         []CollectedModel
	Dropped      map[string]string
	DroppedOrder []string
}

// VerifiedModel 은 실측한 모델이다 (Kotlin VerifiedModel).
type VerifiedModel struct {
	GPU            string
	MaxConcurrency int
	MeasuredOn     string
	GPUs           int
}

// verifiedOrder 와 verifiedModels 는 Kotlin VerifiedModels.MODELS 다 (순서가 있는 맵).
// maxConcurrency 는 TTFT p95 1초, ITL p95 50ms 안에서 잰 값이다.
var (
	verifiedOrder  = []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b"}
	verifiedModels = map[string]VerifiedModel{
		"openai/gpt-oss-20b":  {GPU: "l40s", MaxConcurrency: 32, MeasuredOn: "2026-10-25", GPUs: 1},
		"openai/gpt-oss-120b": {GPU: "l40s", MaxConcurrency: 8, MeasuredOn: "2026-11-04", GPUs: 4},
	}
)

// 규칙의 값 (Kotlin ModelCandidateRules)
const (
	minParamsB = 20.0
	maxParamsB = 130.0
	paramsPerB = 1e9
	bytesPerGB = 1e9

	// 저장 칸 길이 (Kotlin ModelCandidate.MAX_*)
	maxModelIDLength      = 200
	maxArchitectureLength = 200
	maxLicenseLength      = 100

	noteConditional = "조건 있음"
	noteUnchecked   = "확인 필요"
)

// gpuMaxWeight 는 GPU 1장에 올릴 수 있는 가중치 크기(GB)다. 나머지 메모리는 KV 캐시 자리다 (Kotlin GPU_MAX_WEIGHT_GB, 순서 있음).
// L40S 46GB 는 2026-10-25 에 31GB 모델이 뜨고 KV 자리가 남은 실측에서 잡았고, RTX PRO 6000 96GB 는 같은 비율로 어림했다.
var gpuMaxWeight = []struct {
	gpu string
	gb  float64
}{{"l40s", 35.0}, {"pro6000", 73.0}}

func maxWeightOf(gpu string) (float64, bool) {
	for _, g := range gpuMaxWeight {
		if g.gpu == gpu {
			return g.gb, true
		}
	}
	return 0, false
}

// authorAccounts 는 허깅페이스 계정 이름 그대로다. 갱신 때 이 계정마다 목록을 따로 받는다 (Kotlin AUTHOR_ACCOUNTS).
var authorAccounts = []string{
	"Qwen", "deepseek-ai", "zai-org", "KRAFTON", "openai", "google", "mistralai", "meta-llama",
	"naver-hyperclovax", "LGAI-EXAONE", "kakaocorp", "skt", "upstage",
	"XiaomiMiMo", "MiniMaxAI", "moonshotai", "inclusionAI", "stepfun-ai", "baidu", "tencent",
	"nvidia", "microsoft", "ibm-granite", "allenai", "CohereLabs",
	"LiquidAI", "Nanbeige", "RecursiveSI", "reflection",
}

var authors = func() map[string]bool {
	m := map[string]bool{}
	for _, a := range authorAccounts {
		m[strings.ToLower(a)] = true
	}
	return m
}()

var (
	variantPatterns = []string{"GGUF", "MLX", "AWQ", "GPTQ", "EXL2", "EXL3", "uncensored", "abliterated", "obliterated", "heretic"}
	// 채팅 템플릿을 두고도 지시를 따르게 학습하지 않은 사전학습 모델이 있다
	baseModelName = regexp.MustCompile(`(?i)(^|[-_.])(base|pretrained)([-_.]|$)`)
	okLicenses    = setOf("apache-2.0", "mit", "bsd", "bsd-2-clause", "bsd-3-clause", "isc", "unlicense", "cc0-1.0")
	nonCommercial = []*regexp.Regexp{regexp.MustCompile(`(^|-)nc(-|$)`), regexp.MustCompile(`exaone`), regexp.MustCompile(`research`)}
)

// selectModels 는 허깅페이스 목록에서 파라미터 수가 범위 안이고 라이선스가 걸리지 않고 vLLM 이 띄울 수 있는
// 원작자 모델만 남긴다. 목록 순서를 지킨다 (Kotlin ModelCandidateRules.select).
func selectModels(models []HuggingFaceModel) ModelSelection {
	out := ModelSelection{Kept: []CollectedModel{}, Dropped: map[string]string{}}
	seen := map[string]bool{}
	for _, m := range models {
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		if reason := rejection(m); reason != "" {
			out.Dropped[m.ID] = reason
			out.DroppedOrder = append(out.DroppedOrder, m.ID)
		} else {
			out.Kept = append(out.Kept, collected(m))
		}
	}
	return out
}

// spreadAuthors 는 회사마다 다운로드가 많은 앞 perAuthor 개만 남기고 회사별 1등끼리, 2등끼리… 다운로드 순으로 섞는다.
// pinned(검증·즐겨찾기)는 수에도 등수에도 넣지 않고 늘 남기며, 다운로드 수로 끼어드는 자리의 등수를 받는다.
func spreadAuthors(models []CollectedModel, perAuthor int, pinned map[string]bool) []CollectedModel {
	// Kotlin groupBy 처럼 처음 나온 회사 순서를 지킨다
	var order []string
	groups := map[string][]CollectedModel{}
	for _, m := range models {
		key := strings.ToLower(before(m.ID, "/"))
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], m)
	}
	type ranked struct {
		rank  int
		model CollectedModel
	}
	var all []ranked
	for _, key := range order {
		same := groups[key]
		var capped []CollectedModel
		for _, m := range same {
			if !pinned[m.ID] {
				capped = append(capped, m)
			}
		}
		sort.SliceStable(capped, func(i, j int) bool { return capped[i].Downloads > capped[j].Downloads })
		if len(capped) > perAuthor {
			capped = capped[:perAuthor]
		}
		for i, m := range capped {
			all = append(all, ranked{i, m})
		}
		for _, m := range same {
			if !pinned[m.ID] {
				continue
			}
			rank := 0
			for _, c := range capped {
				if c.Downloads > m.Downloads {
					rank++
				}
			}
			all = append(all, ranked{rank, m})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].rank != all[j].rank {
			return all[i].rank < all[j].rank
		}
		return all[i].model.Downloads > all[j].model.Downloads
	})
	out := make([]CollectedModel, 0, len(all))
	for _, r := range all {
		out = append(out, r.model)
	}
	return out
}

// withRepoFiles 는 모델별로 받은 파일 크기로 내려받을 크기와 들어가는 GPU 를 채운다. 가중치 크기를 모르면 들어가는 GPU 가 없다고 본다.
func withRepoFiles(m CollectedModel, details HuggingFaceModel) CollectedModel {
	m.SizeGb, m.WeightGb, m.FitsGpus = nil, nil, []string{}
	if b := details.UsedStorageBytes; b != nil && *b > 0 {
		v := oneDecimal(float64(*b) / bytesPerGB)
		m.SizeGb = &v
	}
	if b := details.WeightBytes; b != nil && *b > 0 {
		weight := float64(*b) / bytesPerGB
		rounded := oneDecimal(weight)
		m.WeightGb = &rounded
		for _, g := range gpuMaxWeight {
			if weight <= g.gb {
				m.FitsGpus = append(m.FitsGpus, g.gpu)
			}
		}
	}
	return m
}

// fitsMeasured 는 실측한 장수에 들어가는지다. fitsGpus 는 1장 기준이라 여러 장에서 잰 모델은 따로 본다.
func fitsMeasured(m CollectedModel, v VerifiedModel) bool {
	if m.WeightGb == nil {
		return false
	}
	maxGB, ok := maxWeightOf(v.GPU)
	if !ok {
		return false
	}
	return *m.WeightGb <= maxGB*float64(v.GPUs)
}

func rejection(m HuggingFaceModel) string {
	author := before(m.ID, "/")
	name := ""
	if i := strings.Index(m.ID, "/"); i >= 0 {
		name = m.ID[i+1:]
	}
	if !authors[strings.ToLower(author)] || name == "" {
		return "원작자 아님 (" + author + ")"
	}
	lowerName := strings.ToLower(name)
	for _, p := range variantPatterns {
		if strings.Contains(lowerName, strings.ToLower(p)) {
			return "변형 이름 (" + p + ")"
		}
	}
	if m.TotalParams == nil || *m.TotalParams <= 0 {
		return "파라미터 수 없음 (safetensors 아님)"
	}
	paramsB := float64(*m.TotalParams) / paramsPerB
	if paramsB < minParamsB || paramsB > maxParamsB {
		return "크기 " + javaDouble(oneDecimal(paramsB)) + "B (범위 밖)"
	}
	license := licenseName(m)
	if license != nil {
		for _, re := range nonCommercial {
			if re.MatchString(*license) {
				return "비상업 라이선스 (" + *license + ")"
			}
		}
	}
	if exceedsColumns(m, license) {
		return "저장할 수 없는 긴 값"
	}
	// 오븐은 vLLM 으로만 띄운다 — 공식 vLLM 에도 포크 표에도 없는 구조는 시작해도 뜨지 않는다
	architecture := firstOf(m.Architectures)
	if vllmSupportOf(architecture) == VllmUnknown {
		shown := "모름"
		if architecture != nil {
			shown = *architecture
		}
		return "vLLM 지원 목록에 없는 구조 (" + shown + ")"
	}
	// 오븐 대화와 키 발급 API 는 chat.completions 로 묻는다 — 템플릿이 없으면 vLLM 이 대화를 거부한다
	if !m.HasChatTemplate {
		return "채팅 템플릿 없음"
	}
	if found := baseModelName.FindString(name); found != "" {
		return "사전학습 모델 이름 (" + strings.Trim(found, "-_.") + ")"
	}
	return ""
}

func exceedsColumns(m HuggingFaceModel, license *string) bool {
	arch := firstOf(m.Architectures)
	return javaLength(m.ID) > maxModelIDLength || (arch != nil && javaLength(*arch) > maxArchitectureLength) ||
		(license != nil && javaLength(*license) > maxLicenseLength)
}

func collected(m HuggingFaceModel) CollectedModel {
	license := licenseName(m)
	arch := firstOf(m.Architectures)
	c := CollectedModel{ID: m.ID, ParamsB: oneDecimal(float64(*m.TotalParams) / paramsPerB), Architecture: "?", License: "?",
		LicenseNote: licenseNote(license), VllmSupport: vllmSupportOf(arch), Gated: m.Gated, FitsGpus: []string{}, Likes: m.Likes,
		RegisteredOn: registeredOn(m.CreatedAt), Downloads: m.Downloads}
	if arch != nil {
		c.Architecture = *arch
	}
	if license != nil {
		c.License = *license
	}
	return c
}

func licenseName(m HuggingFaceModel) *string {
	for _, t := range m.Tags {
		if v, ok := strings.CutPrefix(t, "license:"); ok {
			v = strings.ToLower(v)
			return &v
		}
	}
	return nil
}

func licenseNote(license *string) *string {
	note := func(s string) *string { return &s }
	switch {
	case license == nil || *license == "other":
		return note(noteUnchecked)
	case okLicenses[*license]:
		return nil
	}
	return note(noteConditional)
}

func vllmSupportOf(architecture *string) VllmSupport {
	switch {
	case architecture == nil:
		return VllmUnknown
	case vllmUpstream[*architecture]:
		return VllmUpstream
	}
	if _, ok := vllmForks[*architecture]; ok {
		return VllmFork
	}
	return VllmUnknown
}

// registeredOn 은 createdAt 앞 10자를 날짜로 읽는다. 읽지 못하면 nil (Kotlin LocalDate.parse 실패).
func registeredOn(createdAt *string) *time.Time {
	if createdAt == nil {
		return nil
	}
	units := utf16.Encode([]rune(*createdAt))
	if len(units) > 10 {
		units = units[:10]
	}
	d, err := time.Parse("2006-01-02", string(utf16.Decode(units)))
	if err != nil {
		return nil
	}
	return &d
}

// oneDecimal 은 Kotlin Math.round(value * 10) / 10.0 이다 (양수에서는 반올림이 같다).
func oneDecimal(v float64) float64 { return math.Round(v*10) / 10 }

// javaDouble 은 Kotlin 이 Double 을 글자로 쓰는 모양이다 (8.0, 753.3).
func javaDouble(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e7 {
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// javaLength 는 Kotlin String.length (UTF-16 단위)다.
func javaLength(s string) int { return len(utf16.Encode([]rune(s))) }

func before(s, sep string) string {
	if i := strings.Index(s, sep); i >= 0 {
		return s[:i]
	}
	return s
}

func firstOf(s []string) *string {
	if len(s) == 0 {
		return nil
	}
	return &s[0]
}
