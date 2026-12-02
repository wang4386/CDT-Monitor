package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/aliyun"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/notify"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

type isolateTestProvider struct {
	traffic                float64
	status                 string
	publicIPv6             string
	securityGroups         []string
	hasSecondaryENI        bool
	ipv6ProtectedByDefault bool
	trafficErr             error
	detailsErr             error
	controlStopErr         error
	isolateErr             error
	isolateErrAfterTap     error
	restoreErr             error
	verifyPermErr          error
	verifyCalls            int
	verifiedSecrets        []string
	isolateCalls           int
	restoreCalls           int
	restoredTargets        []string
	controlCalls           []string
	origGroups             []string
}

func (p *isolateTestProvider) GetTraffic(context.Context, domain.Account, string) (float64, error) {
	if p.trafficErr != nil {
		return 0, p.trafficErr
	}
	return p.traffic, nil
}
func (p *isolateTestProvider) GetInstanceStatus(context.Context, domain.Account, string) (string, error) {
	return p.status, nil
}
func (p *isolateTestProvider) GetInstanceDetails(context.Context, domain.Account, string) (aliyun.InstanceDetails, error) {
	if p.detailsErr != nil {
		return aliyun.InstanceDetails{}, p.detailsErr
	}
	return aliyun.InstanceDetails{
		Status:           p.status,
		PublicIP:         "47.83.154.199",
		PublicIPv6:       p.publicIPv6,
		SecurityGroupIDs: p.securityGroups,
		HasSecondaryENI:  p.hasSecondaryENI,
	}, nil
}
func (p *isolateTestProvider) ControlInstance(_ context.Context, _ domain.Account, _ string, action, _ string) error {
	p.controlCalls = append(p.controlCalls, action)
	if action == "stop" && p.controlStopErr != nil {
		return p.controlStopErr
	}
	if action == "start" {
		p.status = domain.StatusStarting
	} else if action == "stop" {
		p.status = domain.StatusStopping
	}
	return nil
}
func (p *isolateTestProvider) GetAccountBalance(context.Context, domain.Account, string) (aliyun.BillingBalance, error) {
	return aliyun.BillingBalance{}, nil
}
func (p *isolateTestProvider) GetInstanceBill(context.Context, domain.Account, string, string) (aliyun.BillingBill, error) {
	return aliyun.BillingBill{}, nil
}
func (p *isolateTestProvider) IsolateInstanceNetwork(_ context.Context, acct domain.Account, _ string, beforeApply func(aliyun.IsolationState) error) (aliyun.IsolationState, error) {
	p.isolateCalls++
	if p.isolateErr != nil {
		return aliyun.IsolationState{}, p.isolateErr
	}
	orig := append([]string(nil), p.origGroups...)
	if len(orig) == 0 {
		orig = []string{"sg-orig-test"}
	}
	st := aliyun.IsolationState{
		InstanceID:       acct.InstanceID,
		RegionID:         acct.RegionID,
		IsolationGroupID: "sg-iso-test",
		OriginalGroupIDs: orig,
		Applied:          false,
		IPv6Protected:    acct.PublicIPv6 != "" || p.ipv6ProtectedByDefault,
	}
	if beforeApply != nil {
		if err := beforeApply(st); err != nil {
			return aliyun.IsolationState{}, err
		}
	}
	if p.isolateErrAfterTap != nil {
		return aliyun.IsolationState{}, p.isolateErrAfterTap
	}
	st.Applied = true
	return st, nil
}
func (p *isolateTestProvider) RestoreInstanceNetwork(_ context.Context, acct domain.Account, _ string, state aliyun.IsolationState) error {
	p.restoreCalls++
	p.restoredTargets = append(p.restoredTargets, acct.RegionID+":"+acct.InstanceID)
	if p.restoreErr != nil {
		return p.restoreErr
	}
	if state.IsolationGroupID != "sg-iso-test" || len(state.OriginalGroupIDs) == 0 {
		return fmt.Errorf("unexpected restore state: %+v", state)
	}
	return nil
}
func (p *isolateTestProvider) VerifyIsolationPermissions(_ context.Context, _ domain.Account, secret string) error {
	p.verifyCalls++
	p.verifiedSecrets = append(p.verifiedSecrets, secret)
	return p.verifyPermErr
}

func TestIsolationFailureFallback(t *testing.T) {
	for _, fallback := range []string{"", "stop_and_notify"} {
		t.Run("fallback="+fallback, func(t *testing.T) {
			ctx := t.Context()
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.Setup(ctx, domain.Config{
				AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
				ThresholdAction: "isolate_network", IsolationFailureAction: fallback, APIInterval: 600,
				KeepAlive: true, Timezone: "Asia/Shanghai",
				Notifications: domain.NotificationConfig{Webhook: domain.WebhookConfig{Enabled: true, URL: "https://example.invalid/notify"}},
				Accounts:      []domain.Account{{AccessKeyID: "ak", AccessKeySecret: "sk", RegionID: "cn-hongkong", InstanceID: "i-fallback", MaxTraffic: 200}},
			}); err != nil {
				t.Fatal(err)
			}
			config, err := st.GetConfig(ctx)
			if err != nil {
				t.Fatal(err)
			}
			accountID := config.Accounts[0].ID
			isolationErr := errors.New("Forbidden.RAM: LeaveSecurityGroup")
			provider := &isolateTestProvider{traffic: 195, status: domain.StatusRunning, isolateErr: isolationErr}
			eng := New(st, provider, notify.New(), slog.Default(), 1)

			if fallback == "" {
				if config.IsolationFailureAction != "notify_only" {
					t.Fatalf("expected older config to default to notify_only, got %q", config.IsolationFailureAction)
				}
				_, err := eng.processAccount(ctx, accountID, true)
				if !errors.Is(err, isolationErr) || len(provider.controlCalls) != 0 {
					t.Fatalf("notify-only changed instance state: err=%v controls=%v", err, provider.controlCalls)
				}
				return
			}

			execSQL := func(query string) {
				t.Helper()
				if err := st.WithTx(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, query)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			execSQL(`CREATE TRIGGER reject_isolation_state BEFORE UPDATE ON settings
				WHEN NEW.key LIKE 'net_isolate_account_%' AND NEW.value LIKE '%"applied":true%'
				BEGIN SELECT RAISE(ABORT, 'isolation state write failed'); END`)
			provider.isolateErr = nil
			if _, err := eng.processAccount(ctx, accountID, true); err == nil || !strings.Contains(err.Error(), "isolation state write failed") || len(provider.controlCalls) != 0 {
				t.Fatalf("local state error triggered a stop: err=%v controls=%v", err, provider.controlCalls)
			}
			execSQL("DROP TRIGGER reject_isolation_state")
			if err := st.ClearNetworkIsolationState(ctx, accountID); err != nil {
				t.Fatal(err)
			}
			provider.isolateErr = isolationErr
			provider.trafficErr = errors.New("traffic unavailable")
			if _, err := eng.processAccount(ctx, accountID, true); !errors.Is(err, isolationErr) || len(provider.controlCalls) != 0 {
				t.Fatalf("unconfirmed traffic triggered a stop: err=%v controls=%v", err, provider.controlCalls)
			}
			provider.trafficErr = nil
			stopErr := errors.New("temporary stop failure")
			provider.controlStopErr = stopErr
			_, err = eng.processAccount(ctx, accountID, true)
			if !errors.Is(err, stopErr) || len(provider.controlCalls) != 1 || provider.controlCalls[0] != "stop" {
				t.Fatalf("expected attempted fallback stop: err=%v controls=%v", err, provider.controlCalls)
			}
			provider.controlStopErr = nil
			provider.isolateErr = nil
			execSQL(`CREATE TRIGGER reject_fallback_outbox BEFORE INSERT ON notification_outbox
				BEGIN SELECT RAISE(ABORT, 'notification outbox write failed'); END`)
			result, err := eng.processAccount(ctx, accountID, true)
			if err == nil || !strings.Contains(err.Error(), "notification outbox write failed") || provider.isolateCalls != 3 || len(provider.controlCalls) != 2 {
				t.Fatalf("expected fallback stop retry: result=%q err=%v isolate=%d controls=%v", result, err, provider.isolateCalls, provider.controlCalls)
			}
			execSQL("DROP TRIGGER reject_fallback_outbox")
			provider.status = domain.StatusStopped
			result, err = eng.processAccount(ctx, accountID, true)
			if err != nil || provider.isolateCalls != 3 || len(provider.controlCalls) != 2 {
				t.Fatalf("expected instance to stay stopped: result=%q err=%v isolate=%d controls=%v", result, err, provider.isolateCalls, provider.controlCalls)
			}
			foundFallbackNotice := false
			for {
				entry, err := st.ClaimOutbox(ctx)
				if errors.Is(err, sql.ErrNoRows) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				foundFallbackNotice = foundFallbackNotice || strings.Contains(entry.Payload, "断网失败后已回退停机")
			}
			if !foundFallbackNotice {
				t.Fatal("fallback notification was not retried after the outbox recovered")
			}
			provider.traffic = 100
			result, err = eng.processAccount(ctx, accountID, true)
			if err != nil || !strings.Contains(result, "keepalive_start") {
				t.Fatalf("expected normal keepalive below threshold: result=%q err=%v", result, err)
			}
		})
	}
}

func TestIsolateNetworkThresholdKeepAliveAndAutoRestore(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "isolate_network",
		KeepAlive:        true,
		APIInterval:      60,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAItest", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-eip-old", MaxTraffic: 200, SiteType: "china"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	acctID := accts[0].ID

	// 1. Isolation failure emits threshold alert once (even on persistent retry failure) without blocking isolate retries.
	p := &isolateTestProvider{traffic: 192, status: domain.StatusRunning, isolateErr: errors.New("RAM permission denied")}
	eng := New(st, p, notify.New(), slog.Default(), 1)
	if _, err := eng.processAccount(ctx, acctID, true); err == nil {
		t.Fatal("expected isolate error")
	}
	// Second persistent failure must NOT emit a duplicate threshold warning log/alert.
	if _, err := eng.processAccount(ctx, acctID, true); err == nil {
		t.Fatal("expected second isolate error")
	}
	logs, _ := st.ListLogs(ctx, "", 20)
	warnCount := 0
	for _, l := range logs {
		if l.Type == "warning" && strings.Contains(l.Message, "达到") {
			warnCount++
		}
	}
	if warnCount != 1 {
		t.Fatalf("expected exactly 1 threshold warning across isolate retries, got %d (%+v)", warnCount, logs)
	}

	// 2. Retry succeeds without stopping ECS and records InstanceID in state.
	p.isolateErr = nil
	res, err := eng.processAccount(ctx, acctID, true)
	if err != nil {
		t.Fatalf("processAccount over-threshold isolate failed: %v", err)
	}
	if !strings.Contains(res, "threshold_isolate") || p.isolateCalls != 3 {
		t.Fatalf("expected threshold_isolate and 3 isolate calls, got res=%q calls=%d", res, p.isolateCalls)
	}
	for _, c := range p.controlCalls {
		if c == "stop" {
			t.Fatalf("isolate_network must NOT stop ECS instance: controlCalls=%v", p.controlCalls)
		}
	}
	isoState, iso, _ := st.GetNetworkIsolationState(ctx, acctID)
	if !iso || !isoState.Applied || isoState.InstanceID != "i-eip-old" || isoState.RegionID != "cn-hongkong" {
		t.Fatalf("expected Applied isolation state bound to cn-hongkong:i-eip-old, got iso=%v state=%+v", iso, isoState)
	}

	// 3. While over-threshold AND isolated, if instance stops, keep-alive still restarts it.
	p.status = domain.StatusStopped
	resKA, err := eng.processAccount(ctx, acctID, true)
	if err != nil {
		t.Fatalf("processAccount isolated keep-alive failed: %v", err)
	}
	if !strings.Contains(resKA, "keepalive_start") {
		t.Fatalf("expected keepalive_start while isolated, got %q", resKA)
	}

	// 4. Clearing InstanceID or changing RegionID while isolated restores the old cn-hongkong:i-eip-old target.
	cfg, _ := st.GetConfig(ctx)
	cfg.Accounts[0].InstanceID = ""
	cfg.Accounts[0].RegionID = "cn-tokyo"
	if err := st.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	p.status = domain.StatusRunning
	resRest, err := eng.processAccount(ctx, acctID, true)
	if err != nil {
		t.Fatalf("processAccount restore failed: %v", err)
	}
	if !strings.Contains(resRest, "network_restored") || p.restoreCalls != 1 || p.restoredTargets[0] != "cn-hongkong:i-eip-old" {
		t.Fatalf("expected restore on cn-hongkong:i-eip-old, got res=%q calls=%d targets=%v", resRest, p.restoreCalls, p.restoredTargets)
	}
	if _, isoAfter, _ := st.GetNetworkIsolationState(ctx, acctID); isoAfter {
		t.Fatal("expected isolation state cleared after restore")
	}
}

func TestIsolatePartialRetryPreservesGroupsAndPolicyToggleReisolates(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "isolate_network",
		APIInterval:      60,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAItest", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-eip-retry", MaxTraffic: 200, SiteType: "china"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	acctID := accts[0].ID

	// 1. First isolate saves snapshot [sg-orig-1, sg-orig-2] in beforeApply, then fails during LeaveSecurityGroup.
	p := &isolateTestProvider{
		traffic:            195,
		status:             domain.StatusRunning,
		origGroups:         []string{"sg-orig-1", "sg-orig-2"},
		isolateErrAfterTap: errors.New("LeaveSecurityGroup sg-orig-2 transient error"),
	}
	eng := New(st, p, notify.New(), slog.Default(), 1)
	if _, err := eng.processAccount(ctx, acctID, true); err == nil {
		t.Fatal("expected partial isolate error")
	}
	snap1, has1, _ := st.GetNetworkIsolationState(ctx, acctID)
	if !has1 || snap1.Applied {
		t.Fatalf("expected snapshot with Applied=false after beforeApply failure, got has=%v state=%+v", has1, snap1)
	}

	// 2. Partial retry only observes [sg-orig-2] still attached, must preserve BOTH [sg-orig-1, sg-orig-2].
	p.isolateErrAfterTap = nil
	p.origGroups = []string{"sg-orig-2"}
	res, err := eng.processAccount(ctx, acctID, true)
	if err != nil || !strings.Contains(res, "threshold_isolate") {
		t.Fatalf("expected retry to finish isolation, got res=%q err=%v", res, err)
	}
	snap2, has2, _ := st.GetNetworkIsolationState(ctx, acctID)
	if !has2 || !snap2.Applied || len(snap2.OriginalGroupIDs) != 2 || snap2.OriginalGroupIDs[0] != "sg-orig-1" || snap2.OriginalGroupIDs[1] != "sg-orig-2" {
		t.Fatalf("expected preserved [sg-orig-1 sg-orig-2] with Applied=true, got %+v", snap2)
	}

	// 3. Policy toggle isolate_network -> notify_only restores network even if restore fails with ErrNoValidOriginalGroups first.
	cfg, _ := st.GetConfig(ctx)
	cfg.ThresholdAction = "notify_only"
	if err := st.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	p.restoreErr = fmt.Errorf("%w: specified security group does not exist", aliyun.ErrNoValidOriginalGroups)
	if _, err := eng.processAccount(ctx, acctID, true); err != nil {
		t.Fatalf("unexpected error on restore failure log: %v", err)
	}
	if _, stillHas, _ := st.GetNetworkIsolationState(ctx, acctID); !stillHas {
		t.Fatal("ErrNoValidOriginalGroups must NOT discard stored isolation state")
	}

	// Clear error -> restore succeeds and deletes isolate_network active event.
	p.restoreErr = nil
	resToggleRestore, err := eng.processAccount(ctx, acctID, true)
	if err != nil || !strings.Contains(resToggleRestore, "network_restored") {
		t.Fatalf("expected network_restored after policy change, got res=%q err=%v", resToggleRestore, err)
	}

	// 4. Toggle back to isolate_network while still over threshold (even with ContinuousFuse=false) -> must re-isolate!
	cfg.ThresholdAction = "isolate_network"
	if err := st.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	p.origGroups = []string{"sg-orig-1", "sg-orig-2"}
	resReiso, err := eng.processAccount(ctx, acctID, true)
	if err != nil || !strings.Contains(resReiso, "threshold_isolate") {
		t.Fatalf("expected re-isolation after toggling back to isolate_network, got res=%q err=%v", resReiso, err)
	}
}

func TestIsolateRound3ReplacementKeepAliveEmptyIDUpgradeLegacyAndIPv6Reconcile(t *testing.T) {
	ctx := context.Background()

	// Part A: Failed restore on old isolated A must NOT allow keep-alive to start replacement stopped B;
	// InvalidInstanceId.NotFound clears A and isolates B cleanly.
	t.Run("ReplacementKeepAliveBlockedUntilDeletedOldCleared", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "isolate_network", KeepAlive: true,
			APIInterval: 60, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{AccessKeyID: "LTAItest", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-old", MaxTraffic: 200, SiteType: "china"}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID

		p := &isolateTestProvider{traffic: 195, status: domain.StatusRunning, ipv6ProtectedByDefault: true}
		eng := New(st, p, notify.New(), slog.Default(), 1)
		if _, err := eng.processAccount(ctx, acctID, true); err != nil {
			t.Fatalf("initial isolate failed: %v", err)
		}

		// Swap account to stopped replacement i-new while restore of i-old temporarily fails.
		cfg, _ := st.GetConfig(ctx)
		cfg.Accounts[0].InstanceID = "i-new"
		if err := st.SaveConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		p.status = domain.StatusStopped
		p.restoreErr = errors.New("aliyun transient error")
		_, _ = eng.processAccount(ctx, acctID, true)
		if len(p.controlCalls) != 0 {
			t.Fatalf("keep-alive must NOT start un-isolated replacement i-new while i-old restore failed: calls=%v", p.controlCalls)
		}

		// When i-old reports InvalidInstanceId.NotFound, engine clears A and immediately isolates i-new.
		p.restoreErr = errors.New("aliyun JoinSecurityGroup http 400: The specified InstanceId does not exist.")
		res, err := eng.processAccount(ctx, acctID, true)
		if err != nil || !strings.Contains(res, "threshold_isolate") {
			t.Fatalf("expected i-new to isolate after deleted i-old cleanup, got res=%q err=%v", res, err)
		}
		if len(p.controlCalls) == 0 || p.controlCalls[0] != "start" {
			t.Fatalf("expected i-new keep-alive start only after i-new was isolated, calls=%v", p.controlCalls)
		}
	})

	// Part B: Over-threshold with empty InstanceID & ContinuousFuse=false must still isolate once InstanceID is bound,
	// and later IPv6 discovery reconciles IPv6 drop rules.
	t.Run("EmptyInstanceIDThenBindAndIPv6Reconcile", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "isolate_network",
			APIInterval:     60, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{AccessKeyID: "LTAIempty", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "", MaxTraffic: 200, SiteType: "china"}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID
		p := &isolateTestProvider{traffic: 195, status: domain.StatusRunning, ipv6ProtectedByDefault: false}
		eng := New(st, p, notify.New(), slog.Default(), 1)

		if _, err := eng.processAccount(ctx, acctID, true); err != nil {
			t.Fatalf("blank instance process failed: %v", err)
		}
		if p.isolateCalls != 0 {
			t.Fatalf("expected 0 isolate calls while InstanceID is empty, got %d", p.isolateCalls)
		}

		// Bind InstanceID -> must isolate on next poll even though alert was already emitted with ContinuousFuse=false.
		cfg, _ := st.GetConfig(ctx)
		cfg.Accounts[0].InstanceID = "i-bound"
		if err := st.SaveConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		res, err := eng.processAccount(ctx, acctID, true)
		if err != nil || !strings.Contains(res, "threshold_isolate") || p.isolateCalls != 1 {
			t.Fatalf("expected bound instance to isolate, got res=%q calls=%d err=%v", res, p.isolateCalls, err)
		}
		snap, _, _ := st.GetNetworkIsolationState(ctx, acctID)
		if snap.IPv6Protected {
			t.Fatal("expected initial IPv6Protected=false before IPv6 discovery")
		}

		// Subsequent poll discovers IPv6 -> must reconcile and set IPv6Protected=true even with ContinuousFuse=false.
		p.publicIPv6 = "2001:db8::2"
		resIPv6, err := eng.processAccount(ctx, acctID, true)
		if err != nil || !strings.Contains(resIPv6, "threshold_isolate") || p.isolateCalls != 2 {
			t.Fatalf("expected IPv6 reconciliation isolate call, got res=%q calls=%d err=%v", resIPv6, p.isolateCalls, err)
		}
		snap2, _, _ := st.GetNetworkIsolationState(ctx, acctID)
		if !snap2.IPv6Protected {
			t.Fatal("expected IPv6Protected=true after IPv6 reconciliation")
		}
	})

	// Part C: Existing legacy threshold:<id>:active marker suppresses duplicate stop on upgrade with ContinuousFuse=false.
	t.Run("LegacyThresholdMarkerPreventsDuplicateStop", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "stop_and_notify",
			APIInterval:     60, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{AccessKeyID: "LTAIupg", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-upg", MaxTraffic: 200, SiteType: "china"}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID
		if _, err := st.RecordActionEvent(ctx, fmt.Sprintf("threshold:%d:active", acctID), acctID, "threshold", "detected", "97.00%"); err != nil {
			t.Fatal(err)
		}
		p := &isolateTestProvider{traffic: 195, status: domain.StatusRunning}
		eng := New(st, p, notify.New(), slog.Default(), 1)
		res, err := eng.processAccount(ctx, acctID, true)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(res, "threshold_stop") || len(p.controlCalls) != 0 {
			t.Fatalf("legacy threshold:<id>:active marker must suppress repeat stop on upgrade, got res=%q calls=%v", res, p.controlCalls)
		}
	})

	// Part D: Switching stop_and_notify -> isolate_network -> stop_and_notify (and notify_only -> stop_and_notify) MUST fire stop again.
	t.Run("PolicyChangeClearsThresholdMarkers", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "stop_and_notify", KeepAlive: true,
			APIInterval: 60, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{AccessKeyID: "LTAIsw", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-sw", MaxTraffic: 200, SiteType: "china"}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID
		p := &isolateTestProvider{traffic: 195, status: domain.StatusRunning, ipv6ProtectedByDefault: true}
		eng := New(st, p, notify.New(), slog.Default(), 1)
		if res1, err := eng.processAccount(ctx, acctID, true); err != nil || !strings.Contains(res1, "threshold_stop") {
			t.Fatalf("expected initial stop, got res=%q err=%v", res1, err)
		}

		// Switch to isolate_network -> isolate and keep-alive starts instance.
		cfg, _ := st.GetConfig(ctx)
		cfg.ThresholdAction = "isolate_network"
		if err := st.SaveConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		p.status = domain.StatusStopped
		if resIso, err := eng.processAccount(ctx, acctID, true); err != nil || !strings.Contains(resIso, "threshold_isolate") {
			t.Fatalf("expected isolate after switch, got res=%q err=%v", resIso, err)
		}
		p.status = domain.StatusRunning

		// Switch back to stop_and_notify while over threshold -> triggers stop first, keeping isolation intact while Stopping,
		// then restores access once instance reaches Stopped.
		cfg.ThresholdAction = "stop_and_notify"
		if err := st.SaveConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		resBack, err := eng.processAccount(ctx, acctID, true)
		if err != nil || !strings.Contains(resBack, "threshold_stop") || strings.Contains(resBack, "network_restored") {
			t.Fatalf("expected threshold_stop while still shutting down (deferring restore until Stopped), got res=%q err=%v", resBack, err)
		}
		p.status = domain.StatusStopped
		resAfterStop, err := eng.processAccount(ctx, acctID, true)
		if err != nil || !strings.Contains(resAfterStop, "network_restored") {
			t.Fatalf("expected network_restored once instance stopped, got res=%q err=%v", resAfterStop, err)
		}
	})

	// Part E: Failed IPv6 reconcile on due poll blocks keep-alive on subsequent non-due cycle;
	// also detects SG drift & secondary ENI drift and blocks keep-alive.
	t.Run("FailedIPv6ReconcileAndDriftBlockKeepAlive", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "isolate_network", KeepAlive: true,
			APIInterval: 3600, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{AccessKeyID: "LTAIipv6", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-v6", MaxTraffic: 200, SiteType: "china"}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID

		// Initial IPv4 isolation starts while Running so keep-alive is not triggered prematurely.
		p := &isolateTestProvider{traffic: 195, status: domain.StatusRunning, securityGroups: []string{"sg-iso-test"}, ipv6ProtectedByDefault: false}
		eng := New(st, p, notify.New(), slog.Default(), 1)
		if _, err := eng.processAccount(ctx, acctID, true); err != nil {
			t.Fatalf("initial IPv4 isolate failed: %v", err)
		}
		p.controlCalls = nil

		// Next due poll sees instance Stopped and discovers IPv6, but IPv6 rule authorization fails -> runtime updates PublicIPv6 + updated_at.
		p.status = domain.StatusStopped
		p.publicIPv6 = "2001:db8::9"
		p.isolateErr = errors.New("AuthorizeSecurityGroup ipv6 failed")
		if _, err := eng.processAccount(ctx, acctID, true); err == nil {
			t.Fatal("expected IPv6 reconcile failure")
		}
		// Immediately after, non-due poll runs (force=false) while instance is genuinely Stopped -> keep-alive MUST NOT start unprotected IPv6 instance.
		if _, err := eng.processAccount(ctx, acctID, false); err != nil && !errors.Is(err, p.isolateErr) {
			t.Fatalf("non-due poll failed with unexpected error: %v", err)
		}
		if len(p.controlCalls) != 0 {
			t.Fatalf("keep-alive must NOT start instance after failed IPv6 reconcile: calls=%v", p.controlCalls)
		}

		// Fix IPv6 reconcile -> non-forced retry completes IPv6 protection and allows keep-alive to start now-protected instance.
		p.isolateErr = nil
		resV6OK, err := eng.processAccount(ctx, acctID, false)
		if err != nil || !strings.Contains(resV6OK, "keepalive_start") {
			t.Fatalf("expected non-forced IPv6 reconcile + keepalive_start, got res=%q err=%v", resV6OK, err)
		}

		// Simulate operator adding manual SG in console while ContinuousFuse=true -> due poll re-isolates.
		p.status = domain.StatusRunning
		p.securityGroups = []string{"sg-iso-test", "sg-manual-open"}
		callsBeforeDrift := p.isolateCalls
		resDrift, err := eng.processAccount(ctx, acctID, true)
		if err != nil || !strings.Contains(resDrift, "threshold_isolate") || p.isolateCalls != callsBeforeDrift+1 {
			t.Fatalf("expected ContinuousFuse to re-isolate after SG drift, got res=%q calls=%d err=%v", resDrift, p.isolateCalls, err)
		}

		// Simulate secondary ENI attached while Stopped -> drift clears Applied=false, fails isolation, and blocks keep-alive on non-due poll.
		p.status = domain.StatusStopped
		p.controlCalls = nil
		p.securityGroups = []string{"sg-iso-test"}
		p.hasSecondaryENI = true
		p.isolateErr = errors.New("instance i-v6 has secondary ENI")
		if _, err := eng.processAccount(ctx, acctID, true); err == nil {
			t.Fatal("expected secondary ENI drift error")
		}
		if _, err := eng.processAccount(ctx, acctID, false); err != nil && !errors.Is(err, p.isolateErr) {
			t.Fatalf("non-due poll failed with unexpected error: %v", err)
		}
		if len(p.controlCalls) != 0 {
			t.Fatalf("keep-alive must NOT start instance after secondary ENI drift: calls=%v", p.controlCalls)
		}

		// Re-isolate cleanly cleanly (drop secondary ENI & error), then simulate forced DescribeInstances failure -> must block non-due keep-alive.
		p.hasSecondaryENI = false
		p.isolateErr = nil
		if _, err := eng.processAccount(ctx, acctID, true); err != nil {
			t.Fatalf("recovery isolate failed: %v", err)
		}
		p.status = domain.StatusStopped
		p.controlCalls = nil
		p.detailsErr = errors.New("DescribeInstances timeout")
		_, _ = eng.processAccount(ctx, acctID, true)
		if _, err := eng.processAccount(ctx, acctID, false); err != nil && !errors.Is(err, p.detailsErr) {
			t.Fatalf("unexpected error on post-failure poll: %v", err)
		}
		if len(p.controlCalls) != 0 {
			t.Fatalf("keep-alive must NOT start instance after failed DescribeInstances check: calls=%v", p.controlCalls)
		}
	})

	// Part F: Switching isolate_network -> stop_and_notify on a Running over-threshold instance with force=false
	// must force shutdown evaluation and keep isolation in place until StopInstance succeeds.
	t.Run("SwitchToStopKeepsIsolationUntilStopSucceeds", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "isolate_network", APIInterval: 3600, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{AccessKeyID: "LTAIstop", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-stop-keep", MaxTraffic: 200, SiteType: "china"}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID
		p := &isolateTestProvider{traffic: 195, status: domain.StatusRunning, securityGroups: []string{"sg-iso-test"}, ipv6ProtectedByDefault: true}
		eng := New(st, p, notify.New(), slog.Default(), 1)
		if _, err := eng.processAccount(ctx, acctID, true); err != nil {
			t.Fatalf("initial isolate failed: %v", err)
		}

		// Switch to stop_and_notify while Details return empty Status -> must NOT trust cached Stopped status or reopen access.
		cfg, _ := st.GetConfig(ctx)
		cfg.ThresholdAction = "stop_and_notify"
		if err := st.SaveConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		p.status = domain.StatusStopped // cached state before external start
		_ = st.UpdateRuntime(ctx, acctID, 195, domain.StatusStopped, time.Now().UTC())
		logsBeforeTransition, _ := st.ListLogs(ctx, "", 50)
		prevWarnCount := 0
		for _, l := range logsBeforeTransition {
			if l.Type == "warning" && strings.Contains(l.Message, "达到") {
				prevWarnCount++
			}
		}

		// Empty status with err==nil must also block transition restore.
		p.status = ""
		if _, err := eng.processAccount(ctx, acctID, false); err == nil {
			t.Fatal("expected transition failure on empty status response")
		}
		if p.restoreCalls != 0 {
			t.Fatalf("must NOT restore SG on empty status response: restoreCalls=%d", p.restoreCalls)
		}

		p.detailsErr = errors.New("DescribeInstances failed")
		p.status = domain.StatusStopped
		if _, err := eng.processAccount(ctx, acctID, false); err == nil {
			t.Fatal("expected transition failure while status poll fails")
		}
		if p.restoreCalls != 0 {
			t.Fatalf("must NOT restore SG on unverified status poll: restoreCalls=%d", p.restoreCalls)
		}

		// GetTraffic failure during transition must also preserve isolation and NOT consume :active.
		p.detailsErr = nil
		p.trafficErr = errors.New("CDT timeout")
		if _, err := eng.processAccount(ctx, acctID, false); err == nil {
			t.Fatal("expected transition failure while traffic poll fails")
		}
		if p.restoreCalls != 0 {
			t.Fatalf("must NOT restore SG on unverified traffic poll: restoreCalls=%d", p.restoreCalls)
		}
		p.trafficErr = nil

		// Recovery shows instance is actually Running, then StopInstance fails -> isolation still stays intact.
		p.detailsErr = nil
		p.status = domain.StatusRunning
		p.controlStopErr = errors.New("StopInstance transient failure")
		if _, err := eng.processAccount(ctx, acctID, false); err == nil {
			t.Fatal("expected stop failure")
		}
		if p.restoreCalls != 0 {
			t.Fatalf("isolation must NOT be restored before StopInstance succeeds: restoreCalls=%d", p.restoreCalls)
		}

		// Clear stop failure -> force=false stops instance FIRST and defers restore while Stopping; once Stopped, restores SG.
		p.controlStopErr = nil
		res, err := eng.processAccount(ctx, acctID, false)
		if err != nil || !strings.Contains(res, "threshold_stop") || strings.Contains(res, "network_restored") || p.restoreCalls != 0 {
			t.Fatalf("expected threshold_stop with restore deferred while Stopping, got res=%q err=%v restoreCalls=%d", res, err, p.restoreCalls)
		}
		p.status = domain.StatusStopped
		resRestored, err := eng.processAccount(ctx, acctID, true)
		if err != nil || !strings.Contains(resRestored, "network_restored") || p.restoreCalls != 1 {
			t.Fatalf("expected network_restored after instance stopped, got res=%q err=%v restoreCalls=%d", resRestored, err, p.restoreCalls)
		}
		logs, _ := st.ListLogs(ctx, "", 50)
		newWarnCount := 0
		for _, l := range logs {
			if l.Type == "warning" && strings.Contains(l.Message, "达到") {
				newWarnCount++
			}
		}
		if newWarnCount != prevWarnCount+1 {
			t.Fatalf("expected a new threshold alert logged on transition stop (prev=%d, now=%d)", prevWarnCount, newWarnCount)
		}
	})

	// Part G: Under isolate_network, GetTraffic failure must block BOTH scheduled_start AND keep-alive;
	// and cached below-threshold traffic + GetTraffic failure must NOT reopen an isolated instance.
	t.Run("ScheduledStartKeepAliveAndRestoreGuardTrafficFailures", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		loc, _ := time.LoadLocation("Asia/Shanghai")
		nowLoc := time.Now().In(loc)
		startHHMM := nowLoc.Format("15:04")
		stopHHMM := nowLoc.Add(30 * time.Minute).Format("15:04")
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "isolate_network", KeepAlive: true, APIInterval: 3600, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{
				AccessKeyID: "LTAIsched", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-sched",
				MaxTraffic: 200, SiteType: "china", ScheduleEnabled: true, ScheduleMode: "simple",
				StartTime: startHHMM, StopTime: stopHHMM,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID
		p := &isolateTestProvider{traffic: 195, status: domain.StatusStopped, ipv6ProtectedByDefault: true, trafficErr: errors.New("CDT query error")}
		eng := New(st, p, notify.New(), slog.Default(), 1)

		// While GetTraffic fails with cached traffic=0, NEITHER scheduled_start NOR keepalive_start may run.
		if resFail, err := eng.processAccount(ctx, acctID, false); err != nil || strings.Contains(resFail, "scheduled_start") || strings.Contains(resFail, "keepalive_start") || len(p.controlCalls) != 0 {
			t.Fatalf("neither scheduled_start nor keepalive_start may run while GetTraffic fails: res=%q err=%v calls=%v", resFail, err, p.controlCalls)
		}

		// Clear traffic error -> forced poll detects over-threshold, isolates FIRST, then runs scheduled_start in the same job!
		p.trafficErr = nil
		res, err := eng.processAccount(ctx, acctID, false)
		if err != nil {
			t.Fatalf("scheduled start + isolate failed: %v", err)
		}
		if !strings.Contains(res, "threshold_isolate") || !strings.Contains(res, "scheduled_start") || p.isolateCalls != 1 {
			t.Fatalf("expected threshold_isolate + scheduled_start after isolation, got res=%q isoCalls=%d control=%v", res, p.isolateCalls, p.controlCalls)
		}

		// Simulate failed restore leaving snapshot + cached low traffic, followed by GetTraffic error -> MUST NOT restore,
		// AND if isolation also drifted simultaneously, drift check must STILL clear Applied and block keep-alive / scheduled start!
		_ = st.UpdateRuntime(ctx, acctID, 5, domain.StatusStopped, time.Now().UTC().Add(-2*time.Hour))
		p.status = domain.StatusStopped
		p.controlCalls = nil
		p.securityGroups = []string{"sg-manual-open"}
		p.trafficErr = errors.New("CDT query error")
		resNoRestore, err := eng.processAccount(ctx, acctID, true)
		if err != nil || strings.Contains(resNoRestore, "network_restored") || p.restoreCalls != 0 || len(p.controlCalls) != 0 {
			t.Fatalf("failed GetTraffic with drifted SG must NOT restore or start: res=%q restoreCalls=%d calls=%v err=%v", resNoRestore, p.restoreCalls, p.controlCalls, err)
		}
		// Next ordinary non-forced poll must STILL stay due (UpdatedAt reset to 0 on GetTraffic error) and block keep-alive.
		if _, err := eng.processAccount(ctx, acctID, false); err != nil {
			t.Fatalf("post-trafficErr poll failed: %v", err)
		}
		if len(p.controlCalls) != 0 {
			t.Fatalf("keep-alive must NOT bypass failed traffic poll on next cycle: calls=%v", p.controlCalls)
		}
	})

	// Part H: Failed isolation attempt on a normal due cycle must still allow non-forced queued retry (force=false) to complete isolation.
	t.Run("NonForcedRetryCompletesFailedIsolation", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.Setup(ctx, domain.Config{
			AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
			ThresholdAction: "isolate_network", APIInterval: 3600, Timezone: "Asia/Shanghai",
			Accounts: []domain.Account{{AccessKeyID: "LTAIretry", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-retry-nf", MaxTraffic: 200, SiteType: "china"}},
		}); err != nil {
			t.Fatal(err)
		}
		accts, _ := st.ListAccounts(ctx)
		acctID := accts[0].ID

		p := &isolateTestProvider{traffic: 195, status: domain.StatusRunning, isolateErr: errors.New("transient Aliyun error"), ipv6ProtectedByDefault: true}
		eng := New(st, p, notify.New(), slog.Default(), 1)
		if _, err := eng.processAccount(ctx, acctID, true); err == nil {
			t.Fatal("expected initial isolate failure")
		}

		// Queued worker retry invokes processAccount(ctx, acctID, false) after UpdatedAt was just written!
		p.isolateErr = nil
		resRetry, err := eng.processAccount(ctx, acctID, false)
		if err != nil || !strings.Contains(resRetry, "threshold_isolate") {
			t.Fatalf("expected non-forced retry to finish isolation immediately, got res=%q err=%v", resRetry, err)
		}

		// Failed restore under low traffic must immediately persist Applied=false so re-crossing threshold re-isolates even with ContinuousFuse=false.
		p.traffic = 5
		p.restoreErr = errors.New("LeaveSecurityGroup response lost")
		if _, err := eng.processAccount(ctx, acctID, true); err != nil {
			t.Fatalf("unexpected error during restore attempt: %v", err)
		}
		snapAfterFailedRestore, hasSnap, _ := st.GetNetworkIsolationState(ctx, acctID)
		if !hasSnap || snapAfterFailedRestore.Applied {
			t.Fatalf("expected Applied=false persisted before RestoreInstanceNetwork call, got has=%v state=%+v", hasSnap, snapAfterFailedRestore)
		}
		p.restoreErr = nil
		p.traffic = 195
		resReisoAfterRestoreErr, err := eng.processAccount(ctx, acctID, false)
		if err != nil || !strings.Contains(resReisoAfterRestoreErr, "threshold_isolate") {
			t.Fatalf("expected re-isolation after failed restore when traffic re-crosses threshold, got res=%q err=%v", resReisoAfterRestoreErr, err)
		}

		// When DescribeInstances fails before initial IPv6 lookup (empty PublicIPv6, PublicIPUpdatedAt=0) and IPv6Protected=false,
		// isolation must NOT persist Applied=true or authorize keep-alive on this or subsequent non-forced polls.
		cfgH, _ := st.GetConfig(ctx)
		cfgH.KeepAlive = true
		if err := st.SaveConfig(ctx, cfgH); err != nil {
			t.Fatal(err)
		}
		_ = st.ClearNetworkIsolationStateAndEvents(ctx, acctID, fmt.Sprintf("threshold:%d:isolate_network:active", acctID), fmt.Sprintf("threshold:%d:isolate_network:done", acctID))
		_ = st.UpdateRuntimeWithIPs(ctx, acctID, 195, domain.StatusStopped, "", "", time.Unix(0, 0).UTC(), time.Now().UTC().Add(-2*time.Hour))
		p.status = domain.StatusStopped
		p.controlCalls = nil
		p.ipv6ProtectedByDefault = false
		p.detailsErr = errors.New("DescribeInstances timeout")
		if _, err := eng.processAccount(ctx, acctID, true); err != nil {
			t.Fatalf("unexpected error isolating while detailsErr!=nil: %v", err)
		}
		if snapUnverified, ok, _ := st.GetNetworkIsolationState(ctx, acctID); !ok || snapUnverified.Applied {
			t.Fatalf("expected Applied=false when DescribeInstances failed with IPv6Protected=false, got ok=%v state=%+v", ok, snapUnverified)
		}
		if _, err := eng.processAccount(ctx, acctID, false); err != nil {
			t.Fatalf("subsequent non-forced poll failed: %v", err)
		}
		if len(p.controlCalls) != 0 {
			t.Fatalf("keep-alive must NOT start stopped instance when DescribeInstances failed and IPv6Protected=false: calls=%v", p.controlCalls)
		}
	})
}

func TestIsolationSnapshotAfterJoinFailure(t *testing.T) {
	denied := fmt.Errorf("ecs:JoinSecurityGroup: %w", aliyun.ErrIsolationJoinDenied)
	for _, tt := range []struct {
		name        string
		joinErr     error
		hasSnapshot bool
		wantRestore bool
	}{
		{name: "first join explicitly denied", joinErr: denied},
		{name: "previous snapshot retained", joinErr: denied, hasSnapshot: true, wantRestore: true},
		{name: "uncertain join outcome retained", joinErr: context.DeadlineExceeded, wantRestore: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.Setup(ctx, domain.Config{
				AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
				ThresholdAction: "isolate_network", APIInterval: 600, Timezone: "Asia/Shanghai",
				Accounts: []domain.Account{{
					AccessKeyID: "ak", AccessKeySecret: "sk", RegionID: "cn-hongkong",
					InstanceID: "i-join-denied", MaxTraffic: 200,
				}},
			}); err != nil {
				t.Fatal(err)
			}
			previous, err := st.GetConfig(ctx)
			if err != nil {
				t.Fatal(err)
			}
			account := previous.Accounts[0]
			if tt.hasSnapshot {
				err := st.SaveNetworkIsolationState(ctx, account.ID, aliyun.IsolationState{
					InstanceID: account.InstanceID, RegionID: account.RegionID,
					IsolationGroupID: "sg-iso-test", OriginalGroupIDs: []string{"sg-original"},
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			provider := &isolateTestProvider{
				traffic: 195, status: domain.StatusRunning, isolateErrAfterTap: tt.joinErr, restoreErr: denied,
			}
			eng := New(st, provider, notify.New(), slog.Default(), 1)
			if _, err := eng.processAccount(ctx, account.ID, true); !errors.Is(err, tt.joinErr) {
				t.Fatalf("isolation error = %v, want %v", err, tt.joinErr)
			}
			snapshot, found, err := st.GetNetworkIsolationState(ctx, account.ID)
			if err != nil || found != tt.wantRestore {
				t.Fatalf("snapshot exists = %t, want %t (error %v)", found, tt.wantRestore, err)
			}
			if tt.hasSnapshot && !slices.Equal(snapshot.OriginalGroupIDs, []string{"sg-original"}) {
				t.Fatalf("previous group IDs were replaced: %v", snapshot.OriginalGroupIDs)
			}
			next := previous
			next.Accounts = nil
			err = eng.SaveConfig(ctx, previous, next)
			if tt.wantRestore {
				if !errors.Is(err, ErrIsolationRestore) || provider.restoreCalls != 1 {
					t.Fatalf("expected restore before removal, got %d calls and error %v", provider.restoreCalls, err)
				}
			} else if err != nil || provider.restoreCalls != 0 {
				t.Fatalf("removing unchanged instance called restore %d time(s): %v", provider.restoreCalls, err)
			}
		})
	}
}

func TestSaveConfigWaitsForInFlightIsolationBeforeRemovingAccount(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(ctx, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "isolate_network", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "ak", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-remove"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	previous, err := st.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	account := previous.Accounts[0]
	config := previous
	config.Accounts = nil
	provider := &isolateTestProvider{}
	eng := New(st, provider, notify.New(), slog.Default(), 1)

	// Hold the same lock as a monitor run that has not persisted its snapshot yet.
	lock := eng.accountLock(account.ID)
	lock.Lock()
	started := make(chan struct{})
	saved := make(chan error, 1)
	go func() {
		close(started)
		saved <- eng.SaveConfig(ctx, previous, config)
	}()
	<-started
	select {
	case err := <-saved:
		lock.Unlock()
		t.Fatalf("configuration saved while the monitor held the account lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	err = st.SaveNetworkIsolationState(ctx, account.ID, aliyun.IsolationState{
		InstanceID: account.InstanceID, RegionID: account.RegionID,
		IsolationGroupID: "sg-iso-test", OriginalGroupIDs: []string{"sg-orig"}, Applied: true,
	})
	lock.Unlock()
	saveErr := <-saved
	if err != nil || saveErr != nil {
		t.Fatalf("snapshot error = %v, configuration save error = %v", err, saveErr)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil || len(accounts) != 0 || provider.restoreCalls != 1 {
		t.Fatalf("accounts = %v, list error = %v, restore calls = %d", accounts, err, provider.restoreCalls)
	}
}

func TestVerifyNetworkIsolationPermissions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-stored-1", AccessKeySecret: "stored-secret-one", RegionID: "cn-hongkong", InstanceID: "i-one", MaxTraffic: 200, Remark: "HK-One"},
			{AccessKeyID: "LTAI-empty-inst", AccessKeySecret: "stored-secret-two", RegionID: "cn-hongkong", InstanceID: "", MaxTraffic: 200, Remark: "NoInst"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	storedAccts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}

	p := &isolateTestProvider{}
	eng := New(st, p, notify.New(), slog.Default(), 1)

	// Submitted accounts with blank AccessKeySecret must resolve stored secret by ID and by same-AK fallback, skipping empty InstanceID.
	submitted := []domain.Account{
		{ID: storedAccts[0].ID, AccessKeyID: "LTAI-stored-1", AccessKeySecret: "", RegionID: "cn-hongkong", InstanceID: "i-one", Remark: "HK-One"},
		{ID: 0, AccessKeyID: "LTAI-stored-1", AccessKeySecret: "", RegionID: "ap-southeast-1", InstanceID: "i-cloned", Remark: "SG-Clone"},
		{ID: storedAccts[1].ID, AccessKeyID: "LTAI-empty-inst", AccessKeySecret: "", RegionID: "cn-hongkong", InstanceID: "", Remark: "NoInst"},
	}
	checked, err := eng.VerifyNetworkIsolationPermissions(ctx, submitted)
	if err != nil {
		t.Fatalf("expected VerifyNetworkIsolationPermissions to succeed, got: %v", err)
	}
	if checked != 2 || p.verifyCalls != 2 {
		t.Fatalf("expected 2 checked instances (skipping empty InstanceID), got checked=%d calls=%d", checked, p.verifyCalls)
	}
	if len(p.verifiedSecrets) != 2 || p.verifiedSecrets[0] != "stored-secret-one" || p.verifiedSecrets[1] != "stored-secret-one" {
		t.Fatalf("unexpected resolved secrets: %v", p.verifiedSecrets)
	}

	// RAM permission failure must preserve IsPermissionError via %w and identify instance label.
	p.verifyPermErr = fmt.Errorf("缺少阿里云权限 ecs:JoinSecurityGroup: %w", errors.New("Forbidden.RAM: denied"))
	_, err = eng.VerifyNetworkIsolationPermissions(ctx, submitted)
	if err == nil || !aliyun.IsPermissionError(err) || !strings.Contains(err.Error(), "HK-One") || !strings.Contains(err.Error(), "ecs:JoinSecurityGroup") {
		t.Fatalf("expected wrapped permission error with instance label, got: %v", err)
	}
}
