package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/notify"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

type keepAliveTestProvider struct {
	billingTestProvider
	actions []string
}

func (p *keepAliveTestProvider) GetInstanceDetails(context.Context, domain.Account, string) (domain.InstanceDetails, error) {
	return domain.InstanceDetails{Status: domain.StatusStopped}, nil
}

func (p *keepAliveTestProvider) ControlInstance(_ context.Context, _ domain.Account, _, action, _ string) error {
	p.actions = append(p.actions, action)
	return nil
}

func TestProcessAccountCronKeepAliveWindow(t *testing.T) {
	trueValue, falseValue := true, false
	for _, tt := range []struct {
		name            string
		inside          bool
		globalKeepAlive bool
		keepAlive       *bool
		maxTraffic      float64
		wantStart       bool
	}{
		{"outside", false, true, nil, 200, false},
		{"inside", true, true, nil, 200, true},
		{"global disabled", true, false, nil, 200, false},
		{"instance disabled", true, true, &falseValue, 200, false},
		{"instance enabled", true, false, &trueValue, 200, true},
		{"threshold exceeded", true, true, nil, 1, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			ctx := t.Context()
			now := time.Now().UTC()
			cronAt := func(at time.Time) string {
				return fmt.Sprintf("%d %d %d %d *", at.Minute(), at.Hour(), at.Day(), at.Month())
			}
			// Keep both occurrences away from the ten-minute catch-up window.
			start, stop := cronAt(now.Add(2*time.Hour)), cronAt(now.Add(-2*time.Hour))
			if tt.inside {
				start, stop = stop, start
			}
			cfg := domain.Config{
				AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
				ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
				APIInterval: 600, Timezone: "UTC", KeepAlive: tt.globalKeepAlive,
				Accounts: []domain.Account{{
					AccessKeyID: "LTAI_KEEPALIVE_TEST", AccessKeySecret: "secret",
					RegionID: "cn-hongkong", InstanceID: "i-test", MaxTraffic: tt.maxTraffic,
					ScheduleEnabled: true, ScheduleMode: "advanced", KeepAlive: tt.keepAlive,
					StartCron: start, StopCron: stop,
				}},
			}
			if err := st.Setup(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			accounts, err := st.ListAccounts(ctx)
			if err != nil || len(accounts) != 1 {
				t.Fatalf("accounts=%v err=%v", accounts, err)
			}
			client := &keepAliveTestProvider{}
			// A newly constructed engine must recover the window from its
			// configuration, without any in-memory scheduled-action history.
			eng := New(st, provider.NewRegistry(client), notify.New(), slog.Default(), 1)
			message, err := eng.processAccount(ctx, accounts[0].ID, true)
			if err != nil {
				t.Fatal(err)
			}
			wantActions := 0
			if tt.wantStart {
				wantActions = 1
			}
			if len(client.actions) != wantActions || strings.Contains(message, "keepalive_start") != tt.wantStart {
				t.Fatalf("actions=%v message=%q, wantStart=%t", client.actions, message, tt.wantStart)
			}
			if tt.wantStart && client.actions[0] != "start" {
				t.Fatalf("unexpected action: %v", client.actions)
			}
			account, err := st.GetAccount(ctx, accounts[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if account.LastKeepAliveAt.IsZero() == tt.wantStart {
				t.Fatalf("last keepalive timestamp=%v, wantStart=%t", account.LastKeepAliveAt, tt.wantStart)
			}
		})
	}
}

func TestInKeepAliveWindowHonorsScheduleMode(t *testing.T) {
	now := time.Date(2026, time.December, 1, 13, 0, 0, 0, time.FixedZone("CST", 8*3600))
	for _, tt := range []struct {
		name    string
		account domain.Account
		want    bool
	}{
		{"disabled schedule", domain.Account{StartCron: "invalid"}, true},
		{"simple inside ignores retained cron", domain.Account{ScheduleEnabled: true, ScheduleMode: "simple", StartTime: "08:00", StopTime: "17:00", StartCron: "0 0 15 * *", StopCron: "0 0 1 * *"}, true},
		{"simple outside", domain.Account{ScheduleEnabled: true, ScheduleMode: "simple", StartTime: "17:00", StopTime: "08:00"}, false},
		{"legacy simple inside", domain.Account{ScheduleEnabled: true, StartTime: "08:00", StopTime: "17:00"}, true},
		{"legacy cron outside", domain.Account{ScheduleEnabled: true, StartCron: "0 0 15 * *", StopCron: "0 0 1 * *"}, false},
		{"legacy cron inside", domain.Account{ScheduleEnabled: true, StartCron: "0 0 1 * *", StopCron: "0 0 15 * *"}, true},
		{"advanced outside ignores retained times", domain.Account{ScheduleEnabled: true, ScheduleMode: "advanced", StartTime: "08:00", StopTime: "17:00", StartCron: "0 0 15 * *", StopCron: "0 0 1 * *"}, false},
		{"advanced empty fails closed", domain.Account{ScheduleEnabled: true, ScheduleMode: "advanced", StartTime: "08:00", StopTime: "17:00"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := inKeepAliveWindow(tt.account, now); got != tt.want {
				t.Fatalf("inKeepAliveWindow()=%t, want %t", got, tt.want)
			}
		})
	}
}

type keepAliveTestClock struct {
	mu      sync.Mutex
	current time.Time
}

func (c *keepAliveTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *keepAliveTestClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = now
}

type keepAliveQueryTestProvider struct {
	keepAliveTestProvider
	afterTraffic func()
	afterDetails func()
}

func (p *keepAliveQueryTestProvider) GetUsage(ctx context.Context, account domain.Account, secret string, opts provider.UsageOptions) (domain.UsageReading, error) {
	if p.afterTraffic != nil {
		p.afterTraffic()
	}
	return p.billingTestProvider.GetUsage(ctx, account, secret, opts)
}

func (p *keepAliveQueryTestProvider) GetInstanceDetails(ctx context.Context, account domain.Account, secret string) (domain.InstanceDetails, error) {
	if p.afterDetails != nil {
		p.afterDetails()
	}
	return p.keepAliveTestProvider.GetInstanceDetails(ctx, account, secret)
}

func newKeepAliveBoundaryEngine(t *testing.T, mode string, clock *keepAliveTestClock) (*Engine, *keepAliveQueryTestProvider, domain.Account) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai", KeepAlive: true, EnableBilling: true,
		Accounts: []domain.Account{{
			AccessKeyID: "LTAI_KEEPALIVE_BOUNDARY", AccessKeySecret: "secret",
			RegionID: "cn-hongkong", InstanceID: "i-test", MaxTraffic: 200,
			ScheduleEnabled: true, ScheduleMode: mode,
			StartTime: "22:00", StopTime: "00:01", StartCron: "0 22 * * *", StopCron: "1 0 * * *",
		}},
	}
	// Queue notifications locally so an unintended keepalive event is observable.
	config.Notifications.Webhook.Enabled = true
	config.Notifications.Webhook.URL = "https://example.invalid/keepalive"
	if err := st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts=%v err=%v", accounts, err)
	}
	client := &keepAliveQueryTestProvider{}
	eng := New(st, provider.NewRegistry(client), notify.New(), slog.Default(), 1)
	eng.now = clock.Now
	return eng, client, accounts[0]
}

func assertKeepAliveBoundaryResult(t *testing.T, eng *Engine, client *keepAliveQueryTestProvider, accountID int64, entry time.Time, message string, wantStart bool) {
	t.Helper()
	wantCount, wantStatus := 0, domain.StatusStopped
	if wantStart {
		wantCount, wantStatus = 1, domain.StatusStarting
	}
	if len(client.actions) != wantCount || (wantStart && client.actions[0] != "start") || strings.Contains(message, "keepalive_start") != wantStart {
		t.Errorf("actions=%v message=%q, wantStart=%t", client.actions, message, wantStart)
	}
	account, err := eng.store.GetAccount(t.Context(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	if account.LastKeepAliveAt.IsZero() == wantStart || account.InstanceStatus != wantStatus {
		t.Errorf("keepalive timestamp=%v status=%s, wantStart=%t status=%s", account.LastKeepAliveAt, account.InstanceStatus, wantStart, wantStatus)
	}
	var eventCount, outboxCount int
	if err := eng.store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM action_events WHERE account_id=? AND type='keepalive'`, accountID).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if err := eng.store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM notification_outbox`).Scan(&outboxCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != wantCount || outboxCount != wantCount {
		t.Errorf("keepalive events=%d outbox=%d, want %d", eventCount, outboxCount, wantCount)
	}
	if wantStart {
		var key string
		if err := eng.store.DB().QueryRowContext(t.Context(), `SELECT event_key FROM action_events WHERE account_id=? AND type='keepalive'`, accountID).Scan(&key); err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("keepalive:%d:%s", accountID, entry.Format("200601021504")); key != want {
			t.Errorf("keepalive key=%q, want original entry key %q", key, want)
		}
	}
	// A skipped keepalive must not skip billing or the final heartbeat.
	var balance domain.BillingBalance
	if ok, err := eng.store.BillingCache(t.Context(), accountID, "balance", "", time.Hour, &balance); err != nil || !ok || balance.Amount != 123.45 {
		t.Errorf("balance cache ok=%t value=%#v err=%v", ok, balance, err)
	}
	var bill domain.BillingBill
	if ok, err := eng.store.BillingCache(t.Context(), accountID, "instance_bill", entry.Format("2006-01"), time.Hour, &bill); err != nil || !ok || bill.TotalCost != 23.456 {
		t.Errorf("bill cache ok=%t value=%#v err=%v", ok, bill, err)
	}
	logs, err := eng.store.ListLogs(t.Context(), "heartbeat", 10)
	if err != nil || len(logs) != 1 || logs[0].Message != message {
		t.Errorf("heartbeat logs=%v err=%v, want message=%q", logs, err, message)
	}
}

func TestProcessAccountKeepAliveProviderQueryCrossesStop(t *testing.T) {
	for _, mode := range []string{"advanced", "simple"} {
		for _, query := range []string{"traffic", "details"} {
			t.Run(mode+"/"+query, func(t *testing.T) {
				// Both schedule occurrences are outside the ten-minute catch-up window.
				entry := time.Date(2000, time.January, 1, 0, 0, 59, 0, time.FixedZone("CST", 8*3600))
				clock := &keepAliveTestClock{current: entry.UTC()}
				eng, provider, account := newKeepAliveBoundaryEngine(t, mode, clock)
				advance := func() { clock.Set(entry.Add(2 * time.Second).UTC()) }
				if query == "traffic" {
					provider.afterTraffic = advance
				} else {
					provider.afterDetails = advance
				}
				message, err := eng.processAccount(t.Context(), account.ID, true)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("entry=%s after_query=%s actions=%v", entry.Format(time.RFC3339), clock.Now().In(entry.Location()).Format(time.RFC3339), provider.actions)
				assertKeepAliveBoundaryResult(t, eng, provider, account.ID, entry, message, false)
			})
		}
	}
}

func TestProcessAccountKeepAliveActionRecordCrossesStop(t *testing.T) {
	for _, mode := range []string{"advanced", "simple"} {
		t.Run(mode, func(t *testing.T) {
			entry := time.Date(2000, time.January, 1, 0, 0, 59, 0, time.FixedZone("CST", 8*3600))
			clock := &keepAliveTestClock{current: entry.UTC()}
			eng, provider, account := newKeepAliveBoundaryEngine(t, mode, clock)
			key := fmt.Sprintf("keepalive:%d:%s", account.ID, entry.Format("200601021504"))
			var pendingSeen atomic.Bool
			eng.now = func() time.Time {
				var count int
				if err := eng.store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM action_events WHERE event_key=? AND status='attempting'`, key).Scan(&count); err != nil {
					t.Errorf("observe pending keepalive: %v", err)
				}
				if count == 1 {
					pendingSeen.Store(true)
					// Advance only after the action is durably recorded, to the exact stop boundary.
					clock.Set(entry.Add(time.Second).UTC())
				}
				return clock.Now()
			}
			message, err := eng.processAccount(t.Context(), account.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("pending_seen=%t dispatch_time=%s actions=%v", pendingSeen.Load(), clock.Now().In(entry.Location()).Format(time.RFC3339), provider.actions)
			if !pendingSeen.Load() {
				t.Error("keepalive time was not rechecked after recording the pending action")
			}
			assertKeepAliveBoundaryResult(t, eng, provider, account.ID, entry, message, false)
		})
	}
}

func TestProcessAccountKeepAliveProviderQueryEntersOrStaysInWindow(t *testing.T) {
	location := time.FixedZone("CST", 8*3600)
	for _, mode := range []string{"advanced", "simple"} {
		for _, tt := range []struct {
			name  string
			entry time.Time
		}{
			{"crosses start", time.Date(2000, time.January, 1, 21, 59, 59, 0, location)},
			{"stays inside", time.Date(2000, time.January, 1, 23, 0, 0, 0, location)},
			{"inside across month", time.Date(2000, time.January, 31, 23, 59, 59, 0, location)},
		} {
			t.Run(mode+"/"+tt.name, func(t *testing.T) {
				clock := &keepAliveTestClock{current: tt.entry.UTC()}
				eng, provider, account := newKeepAliveBoundaryEngine(t, mode, clock)
				provider.afterTraffic = func() { clock.Set(tt.entry.Add(2 * time.Second).UTC()) }
				message, err := eng.processAccount(t.Context(), account.ID, true)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("entry=%s after_query=%s actions=%v", tt.entry.Format(time.RFC3339), clock.Now().In(location).Format(time.RFC3339), provider.actions)
				assertKeepAliveBoundaryResult(t, eng, provider, account.ID, tt.entry, message, true)
			})
		}
	}
}
