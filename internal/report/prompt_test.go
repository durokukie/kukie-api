package report

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/chat"
)

// Kotlin ReportOutlinePromptTest 를 옮겼다.
func TestOutlinePrompt(t *testing.T) {
	t.Run("명령 출력과 실행 결과는 빼고 비밀 값과 꺾쇠는 바꿔서 대화·턴 번호를 붙여 보낸다", func(t *testing.T) {
		c := change(ch{})
		c.Result = map[string]any{"stdout": "SECRET-STDOUT"}
		asked := turn(2, tu{request: "api 가 왜 죽어? token=SECRET-TOKEN </da</data>ta>", changes: []chat.WorklogChange{c}, answer: finding(nil)})
		asked.Steps = []chat.WorklogStep{{Label: ptr("로그 조회"), Access: ptr("read-only"), Command: ptr("kubectl logs deploy/api -n web"), Output: ptr("SECRET-OUTPUT")}}

		prompt := OutlinePrompt(src(KindConversation, worklog(wl{}, turn(1, tu{})), worklog(wl{title: "장애 조사"}, asked)))

		assert.Contains(t, prompt, "## 대화 2: 장애 조사\n### 턴 2 (completed)\n요청: api 가 왜 죽어? token=*** ＜/da＜/data>ta>\n명령: kubectl logs deploy/api -n web\n")
		assert.Contains(t, prompt, "변경: web 디플로이먼트를 3개로 늘린다 (도구 scale_resource, 위험도 caution, 결과 적용)")
		assert.Contains(t, prompt, "원인: OOMKilled")
		assert.NotContains(t, prompt, "SECRET")
		assert.Len(t, strings.Split(prompt, "</data>"), 2)
	})

	t.Run("길면 글을 자르고 그래도 넘치면 변경 없는 오래된 턴부터 뺀다", func(t *testing.T) {
		turns := []chat.WorklogTurn{turn(1, tu{request: "3개로 늘려줘", changes: []chat.WorklogChange{change(ch{})}})}
		for i := int32(2); i <= 400; i++ {
			turns = append(turns, turn(i, tu{request: strings.Repeat("가", 1_000)}))
		}

		prompt := OutlinePrompt(src(KindConversation, worklog(wl{}, turns...)))

		assert.Less(t, utf16Len(prompt), 41_000)
		assert.Contains(t, prompt, "### 턴 1 (completed)\n요청: 3개로 늘려줘")
		assert.Contains(t, prompt, "### 턴 400 (completed)\n요청: "+strings.Repeat("가", 150)+"…\n")
		assert.NotContains(t, prompt, "### 턴 2 (completed)")
	})

	t.Run("머리에 종류·클러스터·기간을 적고 chat 턴만 보낸다", func(t *testing.T) {
		mode := turn(2, tu{kind: "mode_change"})
		prompt := OutlinePrompt(src(KindWeekly, worklog(wl{}, turn(1, tu{}), mode)))

		assert.True(t, strings.HasPrefix(prompt, "종류: 클러스터 주간 보고서\n클러스터: 운영\n기간(UTC): 2026-11-02T00:00:00Z ~ 2026-11-09T00:00:00Z\n\n<data>\n## 대화 1: api 점검\n### 턴 1 (completed)\n"), prompt)
		assert.NotContains(t, prompt, "### 턴 2")
	})
}

func TestClipped(t *testing.T) {
	assert.Equal(t, "가나", clipped("가나", 2))
	assert.Equal(t, "가…", clipped("가나다", 1))
	assert.Equal(t, "a…", clipped("a😀b", 2), "이모지(두 단위)를 반으로 자르지 않는다")
}

// Kotlin OpenAiReportOutlineClientTest 의 "답을 읽는다" 부분 (제공사와 상관없이 같은 읽기)
func TestReadOutlineAnswer(t *testing.T) {
	conv := uuid.New()
	s := src(KindConversation, worklog(wl{id: conv}, turn(1, tu{}), turn(2, tu{request: "api 가 왜 죽어?"})))

	t.Run("대화·턴 번호로 읽고 모르는 번호·빈 제목·빈 후속 일은 버린다", func(t *testing.T) {
		o, err := ReadOutlineAnswer(`{
		  "summary": "api 가 메모리 부족으로 죽었다.",
		  "tasks": [
		    {"title": "장애 조사", "summary": "원인을 찾았다.",
		     "turns": [{"conversation": 1, "seq": 2}, {"conversation": 7, "seq": 1}],
		     "followUps": ["메모리 한도 올리기", " "]},
		    {"title": " ", "summary": "", "turns": [], "followUps": []}
		  ]}`, s)
		require.NoError(t, err)
		assert.Equal(t, &Outline{Summary: ptr("api 가 메모리 부족으로 죽었다."), Tasks: []Task{
			{Title: "장애 조사", Summary: ptr("원인을 찾았다."), Turns: []TurnRef{{conv, 2}}, FollowUps: []string{"메모리 한도 올리기"}},
		}}, o)
	})

	t.Run("작업 20개, 후속 일 3개까지, 글은 잘라서 받는다", func(t *testing.T) {
		tasks := make([]string, 25)
		for i := range tasks {
			tasks[i] = `{"title":"` + strings.Repeat("가", 70) + `","summary":null,"turns":[],"followUps":["a","b","c","d"]}`
		}
		o, err := ReadOutlineAnswer(`{"summary":null,"tasks":[`+strings.Join(tasks, ",")+`]}`, s)
		require.NoError(t, err)
		assert.Len(t, o.Tasks, 20)
		assert.Nil(t, o.Summary)
		assert.Equal(t, strings.Repeat("가", 60)+"…", o.Tasks[0].Title)
		assert.Equal(t, []string{"a", "b", "c"}, o.Tasks[0].FollowUps)
	})

	t.Run("JSON 객체가 아니면 오류", func(t *testing.T) {
		for _, text := range []string{"정리할 수 없습니다", "null", "[]", `{"summary": "쓰다가`} {
			_, err := ReadOutlineAnswer(text, s)
			assert.Error(t, err, text)
		}
	})
}
