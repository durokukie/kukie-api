package jsontime

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDateTimeMatchesJackson(t *testing.T) {
	tests := []struct {
		in   time.Time
		want string
	}{
		{time.Date(2026, 12, 12, 1, 23, 45, 123456000, time.UTC), `"2026-12-12T01:23:45.123456"`},
		{time.Date(2026, 12, 12, 1, 23, 45, 120000000, time.UTC), `"2026-12-12T01:23:45.12"`},
		{time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), `"2026-12-14T00:00:00"`},
		{time.Date(2026, 12, 14, 9, 0, 0, 0, time.FixedZone("KST", 9*3600)), `"2026-12-14T00:00:00"`},
	}
	for _, tt := range tests {
		b, err := json.Marshal(At(tt.in))
		require.NoError(t, err)
		assert.Equal(t, tt.want, string(b))
	}

	b, err := json.Marshal(struct {
		A *DateTime `json:"a"`
	}{})
	require.NoError(t, err)
	assert.JSONEq(t, `{"a":null}`, string(b))
}

func TestTime(t *testing.T) {
	b, err := json.Marshal(Time{18*time.Hour + 30*time.Minute})
	require.NoError(t, err)
	assert.Equal(t, `"18:30:00"`, string(b), "Kotlin 시험 기대값과 같다")

	var got Time
	require.NoError(t, json.Unmarshal([]byte(`"09:05"`), &got))
	assert.Equal(t, 9*time.Hour+5*time.Minute, got.Duration)
	assert.Error(t, json.Unmarshal([]byte(`"9시"`), &got))
}

// Jackson 3 로 직접 찍어 본 값과 같다.
func TestInstant(t *testing.T) {
	for in, want := range map[string]string{
		"2026-11-04T12:49:19.153Z":          "2026-11-04T12:49:19.153Z",
		"2026-11-04T12:49:19Z":              "2026-11-04T12:49:19Z",
		"2026-11-04T12:49:19.12Z":           "2026-11-04T12:49:19.120Z",
		"2026-11-04T12:49:19.123456Z":       "2026-11-04T12:49:19.123456Z",
		"2026-11-04T12:49:19.1Z":            "2026-11-04T12:49:19.100Z",
		"2026-11-04T21:49:19.0000001+09:00": "2026-11-04T12:49:19.000000100Z",
	} {
		p, err := time.Parse(time.RFC3339Nano, in)
		if err != nil {
			t.Fatal(err)
		}
		if got := InstantAt(p).String(); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}
