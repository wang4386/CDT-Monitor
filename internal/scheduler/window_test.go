package scheduler

import (
	"testing"
	"time"
)

func TestInRunningWindow(t *testing.T) {
	tests := []struct {
		name, start, stop, now string
		want                   bool
	}{
		{"monthly off", "0 0 15 * *", "0 0 1 * *", "2026-12-01T13:32:18+08:00", false},
		{"monthly before start", "0 0 15 * *", "0 0 1 * *", "2026-12-14T23:59:59+08:00", false},
		{"monthly start inclusive", "0 0 15 * *", "0 0 1 * *", "2026-12-15T00:00:00+08:00", true},
		{"monthly running", "0 0 15 * *", "0 0 1 * *", "2026-12-20T12:00:00+08:00", true},
		{"cross year running", "0 0 15 * *", "0 0 1 * *", "2026-12-31T23:59:59+08:00", true},
		{"monthly stop exclusive", "0 0 15 * *", "0 0 1 * *", "2027-01-01T00:00:00+08:00", false},
		{"opposite half running", "0 0 1 * *", "0 0 15 * *", "2026-12-01T13:32:18+08:00", true},
		{"daily overnight running", "0 22 * * *", "0 6 * * *", "2026-12-02T03:00:00+08:00", true},
		{"daily overnight off", "0 22 * * *", "0 6 * * *", "2026-12-02T12:00:00+08:00", false},
		{"nonalternating stopped", "0 9 * * *", "0 10 * * MON", "2026-12-07T11:00:00+08:00", false},
		{"nonalternating running", "0 9 * * *", "0 10 * * MON", "2026-12-08T11:00:00+08:00", true},
		{"simultaneous stop wins", "0 0 15 * *", "0 0 15 * *", "2026-12-15T00:00:00+08:00", false},
		{"frequent schedule", "* * * * *", "0 * * * *", "2026-12-01T12:01:20+08:00", true},
		{"missing start", "", "0 0 1 * *", "2026-12-01T13:00:00+08:00", false},
		{"start-only remains running", "0 0 15 * *", "", "2026-12-20T13:00:00+08:00", true},
		{"empty pair", "", "", "2026-12-20T13:00:00+08:00", false},
		{"invalid start", "invalid", "0 0 1 * *", "2026-12-20T13:00:00+08:00", false},
		{"invalid stop", "0 0 15 * *", "invalid", "2026-12-20T13:00:00+08:00", false},
		{"impossible start", "0 0 30 2 *", "0 0 1 * *", "2026-12-20T13:00:00+08:00", false},
		{"impossible stop", "0 0 15 * *", "0 0 30 2 *", "2026-12-20T13:00:00+08:00", false},
		{"leap century previous occurrence", "0 0 29 2 *", "0 0 1 3 *", "2100-02-28T12:00:00Z", false},
		{"leap day running", "0 0 29 2 *", "0 0 1 3 *", "2104-02-29T12:00:00Z", true},
	}
	for _, tt := range tests {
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

func TestInRunningWindowUsesTimezoneAndDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 02:30 never occurs on spring-forward Sunday. Saturday's stop is the
	// most recent action, so a missing Sunday start must not enable keepalive.
	now := time.Date(2026, time.March, 8, 3, 30, 0, 0, loc)
	if InRunningWindow("30 2 * * *", "0 4 * * *", now) {
		t.Fatal("must not invent a start during the skipped DST hour")
	}
	if !InRunningWindow("0 9 * * MON", "0 17 * * FRI", time.Date(2026, time.December, 7, 9, 0, 0, 0, loc)) {
		t.Fatal("must use the supplied local timezone")
	}
}
