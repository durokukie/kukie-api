package report

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/durokukie/kukie-api/internal/team"
)

// Kotlin ReportTest: 주간 보고서는 서머타임이 끝나는 주에도 그 시간대의 일주일을 담는다.
func TestWeeklyPeriodAcrossDST(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	mondayNineEST := time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC)
	start := team.WeekBefore(mondayNineEST, ny)
	assert.Equal(t, time.Date(2026, 10, 26, 13, 0, 0, 0, time.UTC), start, "168시간 전이 아니라 그 시간대의 일주일 전 (EDT 09:00)")
	assert.Equal(t, "dev 주간 보고서 (2026-10-26 ~ 2026-11-02)", weeklyTitle("dev", start, mondayNineEST, ny))
}
