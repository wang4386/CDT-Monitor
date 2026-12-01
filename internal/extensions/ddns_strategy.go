package extensions

import (
	"fmt"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/scheduler"
)

// stopLeadTime is how long before a scheduled stop the DDNS selection
// already moves away from the instance, so the DNS never points at an
// instance that is about to be stopped by its own schedule.
const stopLeadTime = 10 * time.Minute

// candidateInfo is everything the selection strategy needs about one
// orchestration member for a single sync pass.
type candidateInfo struct {
	ID       int64
	Healthy  bool   // running, has the right IP family, probe passed
	Reason   string // why it is not healthy (when Healthy is false)
	IP       string
	UsedGB   float64
	MaxGB    float64
	InWindow bool // inside its advanced-schedule window (always true without cron schedules)
	StopSoon bool // scheduled stop fires within stopLeadTime while in window
}

func (c candidateInfo) usedPercent() float64 {
	if c.MaxGB <= 0 {
		return 0 // unlimited quota never exhausts
	}
	return c.UsedGB / c.MaxGB * 100
}

type candidateChoice struct {
	Index  int    // index into the candidates slice, -1 when none is usable
	Reason string // human-readable decision note for logs
}

// chooseCandidate picks the orchestration member a record should point at.
// Strategies (record.Strategy):
//   - priority: first eligible member wins (the original failover chain),
//   - balance: keep the active member until another eligible member's
//     monthly usage is lower by more than BalanceThresholdGB,
//   - exhaust: keep the active member until its usage reaches
//     ExhaustPercent of its quota, then move down the priority list.
//
// In every strategy a member whose scheduled stop is imminent yields to
// the best member that is not about to stop.
func chooseCandidate(rec *ddns.RecordConfig, cands []candidateInfo) candidateChoice {
	eligible := make([]int, 0, len(cands))
	for i, c := range cands {
		if c.Healthy && c.InWindow {
			eligible = append(eligible, i)
		}
	}
	if len(eligible) == 0 {
		return candidateChoice{Index: -1}
	}
	activeIdx := -1
	for _, i := range eligible {
		if cands[i].ID == rec.ActiveAccountID {
			activeIdx = i
			break
		}
	}

	var pick int
	var reason string
	switch rec.Strategy {
	case "balance":
		minIdx := eligible[0]
		for _, i := range eligible[1:] {
			if cands[i].UsedGB < cands[minIdx].UsedGB {
				minIdx = i
			}
		}
		switch {
		case activeIdx < 0:
			pick, reason = minIdx, fmt.Sprintf("差值策略：选用量最低 #%d（%.1f GB）", cands[minIdx].ID, cands[minIdx].UsedGB)
		case cands[activeIdx].UsedGB-cands[minIdx].UsedGB > rec.BalanceThresholdGB:
			pick, reason = minIdx, fmt.Sprintf("差值策略：当前 #%d 与最低用量 #%d 相差 %.1f GB 超过阈值 %.1f GB，切换",
				cands[activeIdx].ID, cands[minIdx].ID, cands[activeIdx].UsedGB-cands[minIdx].UsedGB, rec.BalanceThresholdGB)
		default:
			pick, reason = activeIdx, "差值策略：差值未超阈值，保持当前"
		}
	case "exhaust":
		limit := rec.ExhaustPercent
		switch {
		case activeIdx >= 0 && cands[activeIdx].usedPercent() < limit:
			pick, reason = activeIdx, fmt.Sprintf("耗尽策略：当前 #%d 用量 %.0f%% 未达 %.0f%%，保持", cands[activeIdx].ID, cands[activeIdx].usedPercent(), limit)
		default:
			pick = -1
			for _, i := range eligible {
				if cands[i].usedPercent() < limit {
					pick = i
					break
				}
			}
			if pick < 0 {
				pick = eligible[0]
				reason = "耗尽策略：全部成员均接近耗尽，回退优先级首位"
			} else if activeIdx >= 0 {
				reason = fmt.Sprintf("耗尽策略：当前 #%d 用量已达 %.0f%%，切换至 #%d", cands[activeIdx].ID, cands[activeIdx].usedPercent(), cands[pick].ID)
			} else {
				reason = fmt.Sprintf("耗尽策略：选用 #%d", cands[pick].ID)
			}
		}
	default: // priority
		pick = eligible[0]
		reason = "优先级策略"
	}

	// Imminent scheduled stop: hand over early to the best member that is
	// not about to stop, using the same strategy preference.
	if cands[pick].StopSoon {
		if alt := alternativeWithoutStop(rec, cands, eligible, pick); alt >= 0 {
			reason = fmt.Sprintf("编排联动：#%d 将在 %s 内按计划停机，提前切换至 #%d", cands[pick].ID, stopLeadTime, cands[alt].ID)
			pick = alt
		}
	}
	return candidateChoice{Index: pick, Reason: reason}
}

// alternativeWithoutStop re-runs the strategy preference restricted to
// members that are not about to stop; -1 when there is no such member.
func alternativeWithoutStop(rec *ddns.RecordConfig, cands []candidateInfo, eligible []int, current int) int {
	rest := make([]int, 0, len(eligible))
	for _, i := range eligible {
		if i != current && !cands[i].StopSoon {
			rest = append(rest, i)
		}
	}
	if len(rest) == 0 {
		return -1
	}
	switch rec.Strategy {
	case "balance":
		best := rest[0]
		for _, i := range rest[1:] {
			if cands[i].UsedGB < cands[best].UsedGB {
				best = i
			}
		}
		return best
	case "exhaust":
		for _, i := range rest {
			if cands[i].usedPercent() < rec.ExhaustPercent {
				return i
			}
		}
		return rest[0]
	default:
		return rest[0]
	}
}

// scheduleWindow reports whether an instance with advanced-schedule cron
// expressions is currently inside its start/stop window, and whether its
// stop fires within stopLeadTime. Accounts without both expressions (or
// with unparseable ones) are always in window: the extension never
// second-guesses schedules it cannot read.
func scheduleWindow(startExpr, stopExpr string, now time.Time) (inWindow, stopSoon bool) {
	if startExpr == "" || stopExpr == "" {
		return true, false
	}
	start, err1 := scheduler.Parse(startExpr)
	stop, err2 := scheduler.Parse(stopExpr)
	if err1 != nil || err2 != nil {
		return true, false
	}
	lastStart := lastFiring(start, now)
	lastStop := lastFiring(stop, now)
	if lastStart.IsZero() && lastStop.IsZero() {
		return true, false
	}
	if !lastStart.After(lastStop) {
		return false, false
	}
	nextStop := stop.Next(now)
	if !nextStop.IsZero() && nextStop.Sub(now) <= stopLeadTime {
		return true, true
	}
	return true, false
}

// lastFiring returns the most recent firing of the schedule at or before
// now, looking back at most 8 days (cron schedules here are daily or
// denser; anything sparser is treated as undetermined).
func lastFiring(schedule cron.Schedule, now time.Time) time.Time {
	t := schedule.Next(now.Add(-8 * 24 * time.Hour))
	var last time.Time
	for i := 0; i < 20000 && !t.IsZero() && !t.After(now); i++ {
		last = t
		t = schedule.Next(t)
	}
	return last
}
