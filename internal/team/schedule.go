package team

import (
	"strings"
	"time"
	_ "time/tzdata" // 시간대 데이터를 실행 파일에 넣는다. distroless 이미지에는 /usr/share/zoneinfo 가 없다

	"github.com/durokukie/kukie-api/internal/store"
)

// 주간 보고서 기본 일정 (Kotlin Team 의 DEFAULT_REPORT_*). 새 팀은 월요일 09:00 서울 시각이다.
const (
	defaultReportDay  = "MONDAY"
	defaultReportTime = 9 * time.Hour
	defaultReportZone = "Asia/Seoul"
)

// weekdays 는 Kotlin DayOfWeek 이름 → Go time.Weekday 다.
var weekdays = map[string]time.Weekday{
	"MONDAY": time.Monday, "TUESDAY": time.Tuesday, "WEDNESDAY": time.Wednesday, "THURSDAY": time.Thursday,
	"FRIDAY": time.Friday, "SATURDAY": time.Saturday, "SUNDAY": time.Sunday,
}

// loadZone 은 IANA 시간대 이름을 읽는다 (Kotlin ZoneId.of). 앞뒤 공백은 지운다.
// Go 의 LoadLocation 은 ""(UTC)·"Local"(서버 시간대)도 받지만 Kotlin 은 받지 않으므로 막는다.
func loadZone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "Local" {
		return nil, ErrInvalidReportZone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, ErrInvalidReportZone
	}
	return loc, nil
}

// nextReportAt 은 after(UTC) 다음에 오는 day·timeOfDay(zone 기준) 회차를 UTC 로 준다 (Kotlin Team.nextReportAt).
// 같은 주의 그 요일·시각이 아직 안 지났으면 그것, 지났으면 다음 주.
func nextReportAt(after time.Time, day string, timeOfDay time.Duration, zone *time.Location) time.Time {
	local := after.In(zone)
	ahead := (int(weekdays[day]) - int(local.Weekday()) + 7) % 7
	h, m, s := int(timeOfDay/time.Hour), int(timeOfDay%time.Hour/time.Minute), int(timeOfDay%time.Minute/time.Second)

	candidate := time.Date(local.Year(), local.Month(), local.Day()+ahead, h, m, s, 0, zone)
	if !candidate.After(local) {
		candidate = time.Date(local.Year(), local.Month(), local.Day()+ahead+7, h, m, s, 0, zone)
	}
	return candidate.UTC()
}

// ReportZone 은 팀의 보고서 시간대다 (Kotlin Team.reportZoneId). 저장된 이름은 늘 검사를 거쳤지만, 못 읽으면 UTC.
func ReportZone(t store.TblTeam) *time.Location {
	if loc, err := loadZone(t.ReportZone); err == nil {
		return loc
	}
	return time.UTC
}

// WeekBefore 는 그 시간대의 일주일 전이다 (168시간이 아니다). 서머타임이 바뀌는 주에도 앞 회차와 빈틈없이 이어진다
// (Kotlin Report.weekBefore).
func WeekBefore(utc time.Time, zone *time.Location) time.Time {
	return utc.In(zone).AddDate(0, 0, -7).UTC()
}

// DueReportSlot 은 회차가 된 팀의 다음 회차와, 이번에 만들 보고서의 끝(지난 회차 시각)을 준다 (Kotlin Team.takeDueReportSlot).
// 꺼 두었거나 아직 때가 아니면 ok=false.
func DueReportSlot(t store.TblTeam, now time.Time) (next, periodEnd time.Time, ok bool) {
	if !t.ReportEnabled || t.ReportNextAt.After(now) {
		return time.Time{}, time.Time{}, false
	}
	zone := ReportZone(t)
	next = nextReportAt(now, t.ReportDay, time.Duration(t.ReportTime.Microseconds)*time.Microsecond, zone)
	return next, WeekBefore(next, zone), true
}
