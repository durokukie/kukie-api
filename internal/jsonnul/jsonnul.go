// Package jsonnul 은 Postgres 가 받지 않는 NUL 문자(U+0000)를 JSON 에서 지운다 (Kotlin global/util/JsonNul.kt).
//
// jsonb 와 text 는 \u0000 을 저장하지 못해 그대로 넣으면 오류가 난다. 에이전트가 보낸 kubectl 출력 같은 값에
// NUL 이 섞여 올 수 있어, 저장하기 전에 문자열과 키 안의 NUL 을 U+FFFD(�)로 바꾼다.
package jsonnul

import (
	"bytes"
	"encoding/json"
	"strings"
)

// String 은 문자열 안의 NUL 을 U+FFFD 로 바꾼다.
func String(s string) string { return strings.ReplaceAll(s, "\x00", "�") }

// Clean 은 JSON 값 안의 모든 문자열·키에서 NUL 을 바꾼 JSON 을 준다. 숫자는 받은 글자 그대로 둔다.
// NUL 이 없으면(대부분) 받은 바이트를 그대로 돌려준다.
func Clean(raw json.RawMessage) (json.RawMessage, error) {
	if !bytes.Contains(raw, []byte(`\u0000`)) {
		return raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(walk(v)); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func walk(v any) any {
	switch t := v.(type) {
	case string:
		return String(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[String(k)] = walk(item)
		}
		return out
	case []any:
		for i := range t {
			t[i] = walk(t[i])
		}
		return t
	default:
		return v
	}
}
