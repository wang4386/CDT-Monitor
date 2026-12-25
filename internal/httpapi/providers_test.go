package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/engine"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func enableLightsailHTTP(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.SetSetting(t.Context(), provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "true"); err != nil {
		t.Fatal(err)
	}
}

func loginAdminCookies(t *testing.T, srv *Server, password string) ([]*http.Cookie, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"`+password+`"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	var csrf string
	for _, c := range cookies {
		if c.Name == "cdt_csrf" {
			csrf = c.Value
		}
	}
	return cookies, csrf
}

// /api/v1/providers：带 no-store，并覆盖未登录/无光帆账号/有光帆账号(enabled:false)/已启用四态。
func TestProvidersHandlerExposesCapabilityMatrix(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err = st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-A", AccessKeySecret: "s", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200},
		},
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, provider.NewRegistry().WithEnabledCheck(st.IsProviderEnabled), nil, logger, 1)
	server := New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)
	cookies, csrf := loginAdminCookies(t, server, "Strong-Password-42!")

	type providerResp struct {
		Providers []struct {
			ID            string              `json:"id"`
			Name          string              `json:"name"`
			Enabled       bool                `json:"enabled"`
			Capabilities  domain.Capabilities `json:"capabilities"`
			Regions       []map[string]any    `json:"regions"`
			InstanceLabel string              `json:"instance_label"`
			QuotaMode     string              `json:"quota_mode"`
		} `json:"providers"`
	}
	fetch := func(authed bool) (providerResp, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://monitor.example.com/api/v1/providers", nil)
		if authed {
			for _, c := range cookies {
				req.AddCookie(c)
			}
		}
		res := httptest.NewRecorder()
		server.providersHandler(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
		}
		if cc := res.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		var payload providerResp
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload, res.Body.String()
	}

	// 1) 未登录 + 光帆关闭 -> 仅阿里云。
	if payload, raw := fetch(false); len(payload.Providers) != 1 || payload.Providers[0].ID != domain.ProviderAliyunCDT || !payload.Providers[0].Enabled {
		t.Fatalf("unauthed default providers = %s", raw)
	}
	// 2) 已登录但无光帆账号 + 光帆关闭 -> 仅阿里云。
	if payload, raw := fetch(true); len(payload.Providers) != 1 || payload.Providers[0].ID != domain.ProviderAliyunCDT {
		t.Fatalf("authed without lightsail account = %s", raw)
	}
	// 3) 启用后写入光帆账号再停用：未登录仍隐藏，已登录返回光帆且 enabled=false。
	enableLightsailHTTP(t, st)
	cfg, _ := st.GetConfig(t.Context())
	cfg.Accounts = append(cfg.Accounts, domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-B", AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-1",
	})
	if err = st.SaveConfig(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if err = st.SetSetting(t.Context(), provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "false"); err != nil {
		t.Fatal(err)
	}
	if payload, raw := fetch(false); len(payload.Providers) != 1 || payload.Providers[0].ID != domain.ProviderAliyunCDT {
		t.Fatalf("unauthed with disabled lightsail account must hide lightsail: %s", raw)
	}
	payload, raw := fetch(true)
	if len(payload.Providers) != 2 {
		t.Fatalf("authed with disabled lightsail account = %d (%s), want 2", len(payload.Providers), raw)
	}
	byID := map[string]int{}
	for index, item := range payload.Providers {
		byID[item.ID] = index
	}
	aws := payload.Providers[byID[domain.ProviderAWSLightsail]]
	if aws.Enabled {
		t.Fatalf("disabled lightsail must have enabled=false: %+v", aws)
	}
	if aws.Capabilities.ScheduledPower || aws.Capabilities.SpotKeepAlive || aws.Capabilities.BalanceQuery {
		t.Fatalf("lightsail capabilities must disable scheduled/keepalive/billing: %+v", aws.Capabilities)
	}
	if !aws.Capabilities.IPRotate || aws.InstanceLabel != "实例名称" || aws.QuotaMode != "auto" || len(aws.Regions) == 0 {
		t.Fatalf("unexpected lightsail metadata: %+v", aws)
	}
	aliyun := payload.Providers[byID[domain.ProviderAliyunCDT]]
	if !aliyun.Enabled || !aliyun.Capabilities.ScheduledPower || !aliyun.Capabilities.BalanceQuery || aliyun.Capabilities.IPRotate {
		t.Fatalf("aliyun capabilities regressed: %+v", aliyun)
	}

	// 4) 启用扩展后 -> 两位均为 enabled=true。
	reqEn := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/"+domain.ProviderAWSLightsail+"/enable", strings.NewReader(`{}`))
	for _, c := range cookies {
		reqEn.AddCookie(c)
	}
	reqEn.Header.Set("X-CDT-CSRF", csrf)
	resEn := httptest.NewRecorder()
	server.Handler().ServeHTTP(resEn, reqEn)
	if resEn.Code != http.StatusOK {
		t.Fatalf("enable lightsail failed: %d %s", resEn.Code, resEn.Body.String())
	}
	enabledPayload, enabledRaw := fetch(false)
	if len(enabledPayload.Providers) != 2 || !enabledPayload.Providers[1].Enabled {
		t.Fatalf("enabled providers = %s", enabledRaw)
	}
}

// 保存配置：未知厂商与缺失凭证要在进库前被拒，且 provider 会被归一化。
func TestValidateAccountsByProvider(t *testing.T) {
	accounts := []domain.Account{{
		Provider:    "",
		AccessKeyID: "LTAI-key",
		RegionID:    "cn-hongkong",
		InstanceID:  "i-hk",
	}}
	if err := validateAccounts(accounts); err != nil {
		t.Fatalf("empty provider must normalize to aliyun, got %v", err)
	}
	if accounts[0].Provider != domain.ProviderAliyunCDT {
		t.Fatalf("provider = %q, want %q", accounts[0].Provider, domain.ProviderAliyunCDT)
	}

	unknown := []domain.Account{{Provider: "gcp_compute", AccessKeyID: "x"}}
	if err := validateAccounts(unknown); err == nil {
		t.Fatal("unknown provider must be rejected")
	}

	missingKey := []domain.Account{{Provider: domain.ProviderAWSLightsail, RegionID: "us-east-1", InstanceID: "web-1"}}
	if err := validateAccounts(missingKey); err == nil {
		t.Fatal("missing access key must be rejected")
	}
}

// 换 IP 路由：能力位为假 / 静态 IP / 非运行中都在入队前拒绝。
func TestRotateIPRouteCapabilityGate(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-A", AccessKeySecret: "s", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200},
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-B", AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-1"},
		},
	}
	enableLightsailHTTP(t, st)
	if err = st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	aliyunAccount, lightsailAccount := accounts[0], accounts[1]
	if aliyunAccount.Provider != domain.ProviderAliyunCDT || lightsailAccount.Provider != domain.ProviderAWSLightsail {
		t.Fatalf("unexpected provider ordering: %#v", accounts)
	}

	eng := engine.New(st, provider.NewRegistry().WithEnabledCheck(st.IsProviderEnabled), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	server := &Server{store: st, engine: eng, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), limits: make(map[string]*rateWindow)}

	// 0) 光帆停用时：rotate-ip 返回 403 extension_disabled。
	if err = st.SetSetting(t.Context(), provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "false"); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(lightsailAccount.ID, 10)+"/rotate-ip", strings.NewReader(`{}`))
	request.SetPathValue("id", strconv.FormatInt(lightsailAccount.ID, 10))
	response := httptest.NewRecorder()
	server.rotateIP(response, request)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "extension_disabled") {
		t.Fatalf("disabled lightsail rotate-ip status = %d, body = %s", response.Code, response.Body.String())
	}
	enableLightsailHTTP(t, st)

	// 1) 阿里云：能力矩阵没有 ip_rotate → 403 capability_unsupported。
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(aliyunAccount.ID, 10)+"/rotate-ip", strings.NewReader(`{}`))
	request.SetPathValue("id", strconv.FormatInt(aliyunAccount.ID, 10))
	response = httptest.NewRecorder()
	server.rotateIP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("aliyun rotate-ip status = %d, body = %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "capability_unsupported") {
		t.Fatalf("expected capability_unsupported, got %s", response.Body.String())
	}

	// 2) 光帆但实例不是运行态 → 400 invalid_state。
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(lightsailAccount.ID, 10)+"/rotate-ip", strings.NewReader(`{}`))
	request.SetPathValue("id", strconv.FormatInt(lightsailAccount.ID, 10))
	response = httptest.NewRecorder()
	server.rotateIP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("non-running rotate-ip status = %d, body = %s", response.Code, response.Body.String())
	}

	// 3) 静态 IP 的光帆实例：换 IP 会被拒绝（重启拿到的是动态地址）。
	if err = st.UpdateRuntime(t.Context(), lightsailAccount.ID, 0, domain.StatusRunning, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err = st.UpdateAccountRuntimeDerived(t.Context(), lightsailAccount.ID, domain.ProviderAWSLightsail, "AKIA-B", "us-east-1", "web-1", 0, true, 0, 0, ""); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(lightsailAccount.ID, 10)+"/rotate-ip", strings.NewReader(`{}`))
	request.SetPathValue("id", strconv.FormatInt(lightsailAccount.ID, 10))
	response = httptest.NewRecorder()
	server.rotateIP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "static_ip") {
		t.Fatalf("static ip rotate-ip status = %d, body = %s", response.Code, response.Body.String())
	}

	// 4) 可更换动态 IP 时，去重键使用常量 "active"。
	if _, err = st.UpdateAccountRuntimeDerived(t.Context(), lightsailAccount.ID, domain.ProviderAWSLightsail, "AKIA-B", "us-east-1", "web-1", 0, false, 0, 0, ""); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(lightsailAccount.ID, 10)+"/rotate-ip", strings.NewReader(`{}`))
	request.SetPathValue("id", strconv.FormatInt(lightsailAccount.ID, 10))
	response = httptest.NewRecorder()
	server.rotateIP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("rotate-ip enqueue status = %d, body = %s", response.Code, response.Body.String())
	}
	var uniqueKey string
	if err = st.DB().QueryRow(`SELECT unique_key FROM jobs WHERE type='rotate_ip' AND account_id=?`, lightsailAccount.ID).Scan(&uniqueKey); err != nil {
		t.Fatal(err)
	}
	wantKey := engine.JobUniqueKey(engine.JobRotateIP, lightsailAccount.ID, "active")
	if uniqueKey != wantKey {
		t.Fatalf("rotate-ip unique_key = %q, want %q", uniqueKey, wantKey)
	}
}

// 实例设置接口：不支持定时的厂商不仅关闭 schedule_enabled，也必须清掉残留 cron（避免 DDNS 误判编排时段）。
func TestUpdateAccountSettingsStripsUnsupportedLightsailFields(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-PATCH", AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-1"},
		},
	}
	enableLightsailHTTP(t, st)
	if err = st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), limits: make(map[string]*rateWindow)}
	body := `{"schedule_enabled":true,"schedule_mode":"advanced","start_cron":"0 8 * * *","stop_cron":"0 22 * * *","keep_alive":true,"shutdown_mode":"StopCharging"}`
	request := httptest.NewRequest(http.MethodPatch, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(accounts[0].ID, 10)+"/settings", strings.NewReader(body))
	request.SetPathValue("id", strconv.FormatInt(accounts[0].ID, 10))
	response := httptest.NewRecorder()
	server.updateAccountSettings(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	loaded, err := st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ScheduleEnabled || loaded.StartCron != "" || loaded.StopCron != "" || loaded.KeepAlive != nil || loaded.ShutdownMode != "" {
		t.Fatalf("unsupported fields survived PATCH settings: %+v", loaded)
	}
}

func TestSetupRejectsDisabledLightsail(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, provider.NewRegistry().WithEnabledCheck(st.IsProviderEnabled), nil, logger, 1)
	server := New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)

	body := `{"admin_password":"Strong-Password-42!","accounts":[{"provider":"aws_lightsail","access_key_id":"AKIA-SETUP","access_key_secret":"sec","region_id":"us-east-1","instance_id":"web-1"}]}`
	req := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/setup", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), "extension_disabled") {
		t.Fatalf("setup with disabled lightsail status = %d, body = %s", res.Code, res.Body.String())
	}
	if init, err := st.IsInitialized(t.Context()); err != nil || init {
		t.Fatalf("failed setup must not initialize system: init=%v err=%v", init, err)
	}
}

func TestDisabledLightsailHTTPGatesStatusAndWidget(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	enableLightsailHTTP(t, st)
	if err = st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-A", AccessKeySecret: "s", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200},
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-B", AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 500},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accounts, _ := st.ListAccounts(t.Context())
	aliyunID, awsID := accounts[0].ID, accounts[1].ID
	now := time.Now().UTC()
	_ = st.UpdateRuntime(t.Context(), aliyunID, 20, domain.StatusRunning, now)
	_ = st.UpdateRuntime(t.Context(), awsID, 150, domain.StatusRunning, now)
	if err = st.SetSetting(t.Context(), provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "false"); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, provider.NewRegistry().WithEnabledCheck(st.IsProviderEnabled), nil, logger, 1)
	server := New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)
	cookies, csrf := loginAdminCookies(t, server, "Strong-Password-42!")

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, "http://monitor.example.com"+path, r)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if method != http.MethodGet {
			req.Header.Set("X-CDT-CSRF", csrf)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		return res
	}

	// 1) 单账号 refresh / start / stop / rotate-ip / 指定日报 全部 403 extension_disabled 且不入队。
	awsStr := strconv.FormatInt(awsID, 10)
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/v1/accounts/" + awsStr + "/refresh", `{}`},
		{"/api/v1/accounts/" + awsStr + "/actions/start", `{}`},
		{"/api/v1/accounts/" + awsStr + "/actions/stop", `{}`},
		{"/api/v1/accounts/" + awsStr + "/rotate-ip", `{}`},
		{"/api/v1/notifications/daily-report", `{"account_id":` + awsStr + `}`},
	} {
		res := doReq(http.MethodPost, tc.path, tc.body)
		if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), "extension_disabled") {
			t.Fatalf("POST %s status=%d body=%s, want 403 extension_disabled", tc.path, res.Code, res.Body.String())
		}
	}
	if count, err := st.CountQueuedJobs(t.Context()); err != nil || count != 0 {
		t.Fatalf("disabled endpoints enqueued %d jobs (err=%v)", count, err)
	}

	// 2) refresh-all 混布只给阿里云入队。
	resAll := doReq(http.MethodPost, "/api/v1/accounts/refresh", `{}`)
	if resAll.Code != http.StatusAccepted {
		t.Fatalf("refresh-all status=%d body=%s", resAll.Code, resAll.Body.String())
	}
	var allPayload struct {
		Jobs []domain.Job `json:"jobs"`
	}
	if err := json.Unmarshal(resAll.Body.Bytes(), &allPayload); err != nil {
		t.Fatal(err)
	}
	if len(allPayload.Jobs) != 1 || allPayload.Jobs[0].AccountID != aliyunID {
		t.Fatalf("refresh-all jobs = %+v, want only aliyun (%d)", allPayload.Jobs, aliyunID)
	}

	// 3) PUT /api/v1/config 拒绝已停用光帆 id=0 新增，返回 403 extension_disabled。
	resSave := doReq(http.MethodPut, "/api/v1/config", `{"accounts":[{"provider":"aws_lightsail","access_key_id":"AKIA-NEW","access_key_secret":"sec","region_id":"us-east-1","instance_id":"web-new"}]}`)
	if resSave.Code != http.StatusForbidden || !strings.Contains(resSave.Body.String(), "extension_disabled") {
		t.Fatalf("saveConfig disabled add status=%d body=%s", resSave.Code, resSave.Body.String())
	}

	// 4) status 返回 Cache-Control: private, no-cache，汇总剔除已停用光帆，条目带 extension_disabled/stale。
	resStatus := doReq(http.MethodGet, "/api/v1/status", "")
	if resStatus.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resStatus.Code, resStatus.Body.String())
	}
	if cc := resStatus.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("status Cache-Control = %q, want private, no-cache", cc)
	}
	var statusPayload struct {
		Accounts       []domain.AccountSummary `json:"accounts"`
		TotalFlowUsed  float64                 `json:"total_flow_used"`
		TotalFlowTotal float64                 `json:"total_flow_total"`
	}
	if err := json.Unmarshal(resStatus.Body.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if statusPayload.TotalFlowUsed != 20 || statusPayload.TotalFlowTotal != 200 {
		t.Fatalf("status totals = (%v, %v), want (20, 200)", statusPayload.TotalFlowUsed, statusPayload.TotalFlowTotal)
	}
	foundDisabled := false
	for _, a := range statusPayload.Accounts {
		if a.ID == awsID && a.ExtensionDisabled && a.Stale {
			foundDisabled = true
		}
	}
	if !foundDisabled {
		t.Fatalf("status missing extension_disabled/stale on lightsail: %s", resStatus.Body.String())
	}

	// 5) widget/summary 同样剔除已停用光帆，并携带 extension_disabled 与 stale。
	resWidget := doReq(http.MethodGet, "/api/v1/widget/summary", "")
	if resWidget.Code != http.StatusOK {
		t.Fatalf("widget=%d body=%s", resWidget.Code, resWidget.Body.String())
	}
	var widgetPayload struct {
		Accounts []struct {
			ID                int64 `json:"id"`
			Stale             bool  `json:"stale"`
			ExtensionDisabled bool  `json:"extension_disabled"`
		} `json:"accounts"`
		TotalUsed  float64 `json:"total_used"`
		TotalTotal float64 `json:"total_total"`
	}
	if err := json.Unmarshal(resWidget.Body.Bytes(), &widgetPayload); err != nil {
		t.Fatal(err)
	}
	if widgetPayload.TotalUsed != 20 || widgetPayload.TotalTotal != 200 {
		t.Fatalf("widget totals = (%v, %v), want (20, 200)", widgetPayload.TotalUsed, widgetPayload.TotalTotal)
	}
	foundWidgetDisabled := false
	for _, a := range widgetPayload.Accounts {
		if a.ID == awsID && a.ExtensionDisabled && a.Stale {
			foundWidgetDisabled = true
		}
	}
	if !foundWidgetDisabled {
		t.Fatalf("widget missing extension_disabled/stale on lightsail: %s", resWidget.Body.String())
	}

	// 6) 全停用环境 refresh-all 返回空数组 []。
	cfgOnlyAWS, _ := st.GetConfig(t.Context())
	for i := range cfgOnlyAWS.Accounts {
		if cfgOnlyAWS.Accounts[i].ID == awsID {
			cfgOnlyAWS.Accounts = []domain.Account{cfgOnlyAWS.Accounts[i]}
			break
		}
	}
	if err = st.SaveConfig(t.Context(), cfgOnlyAWS); err != nil {
		t.Fatal(err)
	}
	resEmptyAll := doReq(http.MethodPost, "/api/v1/accounts/refresh", `{}`)
	if resEmptyAll.Code != http.StatusAccepted || !strings.Contains(resEmptyAll.Body.String(), `"jobs":[]`) {
		t.Fatalf("all-disabled refresh-all status=%d body=%s, want 202 with jobs:[]", resEmptyAll.Code, resEmptyAll.Body.String())
	}
}
