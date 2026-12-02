package scheduler

import (
	"testing"
	"time"
)

func TestLastOccurrenceMatchesForwardWalk(t *testing.T) {
	for _, tt := range []struct {
		name, expression, timezone, now string
		lookback                        time.Duration
	}{
		{"frequent", "*/5 * * * *", "Asia/Shanghai", "2026-12-01T13:32:18+08:00", 4 * time.Hour},
		{"monthly", "0 0 15 * *", "Asia/Shanghai", "2026-12-01T13:32:18+08:00", 60 * 24 * time.Hour},
		{"weekdays", "0 9 * * MON-FRI", "America/New_York", "2026-12-07T15:00:00Z", 14 * 24 * time.Hour},
		{"spring gap", "30 2 * * *", "America/New_York", "2026-03-08T07:30:00Z", 96 * time.Hour},
		{"fall repeat", "30 1 * * *", "America/New_York", "2026-11-01T06:40:00Z", 96 * time.Hour},
		{"explicit timezone", "CRON_TZ=Asia/Shanghai 0 0 15 * *", "UTC", "2026-12-14T16:00:00Z", 60 * 24 * time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			loc, err := time.LoadLocation(tt.timezone)
			if err != nil {
				t.Fatal(err)
			}
			now = now.In(loc)
			schedule, err := Parse(tt.expression)
			if err != nil {
				t.Fatal(err)
			}
			var want time.Time
			for next := schedule.Next(now.Add(-tt.lookback)); !next.IsZero() && !next.After(now); next = schedule.Next(next) {
				want = next
			}
			if want.IsZero() {
				t.Fatal("reference window contains no occurrence")
			}
			if got := lastOccurrence(schedule, now); !got.Equal(want) {
				t.Fatalf("lastOccurrence()=%v, forward walk=%v", got, want)
			}
		})
	}
}

func TestLastOccurrenceCoversNonLeapCentury(t *testing.T) {
	schedule, err := Parse("0 0 29 2 *")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2103, time.December, 1, 12, 0, 0, 0, time.UTC)
	want := time.Date(2096, time.February, 29, 0, 0, 0, 0, time.UTC)
	if got := lastOccurrence(schedule, now); !got.Equal(want) {
		t.Fatalf("lastOccurrence()=%v, want %v", got, want)
	}
}

func BenchmarkInRunningWindowMonthly(b *testing.B) {
	now := time.Date(2026, time.December, 1, 13, 32, 18, 0, time.FixedZone("CST", 8*3600))
	for range b.N {
		InRunningWindow("0 0 15 * *", "0 0 1 * *", now)
	}
}
