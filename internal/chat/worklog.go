package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 작업 기록(worklog): 대화의 요청·실행한 명령·변경·답을 한 파일로 모은 것 (Kotlin WorklogResponse·WorklogAssembler).
// 화면이 JSON(.json)과 Markdown(.md)으로 내려받는다.

const (
	// WorklogSchema 는 JSON 모양의 이름·판이다.
	WorklogSchema = "kukie.worklog/v1"
	// outputLimit 은 명령 출력 하나를 자르는 길이다 (Kotlin String.length 와 같이 UTF-16 단위).
	outputLimit = 4000
)

// Worklog 는 Kotlin WorklogResponse 다. 시각 값은 모두 UTC(Z)이고,
// timeZone·utcOffset 은 Markdown 을 그린 시간대다 (JSON 의 시각은 바꾸지 않는다).
type Worklog struct {
	Schema       string              `json:"schema"`
	ExportedAt   jsontime.Instant    `json:"exportedAt"`
	TimeZone     string              `json:"timeZone"`
	UTCOffset    string              `json:"utcOffset"`
	Conversation WorklogConversation `json:"conversation"`
	Environment  WorklogEnvironment  `json:"environment"`
	People       []WorklogPerson     `json:"people"`
	Turns        []WorklogTurn       `json:"turns"`
}

// WorklogConversation 은 대화 정보다.
type WorklogConversation struct {
	ID        uuid.UUID        `json:"id"`
	Title     string           `json:"title"`
	Shared    bool             `json:"shared"`
	OwnerID   uuid.UUID        `json:"ownerId"`
	CreatedAt jsontime.Instant `json:"createdAt"`
}

// WorklogEnvironment 는 대화가 쓴 클러스터다.
type WorklogEnvironment struct {
	ClusterID   uuid.UUID `json:"clusterId"`
	ClusterName string    `json:"clusterName"`
	Context     string    `json:"context"`
	Namespace   string    `json:"namespace"`
	Fingerprint string    `json:"fingerprint"`
}

// WorklogPerson 은 기록에 나오는 사람이다 (만든 사람, 요청한 사람, 승인·거절한 사람).
type WorklogPerson struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// WorklogTurn 은 요청 하나다.
type WorklogTurn struct {
	Seq         int32             `json:"seq"`
	Kind        string            `json:"kind" enum:"chat,mode_change"`
	Mode        string            `json:"mode"`
	Status      string            `json:"status"`
	RequestedBy *uuid.UUID        `json:"requestedBy"`
	Request     *string           `json:"request"`
	StartedAt   jsontime.Instant  `json:"startedAt"`
	FinishedAt  *jsontime.Instant `json:"finishedAt"`
	Steps       []WorklogStep     `json:"steps"`
	Changes     []WorklogChange   `json:"changes"`
	Answer      *WorklogAnswer    `json:"answer"`
	Error       *WorklogError     `json:"error"`
}

// WorklogStep 은 에이전트가 실행한 명령 하나다. 출력은 4000자에서 자른다.
type WorklogStep struct {
	Label   *string `json:"label"`
	Access  *string `json:"access"`
	Command *string `json:"command"`
	Output  *string `json:"output"`
}

// WorklogChange 는 실행 계획 하나다.
type WorklogChange struct {
	Code          string            `json:"code"`
	Tool          string            `json:"tool"`
	Intent        *string           `json:"intent"`
	Args          any               `json:"args"`
	Command       []any             `json:"command"`
	Target        any               `json:"target"`
	Risk          string            `json:"risk"`
	Status        string            `json:"status"`
	FailureReason *string           `json:"failureReason"`
	DryRun        map[string]any    `json:"dryRun"`
	Decision      *WorklogDecision  `json:"decision"`
	Result        map[string]any    `json:"result"`
	PullRequest   any               `json:"pullRequest"`
	AppliedAt     *jsontime.Instant `json:"appliedAt"`
	// proposedAt 은 계획이 만들어진 시각이다. 승인까지 걸린 시간을 Markdown 에만 적고 JSON 에는 넣지 않는다.
	proposedAt time.Time
}

// WorklogDecision 은 승인·거절이다.
type WorklogDecision struct {
	Approved bool              `json:"approved"`
	By       *uuid.UUID        `json:"by"`
	At       *jsontime.Instant `json:"at"`
}

// WorklogAnswer 는 에이전트의 답이다.
type WorklogAnswer struct {
	Narration           *string         `json:"narration"`
	Finding             *WorklogFinding `json:"finding"`
	SuggestedNextAction *string         `json:"suggestedNextAction"`
}

// WorklogFinding 은 원인 분석이다.
type WorklogFinding struct {
	Cause          *string `json:"cause"`
	Evidence       *string `json:"evidence"`
	Recommendation *string `json:"recommendation"`
}

// WorklogError 는 실패한 요청의 오류다.
type WorklogError struct {
	Code    *string `json:"code"`
	Message *string `json:"message"`
}

// ZoneOf 는 브라우저가 보낸 시간대(IANA 이름)다. 비었거나 모르는 값이면 nil: 부르는 쪽이 UTC 로 그리고 그 사실을 적는다.
// "Local" 은 서버 시간대라 받지 않는다.
func ZoneOf(tz string) *time.Location {
	tz = strings.TrimSpace(tz)
	if tz == "" || tz == "Local" {
		return nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil
	}
	return loc
}

// utcOffset 은 그 시각의 오프셋이다 ("+09:00"). 서머타임이 있는 시간대는 시각마다 다르다.
func utcOffset(zone *time.Location, at time.Time) string { return at.In(zone).Format("-07:00") }

// Worklog 는 대화의 작업 기록이다. 볼 수 있는 대화만 (아니면 404).
func (s *Service) Worklog(ctx context.Context, id, userID uuid.UUID, zone *time.Location) (Worklog, error) {
	q := store.New(s.db)
	a, err := readable(ctx, q, id, userID, false)
	if err != nil {
		return Worklog{}, err
	}
	c, err := q.GetCluster(ctx, a.session.ClusterID)
	if err != nil {
		return Worklog{}, err
	}
	runs, err := q.ListTurns(ctx, a.session.ID)
	if err != nil {
		return Worklog{}, err
	}
	return AssembleWorklog(ctx, q, a.session, c, runs, zone, s.now())
}

// AssembleWorklog 는 대화와 그 run 들로 작업 기록을 만든다 (Kotlin WorklogAssembler). 권한은 보지 않는다:
// 보고서(report)가 주간 보고서에서 기간 안의 run 만 골라 넘길 때도 쓴다.
func AssembleWorklog(ctx context.Context, q *store.Queries, session store.TblChatSession, c store.TblCluster,
	runs []store.ListTurnsRow, zone *time.Location, now time.Time) (Worklog, error) {
	plansByRun := map[uuid.UUID][]store.TblActionPlan{}
	if len(runs) > 0 {
		ids := make([]uuid.UUID, len(runs))
		for i, r := range runs {
			ids[i] = r.ID
		}
		plans, err := q.ListActionPlansByRuns(ctx, ids)
		if err != nil {
			return Worklog{}, err
		}
		for _, p := range plans {
			plansByRun[p.RunID] = append(plansByRun[p.RunID], p)
		}
	}

	exportedAt := now.Truncate(time.Second)
	w := Worklog{
		Schema: WorklogSchema, ExportedAt: jsontime.InstantAt(exportedAt), TimeZone: zone.String(),
		UTCOffset: utcOffset(zone, exportedAt),
		Conversation: WorklogConversation{
			ID: session.ID, Title: session.Title, Shared: session.Visibility == visibilityShared,
			OwnerID: session.UserID, CreatedAt: jsontime.InstantAt(session.CreatedAt),
		},
		Environment: WorklogEnvironment{
			ClusterID: c.ID, ClusterName: c.Name, Context: session.ContextName, Namespace: session.Namespace,
			Fingerprint: session.ClusterFingerprint,
		},
		Turns: make([]WorklogTurn, len(runs)),
	}
	for i, r := range runs {
		w.Turns[i] = worklogTurn(r, plansByRun[r.ID])
	}

	// 기록에 나오는 사람: 만든 사람, 요청한 사람, 결정한 사람. 지금 없는 회원은 빠진다.
	seen := map[uuid.UUID]bool{session.UserID: true}
	ids := []uuid.UUID{session.UserID}
	add := func(id *uuid.UUID) {
		if id != nil && !seen[*id] {
			seen[*id] = true
			ids = append(ids, *id)
		}
	}
	for _, t := range w.Turns {
		add(t.RequestedBy)
		for _, ch := range t.Changes {
			if ch.Decision != nil {
				add(ch.Decision.By)
			}
		}
	}
	users, err := q.GetUsersByIDs(ctx, ids)
	if err != nil {
		return Worklog{}, err
	}
	w.People = make([]WorklogPerson, len(users))
	for i, u := range users {
		w.People[i] = WorklogPerson{ID: u.ID, Name: u.Name}
	}
	sort.SliceStable(w.People, func(i, j int) bool { return w.People[i].Name < w.People[j].Name })
	return w, nil
}

// ProposedAt 은 계획이 만들어진 시각이다 (JSON 에는 넣지 않는다).
func (ch WorklogChange) ProposedAt() time.Time { return ch.proposedAt }

// IsActiveStatus 는 끝나지 않은 run 상태인지다.
func IsActiveStatus(status string) bool { return slices.Contains(activeStatuses, status) }

// VisibilityShared 는 팀 공유 대화의 visibility 값이다.
const VisibilityShared = visibilityShared

// object 는 jsonb 를 맵으로 읽는다. 숫자는 글자 그대로(json.Number) 둔다. 객체가 아니면 nil.
func object(raw []byte) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil {
		return nil
	}
	return m
}

// str 은 맵의 문자열 칸이다 (Kotlin `as? String`). 문자열이 아니면 nil.
func str(m map[string]any, key string) *string {
	if v, ok := m[key].(string); ok {
		return &v
	}
	return nil
}

func worklogTurn(r store.ListTurnsRow, plans []store.TblActionPlan) WorklogTurn {
	payload := object(r.ResponsePayload)
	response, _ := payload["response"].(map[string]any)
	t := WorklogTurn{
		Seq: r.TurnNo, Kind: r.Kind, Mode: r.Mode, Status: r.Status, RequestedBy: r.RequestedBy, Request: r.InputText,
		StartedAt: jsontime.InstantAt(r.StartedAt), FinishedAt: jsontime.InstantPtr(r.FinishedAt),
		Steps: []WorklogStep{}, Changes: make([]WorklogChange, len(plans)),
	}
	if steps, ok := response["steps"].([]any); ok {
		for _, raw := range steps {
			if step, ok := raw.(map[string]any); ok {
				t.Steps = append(t.Steps, WorklogStep{
					Label: str(step, "step_label"), Access: str(step, "access"), Command: str(step, "command"),
					Output: clipPtr(str(step, "output")),
				})
			}
		}
	}
	for i, p := range plans {
		t.Changes[i] = worklogChange(p)
	}
	if response != nil {
		a := &WorklogAnswer{Narration: str(response, "narration"), SuggestedNextAction: str(response, "suggested_next_action")}
		if f, ok := response["finding"].(map[string]any); ok {
			a.Finding = &WorklogFinding{Cause: str(f, "cause"), Evidence: str(f, "evidence"), Recommendation: str(f, "recommendation")}
		}
		t.Answer = a
	}
	if payload["kind"] == "error" {
		t.Error = &WorklogError{Code: str(payload, "code"), Message: str(payload, "message")}
	}
	return t
}

func worklogChange(p store.TblActionPlan) WorklogChange {
	payload := object(p.Payload)
	command, ok := payload["command"].([]any)
	if !ok {
		command = []any{}
	}
	ch := WorklogChange{
		Code: p.Code, Tool: p.ToolName, Intent: str(payload, "intent"), Args: payload["args"], Command: command,
		Target: payload["target"], Risk: p.Risk, Status: p.Status, FailureReason: p.FailureReason,
		PullRequest: payload["pull_request"], AppliedAt: jsontime.InstantPtr(p.AppliedAt), proposedAt: p.CreatedAt,
	}
	if dry, ok := payload["dry_run_result"].(map[string]any); ok {
		ch.DryRun = clipped(dry)
	}
	if d := object(p.Decision); d != nil {
		dec := &WorklogDecision{Approved: d["approved"] == true}
		if s := str(d, "user_id"); s != nil {
			if id, err := uuid.Parse(*s); err == nil {
				dec.By = &id
			}
		}
		if s := str(d, "at"); s != nil {
			if at, err := time.Parse(time.RFC3339Nano, *s); err == nil {
				dec.At = jsontime.InstantPtr(&at)
			}
		}
		ch.Decision = dec
	}
	if r := object(p.ExecutionResult); r != nil {
		ch.Result = clipped(r)
	}
	return ch
}

// clipped 는 맵의 바로 아래 문자열 값만 자른다.
func clipped(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = clip(s)
		} else {
			out[k] = v
		}
	}
	return out
}

func clipPtr(s *string) *string {
	if s == nil {
		return nil
	}
	c := clip(*s)
	return &c
}

// clip 은 4000자(UTF-16 단위, Kotlin String.length)보다 길면 자르고 몇 자를 뺐는지 붙인다.
// 이모지처럼 두 단위짜리 글자를 반으로 자르지 않는다.
func clip(text string) string {
	units := utf16.Encode([]rune(text))
	if len(units) <= outputLimit {
		return text
	}
	end := outputLimit
	if utf16.IsSurrogate(rune(units[end-1])) && units[end-1] < 0xDC00 {
		end--
	}
	return string(utf16.Decode(units[:end])) + "\n…(" + strconv.Itoa(len(units)-end) + "자 생략)"
}

// utf16Len 은 Kotlin String.length 다.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// WithProposedAt 은 제안 시각을 바꾼 사본이다 (시험·보고서 자료용).
func (ch WorklogChange) WithProposedAt(t time.Time) WorklogChange {
	ch.proposedAt = t
	return ch
}
