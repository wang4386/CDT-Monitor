package extensions

import (
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
)

func healthyCand(id int64, used, max float64) candidateInfo {
	return candidateInfo{ID: id, Healthy: true, IP: "1.1.1.1", UsedGB: used, MaxGB: max, InWindow: true}
}

func TestChooseCandidatePriority(t *testing.T) {
	rec := &ddns.RecordConfig{Strategy: "priority", ActiveAccountID: 2}
	cands := []candidateInfo{healthyCand(1, 0, 100), healthyCand(2, 0, 100)}
	if got := chooseCandidate(rec, cands); got.Index != 0 {
		t.Fatalf("priority should pick first eligible, got %d", got.Index)
	}
	// Out-of-window first member is skipped.
	cands[0].InWindow = false
	if got := chooseCandidate(rec, cands); got.Index != 1 {
		t.Fatalf("priority should skip out-of-window member, got %d", got.Index)
	}
	// Nobody eligible.
	cands[1].Healthy = false
	if got := chooseCandidate(rec, cands); got.Index != -1 {
		t.Fatalf("expected -1, got %d", got.Index)
	}
}

func TestChooseCandidateBalance(t *testing.T) {
	rec := &ddns.RecordConfig{Strategy: "balance", BalanceThresholdGB: 10, ActiveAccountID: 1}
	// Active 50 GB, other 45 GB: difference 5 <= 10, keep active.
	cands := []candidateInfo{healthyCand(1, 50, 1000), healthyCand(2, 45, 1000)}
	if got := chooseCandidate(rec, cands); got.Index != 0 {
		t.Fatalf("balance under threshold should keep active, got %d", got.Index)
	}
	// Active 50 GB, other 30 GB: difference 20 > 10, switch to the lowest.
	cands[1].UsedGB = 30
	if got := chooseCandidate(rec, cands); got.Index != 1 {
		t.Fatalf("balance over threshold should switch to lowest, got %d", got.Index)
	}
	// No active yet: pick lowest usage.
	rec.ActiveAccountID = 0
	cands[0].UsedGB = 80
	if got := chooseCandidate(rec, cands); got.Index != 1 {
		t.Fatalf("balance without active should pick lowest, got %d", got.Index)
	}
	// Active unhealthy: pick lowest among eligible.
	rec.ActiveAccountID = 1
	cands[0].Healthy = false
	cands = append(cands, healthyCand(3, 10, 1000))
	if got := chooseCandidate(rec, cands); got.Index != 2 {
		t.Fatalf("balance with unhealthy active should pick lowest eligible, got %d", got.Index)
	}
}

func TestChooseCandidateExhaust(t *testing.T) {
	rec := &ddns.RecordConfig{Strategy: "exhaust", ExhaustPercent: 95, ActiveAccountID: 1}
	// Active at 90% < 95%: keep.
	cands := []candidateInfo{healthyCand(1, 90, 100), healthyCand(2, 10, 100)}
	if got := chooseCandidate(rec, cands); got.Index != 0 {
		t.Fatalf("exhaust under limit should keep active, got %d", got.Index)
	}
	// Active at 96%: evict to the next non-exhausted member.
	cands[0].UsedGB = 96
	if got := chooseCandidate(rec, cands); got.Index != 1 {
		t.Fatalf("exhaust over limit should switch, got %d", got.Index)
	}
	// Everyone exhausted: fall back to priority order.
	cands[1].UsedGB = 99
	if got := chooseCandidate(rec, cands); got.Index != 0 {
		t.Fatalf("exhaust all-exhausted should fall back to first, got %d", got.Index)
	}
	// Unlimited quota (max 0) never exhausts.
	rec.ActiveAccountID = 2
	cands[1].MaxGB = 0
	if got := chooseCandidate(rec, cands); got.Index != 1 {
		t.Fatalf("unlimited member should be kept, got %d", got.Index)
	}
}

func TestChooseCandidateStopSoon(t *testing.T) {
	rec := &ddns.RecordConfig{Strategy: "priority"}
	first := healthyCand(1, 0, 100)
	first.StopSoon = true
	cands := []candidateInfo{first, healthyCand(2, 0, 100)}
	if got := chooseCandidate(rec, cands); got.Index != 1 {
		t.Fatalf("stop-soon member should yield, got %d", got.Index)
	}
	// Only member is stopping soon: no alternative, keep it.
	cands = cands[:1]
	if got := chooseCandidate(rec, cands); got.Index != 0 {
		t.Fatalf("sole stop-soon member should stay, got %d", got.Index)
	}
}

func TestScheduleWindow(t *testing.T) {
	loc := time.UTC
	// Daily window 08:00 -> 23:00.
	at := func(h, m int) time.Time { return time.Date(2026, 6, 15, h, m, 0, 0, loc) }
	if in, soon := scheduleWindow("0 8 * * *", "0 23 * * *", at(12, 0)); !in || soon {
		t.Fatalf("midday should be in window, not stopping soon: %v %v", in, soon)
	}
	if in, _ := scheduleWindow("0 8 * * *", "0 23 * * *", at(2, 0)); in {
		t.Fatal("02:00 should be outside the window")
	}
	if in, soon := scheduleWindow("0 8 * * *", "0 23 * * *", at(22, 55)); !in || !soon {
		t.Fatalf("22:55 should be in window and stopping soon: %v %v", in, soon)
	}
	// No schedules: always in window.
	if in, soon := scheduleWindow("", "", at(3, 0)); !in || soon {
		t.Fatal("empty schedules must not filter")
	}
	// Broken expression: do not filter.
	if in, _ := scheduleWindow("not cron", "0 23 * * *", at(3, 0)); !in {
		t.Fatal("unparseable schedules must not filter")
	}
}
