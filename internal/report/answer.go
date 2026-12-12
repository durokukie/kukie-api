package report

import (
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

// AI 답을 읽을 때의 한도 (Kotlin ReportOutlineAnswer)
const (
	maxTasks          = 20
	maxFollowUps      = 3
	outlineTitleLimit = 60
	summaryLimit      = 600
	taskSummaryLimit  = 300
	followUpLimit     = 200
)

// OutlineSchema 는 AI 에 요구하는 답의 모양(JSON Schema)이다. 제공사가 달라도 같다.
// 모든 칸이 required 이고 additionalProperties 가 false 라서 OpenAI strict 와 Claude 구조화 출력이 둘 다 받는다.
var OutlineSchema = object(
	prop{"summary", str},
	prop{"tasks", array(object(
		prop{"title", str},
		prop{"summary", str},
		prop{"turns", array(object(prop{"conversation", integer}, prop{"seq", integer}))},
		prop{"followUps", array(str)},
	))},
)

var (
	str     = map[string]any{"type": "string"}
	integer = map[string]any{"type": "integer"}
)

type prop struct {
	name   string
	schema any
}

func object(props ...prop) map[string]any {
	properties := map[string]any{}
	required := make([]string, 0, len(props))
	for _, p := range props {
		properties[p.name] = p.schema
		required = append(required, p.name)
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func array(items any) map[string]any { return map[string]any{"type": "array", "items": items} }

// ReadOutlineAnswer 는 AI 가 준 JSON 을 읽는다. JSON 객체가 아니면 오류다.
// 대화 번호는 OutlinePrompt 가 매긴 순서다. 모르는 번호의 턴과 제목 없는 작업은 버리고, 글은 잘라서 받는다.
func ReadOutlineAnswer(text string, src Source) (*Outline, error) {
	var answer map[string]any
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		return nil, err
	}
	if answer == nil {
		return nil, errors.New("보고서 정리 답이 null 입니다")
	}
	ids := make([]uuid.UUID, len(src.Conversations))
	for i, w := range src.Conversations {
		ids[i] = w.Conversation.ID
	}

	o := &Outline{Summary: answerText(answer["summary"], summaryLimit), Tasks: []Task{}}
	rawTasks, _ := answer["tasks"].([]any)
	var taskMaps []map[string]any
	for _, t := range rawTasks {
		if m, ok := t.(map[string]any); ok {
			taskMaps = append(taskMaps, m)
		}
	}
	for _, t := range taskMaps[:min(len(taskMaps), maxTasks)] {
		title := answerText(t["title"], outlineTitleLimit)
		if title == nil {
			continue
		}
		task := Task{Title: *title, Summary: answerText(t["summary"], taskSummaryLimit), Turns: []TurnRef{}, FollowUps: []string{}}
		turns, _ := t["turns"].([]any)
		for _, r := range turns {
			ref, ok := r.(map[string]any)
			if !ok {
				continue
			}
			conv, okC := ref["conversation"].(float64)
			seq, okS := ref["seq"].(float64)
			// Kotlin Number.toInt() 처럼 소수는 버린다
			if !okC || !okS || int(conv) < 1 || int(conv) > len(ids) {
				continue
			}
			task.Turns = append(task.Turns, TurnRef{ConversationID: ids[int(conv)-1], Seq: int32(seq)})
		}
		followUps, _ := t["followUps"].([]any)
		for _, f := range followUps {
			if len(task.FollowUps) == maxFollowUps {
				break
			}
			if s := answerText(f, followUpLimit); s != nil {
				task.FollowUps = append(task.FollowUps, *s)
			}
		}
		o.Tasks = append(o.Tasks, task)
	}
	return o, nil
}

// answerText 는 앞뒤 공백을 지운 글이다. 글이 아니거나 비었으면 nil.
func answerText(v any, limit int) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	if s = kotlinTrim(s); s == "" {
		return nil
	}
	s = clipped(s, limit)
	return &s
}
