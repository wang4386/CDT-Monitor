package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/wang4386/CDT-Monitor/internal/aliyun"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/engine"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestSecurityHeadersAllowFaviconEndpoint(t *testing.T) {
	server := &Server{}
	handler := server.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "http://monitor.example.com/", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	csp := response.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "img-src 'self' data: https://a.favicon.im") {
		t.Fatalf("favicon endpoint missing from CSP: %s", csp)
	}
	if !strings.Contains(csp, "connect-src 'self' https://api.github.com") {
		t.Fatalf("GitHub API endpoint missing from CSP: %s", csp)
	}
}

func TestNormalizeClockTimeUses24HourValues(t *testing.T) {
	for input, want := range map[string]string{"00:34": "00:34", "00：34": "00:34", "24:00": "00:00"} {
		got, err := normalizeClockTime(input, true)
		if err != nil || got != want {
			t.Errorf("normalizeClockTime(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := normalizeClockTime("12:34 AM", true); err == nil {
		t.Fatal("expected non-HH:MM time input to be rejected")
	}
}

func TestBeginPasskeyLoginIncludesRegisteredCredentialIDs(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	credentialID := []byte("desktop-bitwarden-credential")
	if err = st.SavePasskey(t.Context(), "PC Bitwarden", webauthn.Credential{ID: credentialID, PublicKey: []byte("test-key")}); err != nil {
		t.Fatal(err)
	}

	server := &Server{store: st, limits: make(map[string]*rateWindow), passkeys: make(map[string]passkeySession)}
	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/auth/passkeys/begin", strings.NewReader(`{}`))
	request.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()
	server.beginPasskeyLogin(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload struct {
		SessionID string `json:"session_id"`
		PublicKey struct {
			PublicKey struct {
				AllowCredentials []struct {
					ID string `json:"id"`
				} `json:"allowCredentials"`
			} `json:"publicKey"`
		} `json:"public_key"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.PublicKey.PublicKey.AllowCredentials) != 1 || payload.PublicKey.PublicKey.AllowCredentials[0].ID != base64.RawURLEncoding.EncodeToString(credentialID) {
		t.Fatalf("allowCredentials = %#v", payload.PublicKey.PublicKey.AllowCredentials)
	}
	ceremony, ok := server.passkeys[payload.SessionID]
	if !ok || string(ceremony.session.UserID) != adminWebAuthnID {
		t.Fatalf("login session does not identify the admin user: %#v", ceremony.session.UserID)
	}
}

func TestBeginPasskeyLoginRejectsEmptyCredentialList(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	server := &Server{store: st, limits: make(map[string]*rateWindow), passkeys: make(map[string]passkeySession)}
	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/auth/passkeys/begin", strings.NewReader(`{}`))
	request.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()
	server.beginPasskeyLogin(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestRefreshAllEnqueuesEveryConfiguredAccount(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAItest-one", AccessKeySecret: "secret-one", RegionID: "cn-hongkong", InstanceID: "i-one", MaxTraffic: 200, SiteType: "china"},
			{AccessKeyID: "LTAItest-two", AccessKeySecret: "secret-two", RegionID: "ap-southeast-1", InstanceID: "i-two", MaxTraffic: 300, SiteType: "international"},
		},
	}
	if err = st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(st, nil, nil, slog.Default(), 1)
	server := &Server{store: st, engine: eng}
	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/refresh", strings.NewReader(`{}`))
	response := httptest.NewRecorder()
	server.refreshAll(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload struct {
		Jobs []domain.Job `json:"jobs"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Jobs) != 2 {
		t.Fatalf("jobs = %#v", payload.Jobs)
	}
	if payload.Jobs[0].Type != engine.JobRefreshAccount || payload.Jobs[1].Type != engine.JobRefreshAccount || payload.Jobs[0].AccountID == payload.Jobs[1].AccountID {
		t.Fatalf("unexpected refresh jobs: %#v", payload.Jobs)
	}
}

func TestStatusIncludesAssignedIPv6AndOmitsMissingIPv6(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-ipv6-one", AccessKeySecret: "secret-one", RegionID: "cn-hongkong", InstanceID: "i-one", MaxTraffic: 200, SiteType: "china"},
			{AccessKeyID: "LTAI-ipv6-two", AccessKeySecret: "secret-two", RegionID: "ap-southeast-1", InstanceID: "i-two", MaxTraffic: 200, SiteType: "international"},
		},
	}
	if err = st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err = st.UpdateRuntimeWithIPs(t.Context(), accounts[0].ID, 1, domain.StatusRunning, "203.0.113.1", "2001:db8::1", now, now); err != nil {
		t.Fatal(err)
	}
	if err = st.UpdateRuntimeWithIPs(t.Context(), accounts[1].ID, 1, domain.StatusRunning, "203.0.113.2", "", now, now); err != nil {
		t.Fatal(err)
	}

	server := &Server{store: st, engine: engine.New(st, nil, nil, slog.Default(), 1)}
	response := httptest.NewRecorder()
	server.status(response, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload struct {
		Accounts []map[string]json.RawMessage `json:"accounts"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Accounts) != 2 {
		t.Fatalf("accounts = %#v", payload.Accounts)
	}
	var ipv6 string
	if err = json.Unmarshal(payload.Accounts[0]["public_ipv6"], &ipv6); err != nil || ipv6 != "2001:db8::1" {
		t.Fatalf("first public_ipv6 = %q, err = %v", ipv6, err)
	}
	if _, exists := payload.Accounts[1]["public_ipv6"]; exists {
		t.Fatalf("public_ipv6 should be omitted when not assigned: %#v", payload.Accounts[1])
	}
}

func TestUpdateAccountSettingsEndpoint(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-settings-test", AccessKeySecret: "secret-one", RegionID: "cn-hongkong", InstanceID: "i-one", MaxTraffic: 200, SiteType: "china"},
		},
	}
	if err = st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(st, nil, nil, slog.Default(), 1)
	server := &Server{store: st, engine: eng}

	accounts, _ := st.ListAccounts(t.Context())
	id := accounts[0].ID

	body := `{"keep_alive":true,"shutdown_mode":"StopCharging","schedule_enabled":true,"schedule_mode":"advanced","start_time":"09:00","stop_time":"00:34","daily_report":false,"daily_report_time":"02:45","start_cron":"0 9 * * 1","stop_cron":"30 0 * * 1"}`
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/1/settings", strings.NewReader(body))
	req.SetPathValue("id", "1")
	resp := httptest.NewRecorder()

	server.updateAccountSettings(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
	}

	updated, err := st.GetAccount(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if updated.KeepAlive == nil || !*updated.KeepAlive {
		t.Fatal("expected keep_alive=true")
	}
	if updated.ShutdownMode != "StopCharging" {
		t.Fatalf("expected shutdown_mode=StopCharging, got %s", updated.ShutdownMode)
	}
	if !updated.ScheduleEnabled || updated.ScheduleMode != "advanced" || updated.StartTime != "09:00" || updated.StopTime != "00:34" || updated.StartCron != "0 9 * * 1" || updated.StopCron != "30 0 * * 1" {
		t.Fatalf("unexpected schedule: %+v", updated)
	}
	if updated.DailyReport == nil || *updated.DailyReport != false {
		t.Fatal("expected daily_report=false")
	}

	// Test resetting back to default (null / default)
	bodyReset := `{"keep_alive":null,"shutdown_mode":"default","schedule_enabled":false,"schedule_mode":"simple","start_time":"08:00","stop_time":"22:00","daily_report":null,"start_cron":"","stop_cron":""}`
	reqReset := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/1/settings", strings.NewReader(bodyReset))
	reqReset.SetPathValue("id", "1")
	respReset := httptest.NewRecorder()

	server.updateAccountSettings(respReset, reqReset)
	if respReset.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", respReset.Code, respReset.Body.String())
	}

	resetAccount, err := st.GetAccount(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if resetAccount.KeepAlive != nil {
		t.Fatalf("expected keep_alive=nil, got %v", *resetAccount.KeepAlive)
	}
	if resetAccount.ShutdownMode != "" {
		t.Fatalf("expected shutdown_mode='', got %s", resetAccount.ShutdownMode)
	}
	if resetAccount.DailyReport != nil {
		t.Fatalf("expected daily_report=nil, got %v", *resetAccount.DailyReport)
	}
}

func TestTriggerDailyReportEndpoint(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		EnableDailyReport: true,
	}
	if err = st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(st, nil, nil, slog.Default(), 1)
	server := &Server{store: st, engine: eng}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/daily-report", strings.NewReader(`{}`))
	resp := httptest.NewRecorder()

	server.triggerDailyReport(resp, req)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
	}
	var job domain.Job
	if err = json.Unmarshal(resp.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.Type != engine.JobDailyReport {
		t.Fatalf("expected job type %s, got %s", engine.JobDailyReport, job.Type)
	}
}

type httpIsolationMockProvider struct {
	verifyErr    error
	restoreErr   error
	calls        int
	restoreCalls int
}

func (m *httpIsolationMockProvider) GetTraffic(context.Context, domain.Account, string) (float64, error) {
	return 0, nil
}
func (m *httpIsolationMockProvider) GetInstanceStatus(context.Context, domain.Account, string) (string, error) {
	return domain.StatusRunning, nil
}
func (m *httpIsolationMockProvider) GetInstanceDetails(context.Context, domain.Account, string) (aliyun.InstanceDetails, error) {
	return aliyun.InstanceDetails{Status: domain.StatusRunning}, nil
}
func (m *httpIsolationMockProvider) ControlInstance(context.Context, domain.Account, string, string, string) error {
	return nil
}
func (m *httpIsolationMockProvider) GetAccountBalance(context.Context, domain.Account, string) (aliyun.BillingBalance, error) {
	return aliyun.BillingBalance{}, nil
}
func (m *httpIsolationMockProvider) GetInstanceBill(context.Context, domain.Account, string, string) (aliyun.BillingBill, error) {
	return aliyun.BillingBill{}, nil
}
func (m *httpIsolationMockProvider) IsolateInstanceNetwork(context.Context, domain.Account, string, func(aliyun.IsolationState) error) (aliyun.IsolationState, error) {
	return aliyun.IsolationState{}, nil
}
func (m *httpIsolationMockProvider) RestoreInstanceNetwork(context.Context, domain.Account, string, aliyun.IsolationState) error {
	m.restoreCalls++
	return m.restoreErr
}
func (m *httpIsolationMockProvider) VerifyIsolationPermissions(context.Context, domain.Account, string) error {
	m.calls++
	return m.verifyErr
}

func TestCheckIsolationAndSaveConfigPermissionGating(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-iso-http", AccessKeySecret: "secret-iso-http", RegionID: "cn-hongkong", InstanceID: "i-iso-http", MaxTraffic: 200, SiteType: "china"},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	provider := &httpIsolationMockProvider{
		verifyErr: fmt.Errorf("缺少阿里云权限 ecs:CreateSecurityGroup: %w", errors.New("Forbidden.RAM: denied")),
	}
	eng := engine.New(st, provider, nil, slog.Default(), 1)
	server := &Server{store: st, engine: eng}

	loaded, err := st.GetConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	scrubConfig(&loaded)

	// 1. check-isolation returns 403 when RAM permissions are missing.
	checkBody, _ := json.Marshal(map[string]any{"accounts": loaded.Accounts})
	reqCheckDeny := httptest.NewRequest(http.MethodPost, "/api/v1/config/check-isolation", strings.NewReader(string(checkBody)))
	resCheckDeny := httptest.NewRecorder()
	server.checkIsolation(resCheckDeny, reqCheckDeny)
	if resCheckDeny.Code != http.StatusForbidden || !strings.Contains(resCheckDeny.Body.String(), "isolation_permission_denied") {
		t.Fatalf("expected 403 isolation_permission_denied, got %d %s", resCheckDeny.Code, resCheckDeny.Body.String())
	}

	// 2. saveConfig switching to isolate_network must reject with 403 and NOT persist threshold_action.
	loaded.ThresholdAction = "isolate_network"
	saveBody, _ := json.Marshal(loaded)
	reqSaveDeny := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(saveBody)))
	resSaveDeny := httptest.NewRecorder()
	server.saveConfig(resSaveDeny, reqSaveDeny)
	if resSaveDeny.Code != http.StatusForbidden || !strings.Contains(resSaveDeny.Body.String(), "isolation_permission_denied") {
		t.Fatalf("expected saveConfig 403 isolation_permission_denied, got %d %s", resSaveDeny.Code, resSaveDeny.Body.String())
	}
	persisted, err := st.GetConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ThresholdAction != "stop_and_notify" {
		t.Fatalf("rejected saveConfig must NOT persist isolate_network, got %q", persisted.ThresholdAction)
	}

	// 3. Once RAM permissions pass, both check-isolation and saveConfig succeed.
	provider.verifyErr = nil
	reqCheckOK := httptest.NewRequest(http.MethodPost, "/api/v1/config/check-isolation", strings.NewReader(string(checkBody)))
	resCheckOK := httptest.NewRecorder()
	server.checkIsolation(resCheckOK, reqCheckOK)
	if resCheckOK.Code != http.StatusOK || !strings.Contains(resCheckOK.Body.String(), `"checked":1`) || !strings.Contains(resCheckOK.Body.String(), `"partial":true`) {
		t.Fatalf("expected 200 partial check for one instance, got %d %s", resCheckOK.Code, resCheckOK.Body.String())
	}
	reqSaveOK := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(saveBody)))
	resSaveOK := httptest.NewRecorder()
	server.saveConfig(resSaveOK, reqSaveOK)
	if resSaveOK.Code != http.StatusOK {
		t.Fatalf("expected saveConfig 200 OK, got %d %s", resSaveOK.Code, resSaveOK.Body.String())
	}
	persistedOK, err := st.GetConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if persistedOK.ThresholdAction != "isolate_network" {
		t.Fatalf("expected persisted isolate_network, got %q", persistedOK.ThresholdAction)
	}

	// 4. Subsequent unrelated save under isolate_network must not re-run permission check when instances are unchanged.
	callsBeforeNoopSave := provider.calls
	reqSaveUnchanged := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(saveBody)))
	resSaveUnchanged := httptest.NewRecorder()
	server.saveConfig(resSaveUnchanged, reqSaveUnchanged)
	if resSaveUnchanged.Code != http.StatusOK {
		t.Fatalf("expected unchanged saveConfig 200 OK, got %d %s", resSaveUnchanged.Code, resSaveUnchanged.Body.String())
	}
	if provider.calls != callsBeforeNoopSave {
		t.Fatalf("expected no duplicate permission verification on unchanged accounts, got calls=%d want=%d", provider.calls, callsBeforeNoopSave)
	}

	// Removing an actively isolated account via PUT /api/v1/config must restore its SG first (and abort removal if restore fails).
	accs, _ := st.ListAccounts(t.Context())
	if len(accs) != 1 {
		t.Fatalf("expected 1 account, got %d", len(accs))
	}
	if err := st.SaveNetworkIsolationState(t.Context(), accs[0].ID, aliyun.IsolationState{
		InstanceID:       accs[0].InstanceID,
		RegionID:         accs[0].RegionID,
		IsolationGroupID: "sg-iso",
		OriginalGroupIDs: []string{"sg-orig"},
		Applied:          true,
	}); err != nil {
		t.Fatal(err)
	}
	removeCfg := cfg
	removeCfg.ThresholdAction = "stop_and_notify"
	removeCfg.Accounts = nil
	removeBody, _ := json.Marshal(removeCfg)

	provider.restoreErr = errors.New("temporary ecs failure")
	reqFailRemove := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(removeBody)))
	resFailRemove := httptest.NewRecorder()
	server.saveConfig(resFailRemove, reqFailRemove)
	if resFailRemove.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when restore before deletion fails, got %d %s", resFailRemove.Code, resFailRemove.Body.String())
	}
	if stillHere, _ := st.ListAccounts(t.Context()); len(stillHere) != 1 {
		t.Fatalf("account must NOT be deleted if network restore failed, got %d accounts", len(stillHere))
	}

	provider.restoreErr = nil
	reqRemove := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(removeBody)))
	resRemove := httptest.NewRecorder()
	server.saveConfig(resRemove, reqRemove)
	if resRemove.Code != http.StatusOK {
		t.Fatalf("expected 200 OK once restore succeeds, got %d %s", resRemove.Code, resRemove.Body.String())
	}
	if provider.restoreCalls < 2 {
		t.Fatalf("expected RestoreInstanceNetwork calls on removal, got %d", provider.restoreCalls)
	}
	if _, hasIso, _ := st.GetNetworkIsolationState(t.Context(), accs[0].ID); hasIso {
		t.Fatal("expected network isolation record to be cleared after removal")
	}
}
