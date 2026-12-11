package team

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNextReportAt(t *testing.T) {
	seoul, err := loadZone("Asia/Seoul")
	require.NoError(t, err)

	tests := []struct {
		name  string
		after time.Time // UTC
		want  time.Time // UTC
	}{
		// 2026-12-12 는 토요일. 서울 다음 월요일 09:00 = 12-14 00:00 UTC
		{"later this week", time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)},
		// 서울 월요일 08:59 → 같은 날 09:00
		{"same day, before", time.Date(2026, 12, 13, 23, 59, 0, 0, time.UTC), time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)},
		// 서울 월요일 09:00 정각 → 다음 주 (같은 시각은 지난 것으로 본다)
		{"exactly now", time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, nextReportAt(tt.after, "MONDAY", 9*time.Hour, seoul), tt.name)
	}

	ny, err := loadZone(" America/New_York ")
	require.NoError(t, err)
	// 뉴욕 일요일 18:30 (12월 EST = UTC-5) → 23:30 UTC
	assert.Equal(t, time.Date(2026, 12, 13, 23, 30, 0, 0, time.UTC),
		nextReportAt(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), "SUNDAY", 18*time.Hour+30*time.Minute, ny))
}

func TestLoadZoneRejectsWhatKotlinRejects(t *testing.T) {
	// "asia/seoul" 처럼 대소문자만 틀린 이름은 맥(대소문자 무시 파일 시스템)과 Linux 결과가 달라 넣지 않는다
	for _, z := range []string{"", "Local", "Mars/Olympus"} {
		_, err := loadZone(z)
		assert.Equal(t, ErrInvalidReportZone, err, z)
	}
}
