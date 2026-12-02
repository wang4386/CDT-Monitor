package scheduler

import (
	"time"

	"github.com/robfig/cron/v3"
)

// InRunningWindow reports whether the latest scheduled action at or before now
// is a start. A simultaneous stop takes precedence. A start-only schedule has
// no closing boundary. Missing starts, invalid expressions, and unsatisfiable
// schedules fail closed instead of enabling unrestricted keepalive.
func InRunningWindow(startExpression, stopExpression string, now time.Time) bool {
	start, err := Parse(startExpression)
	if err != nil {
		return false
	}
	var stop cron.Schedule
	if stopExpression != "" {
		stop, err = Parse(stopExpression)
		if err != nil {
			return false
		}
	}
	lastStart := lastOccurrence(start, now)
	if lastStart.IsZero() {
		return false
	}
	if stop == nil {
		return true
	}
	lastStop := lastOccurrence(stop, now)
	return !lastStop.IsZero() && lastStart.After(lastStop)
}

// lastOccurrence searches calendar fields backwards, without relying on Next's
// DST-sensitive forward stepping. Include the whole eighth preceding year so an
// eight-year leap-day gap cannot fall between normalized AddDate boundaries.
func lastOccurrence(schedule cron.Schedule, now time.Time) time.Time {
	spec, ok := schedule.(*cron.SpecSchedule)
	if !ok {
		return time.Time{}
	}
	loc := spec.Location
	if loc == time.Local {
		loc = now.Location()
	}
	now = now.In(loc)
	cutoff := time.Date(now.Year()-8, time.January, 1, 0, 0, 0, 0, loc)
	for upper := now; !upper.Before(cutoff); {
		// Within a zone interval, local wall time is monotonic. Search its
		// calendar in UTC, then undo the offset. Visiting intervals backwards
		// handles both sides of a repeated hour and never invents skipped times.
		start, _ := upper.ZoneBounds()
		lower := cutoff
		if start.After(lower) {
			lower = start
		}
		_, seconds := upper.Zone()
		offset := time.Duration(seconds) * time.Second
		wallUpper := upper.UTC().Add(offset)
		wallLower := lower.UTC().Add(offset)
		if wall := lastCalendarOccurrence(spec, wallLower, wallUpper); !wall.IsZero() {
			return wall.Add(-offset).In(loc)
		}
		if !start.After(cutoff) {
			break
		}
		upper = start.Add(-time.Nanosecond).In(loc)
	}
	return time.Time{}
}

// lastCalendarOccurrence matches wall-clock fields in an offset-free interval.
// Only matching dates inspect hour/minute fields; no multi-year minute scan is
// needed. The parser always supplies second=0 for our five-field expressions.
func lastCalendarOccurrence(spec *cron.SpecSchedule, lower, upper time.Time) time.Time {
	firstDay := time.Date(lower.Year(), lower.Month(), lower.Day(), 0, 0, 0, 0, time.UTC)
	day := time.Date(upper.Year(), upper.Month(), upper.Day(), 0, 0, 0, 0, time.UTC)
	for ; !day.Before(firstDay); day = day.AddDate(0, 0, -1) {
		if spec.Month&(1<<uint(day.Month())) == 0 {
			continue
		}
		dom := spec.Dom&(1<<uint(day.Day())) != 0
		dow := spec.Dow&(1<<uint(day.Weekday())) != 0
		// robfig/cron v3 marks unstepped '*' and '?' with bit 63. If
		// either day field is a wildcard, both must match; otherwise OR.
		const starBit uint64 = 1 << 63
		matchesDay := dom || dow
		if (spec.Dom|spec.Dow)&starBit != 0 {
			matchesDay = dom && dow
		}
		if !matchesDay {
			continue
		}
		for hour := 23; hour >= 0; hour-- {
			if spec.Hour&(1<<uint(hour)) == 0 {
				continue
			}
			for minute := 59; minute >= 0; minute-- {
				if spec.Minute&(1<<uint(minute)) == 0 {
					continue
				}
				candidate := day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
				if candidate.After(upper) {
					continue
				}
				if candidate.Before(lower) {
					return time.Time{}
				}
				return candidate
			}
		}
	}
	return time.Time{}
}
