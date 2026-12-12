package hosting

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/jsontime"
)

// 배포기가 적는 파일의 모양 (Kotlin HostingState.kt). 모르는 칸은 무시하고, 모르는 version 의 파일은 읽지 않는다.
// 화면에 그대로 다시 내보내는 칸이 많아 Jackson 처럼 null 도 쓴다 (omitempty 없음).

// fileVersion 은 Kotlin HostingFile.VERSION 이다.
const fileVersion = 1

// HostingAccount 는 Kotlin HostingAccount 다.
type HostingAccount struct {
	ID    int64   `json:"id"`
	Login *string `json:"login"`
	Type  *string `json:"type"`
}

// HostingRepo 는 Kotlin HostingRepo 다.
type HostingRepo struct {
	ID       *int64 `json:"id"`
	FullName string `json:"fullName"`
}

// HostingSource 는 레포 없이 만든 앱의 출처다 (Kotlin HostingSource). 코딩 에이전트가 올린 폴더면 upload.
type HostingSource struct {
	Type string `json:"type"`
}

const sourceUpload = "upload"

// HostingCommit 은 Kotlin HostingCommit 이다.
type HostingCommit struct {
	SHA     string  `json:"sha"`
	Message *string `json:"message"`
}

// HostingConfig 는 Kotlin HostingConfig 다.
type HostingConfig struct {
	Port     int     `json:"port"`
	Size     string  `json:"size"`
	Source   string  `json:"source"`
	Start    *string `json:"start"`
	Manual   *bool   `json:"manual"`
	Database *bool   `json:"database"`
}

// HostingBuild 는 커밋이 어떻게 빌드됐는지다 (Kotlin HostingBuild).
type HostingBuild struct {
	Method    string     `json:"method"`
	Providers []string   `json:"providers"`
	Versions  orderedMap `json:"versions"`
	Start     *string    `json:"start"`
	Corrected *string    `json:"corrected"`
	Retried   *bool      `json:"retried"`
	Files     []string   `json:"files"`
}

// CorrectionNotice 는 배포기가 시작 명령을 고쳤을 때 에이전트가 사용자에게 전할 안내다 (Kotlin correctionNotice).
func (b *HostingBuild) CorrectionNotice() *string {
	if b == nil || b.Corrected == nil || b.Start == nil {
		return nil
	}
	s := "시작 명령 '" + *b.Corrected + "' 가 가리키는 모듈이 없어 '" + *b.Start + "' 로 바꿔 배포했어요. " +
		"다음에도 이 명령으로 배포하려면 루트의 kukie.json 에 " + kukieJSON(*b.Start) + " 를 넣으세요."
	return &s
}

// HostingFailure 는 Kotlin HostingFailure 다.
type HostingFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// HostingRetryRef 는 시작하지 못한 배포(of)를 서버가 start 로 한 번 더 배포한 것이다 (Kotlin HostingRetryRef).
type HostingRetryRef struct {
	Of    string `json:"of"`
	Start string `json:"start"`
}

// HostingLatest 는 앱의 마지막 배포 요약이다 (Kotlin HostingLatest).
type HostingLatest struct {
	DeploymentID string           `json:"deploymentId"`
	CommandID    *string          `json:"commandId"`
	Phase        string           `json:"phase"`
	Commit       HostingCommit    `json:"commit"`
	At           jsontime.Instant `json:"at"`
}

// HostingApp 은 앱 파일(apps/<team>/<app>.json)이다 (Kotlin HostingApp). repo 와 source 가운데 하나만 있다.
type HostingApp struct {
	Version    int            `json:"version"`
	Owner      HostingAccount `json:"owner"`
	Repo       *HostingRepo   `json:"repo"`
	Source     *HostingSource `json:"source"`
	Team       string         `json:"team"`
	App        string         `json:"app"`
	Generation string         `json:"generation"`
	URL        string         `json:"url"`
	Config     HostingConfig  `json:"config"`
	Latest     HostingLatest  `json:"latest"`
}

func (a *HostingApp) version() int { return a.Version }

// Uploaded 는 업로드로 만든 앱인지다.
func (a *HostingApp) Uploaded() bool { return a.Source != nil && a.Source.Type == sourceUpload }

func (a *HostingApp) deploymentPrefix() string {
	return "deployments/" + a.Team + "/" + a.App + "/" + a.Generation + "/"
}

// HostingDeployment 는 배포 기록(deployments/<team>/<app>/<generation>/<id>.json)이다 (Kotlin HostingDeployment).
type HostingDeployment struct {
	Version      int               `json:"version"`
	DeploymentID string            `json:"deploymentId"`
	Phase        string            `json:"phase"`
	Trigger      string            `json:"trigger"`
	CommandID    *string           `json:"commandId"`
	Commit       HostingCommit     `json:"commit"`
	Config       HostingConfig     `json:"config"`
	Build        *HostingBuild     `json:"build"`
	ImageReused  bool              `json:"imageReused"`
	HasLog       bool              `json:"hasLog"`
	Failure      *HostingFailure   `json:"failure"`
	Step         *string           `json:"step"`
	StepAt       *jsontime.Instant `json:"stepAt"`
	Retry        *HostingRetryRef  `json:"retry"`
	StartedAt    jsontime.Instant  `json:"startedAt"`
	UpdatedAt    jsontime.Instant  `json:"updatedAt"`
	Owner        *HostingAccount   `json:"owner"`
	Repo         *HostingRepo      `json:"repo"`
	Source       *HostingSource    `json:"source"`
}

func (d *HostingDeployment) version() int { return d.Version }

// HostingSuspension 은 정지된 앱(apps/_suspended/<team>/<app>.json)이다 (Kotlin HostingSuspension).
type HostingSuspension struct {
	Version int              `json:"version"`
	Team    string           `json:"team"`
	App     string           `json:"app"`
	Code    string           `json:"code"`
	At      jsontime.Instant `json:"at"`
}

func (s *HostingSuspension) version() int { return s.Version }

// HostingRepoItem 은 Kotlin HostingRepoItem 이다.
type HostingRepoItem struct {
	ID       *int64 `json:"id"`
	FullName string `json:"fullName"`
	Private  bool   `json:"private"`
}

// HostingRepoList 는 계정이 GitHub App 에 허용한 레포(apps/_repos/<team>.json)다 (Kotlin HostingRepoList).
type HostingRepoList struct {
	Version int               `json:"version"`
	Owner   HostingAccount    `json:"owner"`
	Allowed bool              `json:"allowed"`
	Repos   []HostingRepoItem `json:"repos"`
	At      jsontime.Instant  `json:"at"`
}

func (r *HostingRepoList) version() int { return r.Version }

// HostingMember 는 가입한 계정(apps/_members/<id>.json)이다 (Kotlin HostingMember).
type HostingMember struct {
	Version int            `json:"version"`
	Owner   HostingAccount `json:"owner"`
}

func (m *HostingMember) version() int { return m.Version }

// HostingAllowedList 는 운영자가 넣어 준 계정(apps/_allowed.json)이다 (Kotlin HostingAllowedList).
type HostingAllowedList struct {
	Version int      `json:"version"`
	IDs     []int64  `json:"ids"`
	Logins  []string `json:"logins"`
}

func (l *HostingAllowedList) version() int { return l.Version }

// HostingSkippedPush 는 배포기가 거절한 마지막 push 나 명령(apps/_skipped/<team>.json)이다 (Kotlin SkippedPush).
type HostingSkippedPush struct {
	Version   int              `json:"version"`
	Sender    HostingAccount   `json:"sender"`
	Repo      *HostingRepo     `json:"repo"`
	CommandID *string          `json:"commandId"`
	App       *string          `json:"app"`
	Reason    string           `json:"reason"`
	At        jsontime.Instant `json:"at"`
}

func (s *HostingSkippedPush) version() int { return s.Version }

// HostingExit 은 앱 컨테이너가 마지막으로 끝난 까닭이다 (Kotlin HostingExit).
type HostingExit struct {
	Reason   string           `json:"reason"`
	ExitCode int              `json:"exitCode"`
	At       jsontime.Instant `json:"at"`
}

// HostingRuntime 은 앱이 지금 어떤지(apps/_runtime/<team>/<app>.json)다 (Kotlin HostingRuntime).
type HostingRuntime struct {
	Version  int              `json:"version"`
	Team     string           `json:"team"`
	App      string           `json:"app"`
	State    string           `json:"state"`
	Replicas int              `json:"replicas"`
	Ready    int              `json:"ready"`
	Restarts int              `json:"restarts"`
	LastExit *HostingExit     `json:"lastExit"`
	Since    jsontime.Instant `json:"since"`
}

func (r *HostingRuntime) version() int { return r.Version }

// HostingDbExport 는 팀 DB 내보내기 하나(deployments/<team>/_db/<exportId>.json)다 (Kotlin HostingDbExport).
type HostingDbExport struct {
	Version   int              `json:"version"`
	ExportID  string           `json:"exportId"`
	Owner     HostingAccount   `json:"owner"`
	Phase     string           `json:"phase"`
	Bytes     *int64           `json:"bytes"`
	Failure   *HostingFailure  `json:"failure"`
	StartedAt jsontime.Instant `json:"startedAt"`
	UpdatedAt jsontime.Instant `json:"updatedAt"`
}

func (d *HostingDbExport) version() int { return d.Version }

// HostingPastApp 은 지운 앱(또는 그 전 세대)과 남은 배포 기록(최신순)이다 (Kotlin HostingPastApp).
type HostingPastApp struct {
	App         string
	Generation  string
	Deployments []HostingDeployment
}

// kukieJSON 은 kukie.json 에 넣을 {"start": "…"} 다 (Kotlin HostingStartFlow.kukieJson).
func kukieJSON(start string) string {
	return `{"start": "` + strings.ReplaceAll(strings.ReplaceAll(start, `\`, `\\`), `"`, `\"`) + `"}`
}

// orderedMap 은 배포기가 쓴 순서를 지키는 문자열 맵이다 (Jackson 이 읽는 LinkedHashMap). AI 에 보내는 글에 그 순서로 들어간다.
type orderedMap [][2]string

// UnmarshalJSON 은 객체를 칸 순서대로 읽는다. null 이면 nil.
func (m *orderedMap) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*m = nil
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if _, err := dec.Token(); err != nil {
		return err
	}
	out := orderedMap{}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return err
		}
		var v string
		if err := dec.Decode(&v); err != nil {
			return err
		}
		out = append(out, [2]string{k.(string), v})
	}
	*m = out
	return nil
}

// MarshalJSON 은 같은 순서로 쓴다.
func (m orderedMap) MarshalJSON() ([]byte, error) {
	if m == nil {
		return []byte("null"), nil
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range m {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(kv[0])
		v, _ := json.Marshal(kv[1])
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Schema 는 OpenAPI 에 적을 모양이다.
func (orderedMap) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "object", Nullable: true, AdditionalProperties: &huma.Schema{Type: "string"}}
}
