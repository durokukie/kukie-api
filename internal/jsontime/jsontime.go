// Package jsontime 은 Kotlin(Jackson)이 내는 시간 모양 그대로 JSON 을 쓰는 타입이다.
//
// Kotlin 서버는 시간대 없는 LocalDateTime·LocalTime 을 준다 (화면 api/member.ts 가 받아서 UTC 'Z' 를 붙인다).
//
//	LocalDateTime  "2026-12-12T01:23:45.123456"  초는 늘 있고, 소수점은 0 이면 빼고 뒤의 0 도 뺀다
//	LocalTime      "18:30:00"                    초까지
//
// Go time.Time 의 기본 JSON 은 "2026-12-12T01:23:45.123456Z" 처럼 시간대를 붙여서 모양이 다르다.
package jsontime

import (
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Jackson ISO_LOCAL_DATE_TIME 과 같다. Go 의 ".999999999" 는 뒤의 0 을 지우고, 모두 0 이면 소수점까지 지운다.
const (
	dateTimeLayout = "2006-01-02T15:04:05.999999999"
	timeLayout     = "15:04:05"
)

// DateTime 은 UTC 기준 시간대 없는 날짜·시각이다 (Kotlin LocalDateTime). DB 의 timestamp 열과 같다.
type DateTime struct{ time.Time }

// At 은 time.Time 을 DateTime 으로 바꾼다. 시간대가 있으면 UTC 로 맞춘다.
func At(t time.Time) DateTime { return DateTime{t.UTC()} }

// Ptr 은 NULL 가능 열(*time.Time)을 *DateTime 으로 바꾼다. nil 이면 nil (JSON null).
func Ptr(t *time.Time) *DateTime {
	if t == nil {
		return nil
	}
	d := At(*t)
	return &d
}

// MarshalJSON 은 encoding/json 이 부른다. 이 메서드가 있으면 기본 모양 대신 이것을 쓴다.
func (d DateTime) MarshalJSON() ([]byte, error) {
	return []byte(`"` + d.UTC().Format(dateTimeLayout) + `"`), nil
}

// UnmarshalJSON 은 같은 모양을 읽는다 (시험·내부 API 용).
func (d *DateTime) UnmarshalJSON(b []byte) error {
	t, err := time.Parse(`"`+dateTimeLayout+`"`, string(b))
	d.Time = t
	return err
}

// Schema 는 OpenAPI 에 적을 모양이다 (huma.SchemaProvider).
func (DateTime) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Description: "UTC, 시간대 없음 (Kotlin LocalDateTime)", Examples: []any{"2026-12-12T01:23:45.123456"}}
}

// Time 은 하루 안의 시각이다 (Kotlin LocalTime). 0 시부터 흐른 시간으로 든다.
type Time struct{ time.Duration }

// MarshalJSON 은 "HH:mm:ss" 로 쓴다.
func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time{}.Add(t.Duration).Format(timeLayout) + `"`), nil
}

// UnmarshalJSON 은 "HH:mm" 과 "HH:mm:ss" 를 받는다 (Kotlin LocalTime 이 둘 다 받는다).
func (t *Time) UnmarshalJSON(b []byte) error {
	s := string(b)
	for _, layout := range []string{`"15:04:05"`, `"15:04"`} {
		if p, err := time.Parse(layout, s); err == nil {
			t.Duration = time.Duration(p.Hour())*time.Hour + time.Duration(p.Minute())*time.Minute + time.Duration(p.Second())*time.Second
			return nil
		}
	}
	return &time.ParseError{Layout: "15:04[:05]", Value: s}
}

// Schema 는 OpenAPI 에 적을 모양이다.
func (Time) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Description: "HH:mm 또는 HH:mm:ss (Kotlin LocalTime)", Pattern: `^\d{2}:\d{2}(:\d{2})?$`, Examples: []any{"09:00:00"}}
}
