package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/jsontime"
)

// Kotlin WorklogMarkdownTest 를 그대로 옮겼다.

var (
	owner   = uuid.Must(uuid.NewV7())
	started = mustTime("2026-11-04T12:49:19.153Z")
)

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

func mustZone(t *testing.T, name string) *time.Location {
	z := ZoneOf(name)
	require.NotNil(t, z, name)
	return z
}

func testWorklog(zone *time.Location, turns ...WorklogTurn) Worklog {
	exported := mustTime("2026-11-05T23:00:00Z")
	return Worklog{
		Schema: WorklogSchema, ExportedAt: jsontime.InstantAt(exported), TimeZone: zone.String(), UTCOffset: utcOffset(zone, exported),
		Conversation: WorklogConversation{ID: uuid.New(), Title: "파드", OwnerID: owner, CreatedAt: jsontime.InstantAt(mustTime("2026-11-04T12:49:00Z"))},
		Environment:  WorklogEnvironment{ClusterID: uuid.New(), ClusterName: "dev", Context: "prod", Namespace: "web", Fingerprint: "fp"},
		People:       []WorklogPerson{{ID: owner, Name: "Bok"}},
		Turns:        turns,
	}
}

func testTurn(start time.Time, finished *time.Time, status string, changes ...WorklogChange) WorklogTurn {
	req := "파드 목록"
	return WorklogTurn{Seq: 1, Kind: "chat", Mode: "학습", Status: status, RequestedBy: &owner, Request: &req,
		StartedAt: jsontime.InstantAt(start), FinishedAt: jsontime.InstantPtr(finished), Steps: []WorklogStep{}, Changes: changes}
}

func at(t time.Time) *time.Time { return &t }

func testChange(proposed time.Time, decided, applied *time.Time) WorklogChange {
	intent := "늘리기"
	ch := WorklogChange{Code: "P-1", Tool: "scale", Intent: &intent, Command: []any{}, Risk: "caution", Status: "APPLIED",
		AppliedAt: jsontime.InstantPtr(applied), proposedAt: proposed}
	if decided != nil {
		ch.Decision = &WorklogDecision{Approved: true, By: &owner, At: jsontime.InstantPtr(decided)}
	}
	return ch
}

func TestWorklogMarkdown(t *testing.T) {
	seoul := mustZone(t, "Asia/Seoul")
	md := RenderWorklog(testWorklog(seoul, testTurn(started, at(started.Add(18*time.Second)), "completed")), seoul, true)
	assert.Contains(t, md, "- 대화를 만든 시각: 2026-11-04 21:49:00 (Asia/Seoul, UTC+09:00)")
	assert.Contains(t, md, "- 내보낸 시각: 2026-11-06 08:00:00 (Asia/Seoul, UTC+09:00)")
	assert.Contains(t, md, "- 시작: 2026-11-04 21:49:19 (Asia/Seoul, UTC+09:00)")
	assert.Contains(t, md, "- 끝: 2026-11-04 21:49:37 (Asia/Seoul, UTC+09:00)")
	assert.Contains(t, md, "- 소요: 18초")
	assert.Contains(t, md, "- 내보낸 시각: 2026-11-06 08:00:00 (Asia/Seoul, UTC+09:00)\n\n"+
		"> 시각은 내려받은 브라우저의 시간대(Asia/Seoul, UTC+09:00) 기준입니다. 원본은 UTC 로 저장되며 .json 에는 UTC 그대로 들어 있습니다.")

	// 서머타임 시간대는 시각마다 오프셋이 다르다
	ny := mustZone(t, "America/New_York")
	summer := mustTime("2026-07-01T00:00:00Z")
	md = RenderWorklog(testWorklog(ny, testTurn(summer, at(summer.Add(3725*time.Second)), "completed")), ny, true)
	assert.Contains(t, md, "- 시작: 2026-06-30 20:00:00 (America/New_York, UTC-04:00)")
	assert.Contains(t, md, "- 내보낸 시각: 2026-11-05 18:00:00 (America/New_York, UTC-05:00)")
	assert.Contains(t, md, "- 소요: 1시간 2분")

	// 끝나지 않은 턴
	utc := mustZone(t, "UTC")
	md = RenderWorklog(testWorklog(utc, testTurn(started, nil, "running")), utc, true)
	assert.Contains(t, md, "- 끝: 진행 중")
	assert.Contains(t, md, "- 소요: 진행 중")

	// 결정 시각과 대기 시간, 적용 시각
	proposed := started.Add(5 * time.Second)
	ch := testChange(proposed, at(proposed.Add(125*time.Second)), at(proposed.Add(130*time.Second)))
	md = RenderWorklog(testWorklog(utc, testTurn(started, at(started.Add(200*time.Second)), "completed", ch)), utc, true)
	assert.Contains(t, md, "- 결정: 승인 · Bok · 2026-11-04 12:51:29 (UTC, UTC+00:00) · 제안 후 2분 5초 만에 결정")
	assert.Contains(t, md, "- 적용 시각: 2026-11-04 12:51:34 (UTC, UTC+00:00)")

	// 결정·적용 시각이 없으면 그 줄을 비운다
	md = RenderWorklog(testWorklog(utc, testTurn(started, at(started), "completed", testChange(started, nil, nil))), utc, true)
	assert.Contains(t, md, "- 소요: 1초 미만")
	assert.NotContains(t, md, "- 결정:")
	assert.NotContains(t, md, "- 적용 시각:")

	// 시간대를 받지 못해 UTC 로 그렸으면 그렇다고 적는다
	md = RenderWorklog(testWorklog(time.UTC, testTurn(started, nil, "running")), time.UTC, false)
	assert.Contains(t, md, "> 브라우저 시간대를 받지 못해 UTC 기준으로 표시합니다.")
	assert.NotContains(t, md, "내려받은 브라우저의 시간대")
}

func TestZoneOf(t *testing.T) {
	assert.Nil(t, ZoneOf("Mars/Olympus"))
	assert.Nil(t, ZoneOf(" "))
	assert.Nil(t, ZoneOf(""))
	assert.Nil(t, ZoneOf("Local"))
	assert.Equal(t, "Asia/Seoul", ZoneOf("Asia/Seoul").String())
}

func TestMarkdownHelpers(t *testing.T) {
	assert.Equal(t, "`a`", code("a"))
	assert.Equal(t, "``a`b``", code("a`b"), "안의 백틱보다 하나 많게 감싼다")
	assert.Equal(t, "`` `x ``", code("`x"))
	assert.Equal(t, "kubectl", shellWord("kubectl"))
	assert.Equal(t, "'a b'", shellWord("a b"))
	assert.Equal(t, `'it'\''s'`, shellWord("it's"))
	assert.Equal(t, "''", shellWord(""))
	s := func(v string) *string { return &v }
	assert.Equal(t, "(요청 없음)", headline(nil))
	assert.Equal(t, "둘째 줄", headline(s("\n  \n  둘째 줄 \n셋째")))
	assert.Equal(t, strings.Repeat("가", 60)+"…", headline(s(strings.Repeat("가", 61))))
	long := strings.Repeat("x", 4001)
	assert.True(t, clip(long) == strings.Repeat("x", 4000)+"\n…(1자 생략)")
	assert.True(t, clip(strings.Repeat("x", 4000)) == strings.Repeat("x", 4000))
	emoji := strings.Repeat("x", 3999) + "😀"
	assert.True(t, clip(emoji) == strings.Repeat("x", 3999)+"\n…(2자 생략)", "이모지(두 단위)를 반으로 자르지 않고 통째로 뺀다")
}
