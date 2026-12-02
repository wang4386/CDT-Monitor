package scheduler

import (
	"testing"
	"time"
)

func TestInRunningWindowLordHoweHalfHourFallback(t *testing.T) {
	loc, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.April, 5, 2, 15, 0, 0, loc)
	// Both 01:45 starts precede the 02:00 stop after the half-hour fallback.
	if InRunningWindow("45 1 * * *", "0 2 * * *", now) {
		t.Fatalf("must be stopped at %s after the 02:00 stop", now.Format(time.RFC3339))
	}
}

func TestInRunningWindowLeapDayAfterNonLeapCentury(t *testing.T) {
	now := time.Date(2104, time.February, 29, 12, 30, 0, 0, time.UTC)
	// Today's start is later than the previous stop, on 2096-02-29.
	if !InRunningWindow("0 12 29 2 *", "0 13 29 2 *", now) {
		t.Fatal("must be running between the leap-day start and stop, despite the eight-year gap")
	}
}

func TestLastOccurrenceCalendarBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name, expression, timezone, now, want string
	}{
		{"half-hour second occurrence", "45 1 * * *", "Australia/Lord_Howe", "2026-04-04T15:45:00Z", "2026-04-04T15:15:00Z"},
		{"half-hour before second occurrence", "45 1 * * *", "Australia/Lord_Howe", "2026-04-04T15:05:00Z", "2026-04-04T14:45:00Z"},
		{"half-hour stop", "0 2 * * *", "Australia/Lord_Howe", "2026-04-04T15:45:00Z", "2026-04-04T15:30:00Z"},
		{"half-hour spring gap", "15 2 * * *", "Australia/Lord_Howe", "2026-10-03T16:00:00Z", "2026-10-02T15:45:00Z"},
		{"midnight spring gap", "30 0 * * *", "America/Sao_Paulo", "2018-11-04T03:30:00Z", "2018-11-03T03:30:00Z"},
		{"skipped calendar date", "0 0 30 12 *", "Pacific/Apia", "2011-12-30T12:00:00Z", "2010-12-30T10:00:00Z"},
		{"leap-day stop eight years earlier", "0 13 29 2 *", "UTC", "2104-02-29T12:30:00Z", "2096-02-29T13:00:00Z"},
		{"future timezone leap-day gap", "0 13 29 2 *", "Australia/Lord_Howe", "2104-02-29T01:30:00Z", "2096-02-29T02:00:00Z"},
		{"day-of-week OR", "0 9 15 * MON", "UTC", "2026-12-07T10:00:00Z", "2026-12-07T09:00:00Z"},
		{"day-of-month OR", "0 9 15 * MON", "UTC", "2026-12-15T10:00:00Z", "2026-12-15T09:00:00Z"},
		{"wildcard day-of-month", "0 9 * * MON", "UTC", "2026-12-08T10:00:00Z", "2026-12-07T09:00:00Z"},
		{"question-mark day-of-month", "0 9 ? * MON", "UTC", "2026-12-08T10:00:00Z", "2026-12-07T09:00:00Z"},
		{"stepped wildcard is restricted", "0 9 */2 * MON", "UTC", "2026-12-14T10:00:00Z", "2026-12-14T09:00:00Z"},
		{"full range is not wildcard", "0 9 1-31 * MON", "UTC", "2026-12-08T10:00:00Z", "2026-12-08T09:00:00Z"},
		{"historical sub-minute offset", "0 0 * * *", "Europe/Paris", "1890-01-02T00:00:00Z", "1890-01-01T23:50:39Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tt.timezone)
			if err != nil {
				t.Fatal(err)
			}
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			want, err := time.Parse(time.RFC3339, tt.want)
			if err != nil {
				t.Fatal(err)
			}
			schedule, err := Parse(tt.expression)
			if err != nil {
				t.Fatal(err)
			}
			if got := lastOccurrence(schedule, now.In(loc)); !got.Equal(want) {
				t.Fatalf("lastOccurrence(%q, %s in %s) = %s, want %s", tt.expression, tt.now, tt.timezone, got.Format(time.RFC3339), want.Format(time.RFC3339))
			}
		})
	}
}

func TestInRunningWindowIndependentExpressionTimezones(t *testing.T) {
	for _, tt := range []struct {
		name, start, stop, now string
		want                   bool
	}{
		{"different zones running", "TZ=Asia/Shanghai 0 9 * * *", "CRON_TZ=America/New_York 0 9 * * *", "2026-12-01T02:00:00Z", true},
		{"different zones stopped", "TZ=Asia/Shanghai 0 9 * * *", "CRON_TZ=America/New_York 0 9 * * *", "2026-12-01T14:00:00Z", false},
		{"different zones simultaneous stop wins", "TZ=Asia/Shanghai 0 9 * * *", "CRON_TZ=UTC 0 1 * * *", "2026-12-01T01:00:00Z", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			if got := InRunningWindow(tt.start, tt.stop, now); got != tt.want {
				t.Fatalf("InRunningWindow(%q, %q, %s) = %t, want %t", tt.start, tt.stop, tt.now, got, tt.want)
			}
		})
	}
}

func BenchmarkInRunningWindowBoundaryCases(b *testing.B) {
	loc, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		b.Fatal(err)
	}
	for _, tt := range []struct {
		name, start, stop string
		now               time.Time
	}{
		{"half-hour fallback", "45 1 * * *", "0 2 * * *", time.Date(2026, time.April, 5, 2, 15, 0, 0, loc)},
		{"leap century", "0 12 29 2 *", "0 13 29 2 *", time.Date(2104, time.February, 29, 12, 30, 0, 0, time.UTC)},
		{"impossible", "0 0 30 2 *", "0 0 * * *", time.Date(2026, time.December, 1, 12, 0, 0, 0, loc)},
		{"every minute", "* * * * *", "0 * * * *", time.Date(2026, time.December, 1, 12, 30, 0, 0, loc)},
	} {
		b.Run(tt.name, func(b *testing.B) {
			for range b.N {
				InRunningWindow(tt.start, tt.stop, tt.now)
			}
		})
	}
}
