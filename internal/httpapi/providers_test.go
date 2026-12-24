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
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

// 下拉里的厂商元数据必须覆盖能力矩阵里所有字段，前端是靠它渲染的。
func TestProvidersHandlerExposesCapabilityMatrix(t *testing.T) {
	server := &Server{}
	request := httptest.NewRequest(http.MethodGet, "http://monitor.example.com/api/v1/providers", nil)
	response := httptest.NewRecorder()
	server.providersHandler(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload struct {
		Providers []struct {
			ID            string              `json:"id"`
			Name          string              `json:"name"`
			Capabilities  domain.Capabilities `json:"capabilities"`
			Regions       []map[string]any    `json:"regions"`
			InstanceLabel string              `json:"instance_label"`
			QuotaMode     string              `json:"quota_mode"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Providers) != 2 {
		t.Fatalf("providers = %d, want 2 (aliyun + lightsail)", len(payload.Providers))
	}
	byID := map[string]int{}
	for index, item := range payload.Providers {
		byID[item.ID] = index
	}
	aws := payload.Providers[byID[domain.ProviderAWSLightsail]]
	if aws.Capabilities.ScheduledPower || aws.Capabilities.SpotKeepAlive || aws.Capabilities.BalanceQuery {
		t.Fatalf("lightsail capabilities must disable scheduled/keepalive/billing: %+v", aws.Capabilities)
	}
	if !aws.Capabilities.IPRotate {
		t.Fatal("lightsail must advertise ip_rotate")
	}
	if aws.InstanceLabel != "实例名称" {
		t.Fatalf("lightsail instance_label = %q", aws.InstanceLabel)
	}
	if aws.QuotaMode != "auto" {
		t.Fatalf("lightsail quota_mode = %q, want auto", aws.QuotaMode)
	}
	if len(aws.Regions) == 0 {
		t.Fatal("lightsail must expose selectable regions")
	}
	aliyun := payload.Providers[byID[domain.ProviderAliyunCDT]]
	if !aliyun.Capabilities.ScheduledPower || !aliyun.Capabilities.BalanceQuery {
		t.Fatalf("aliyun capabilities regressed: %+v", aliyun.Capabilities)
	}
	if aliyun.Capabilities.IPRotate {
		t.Fatal("aliyun must not advertise ip_rotate")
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

	server := &Server{store: st, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), limits: make(map[string]*rateWindow)}

	// 1) 阿里云：能力矩阵没有 ip_rotate → 403 capability_unsupported。
	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(aliyunAccount.ID, 10)+"/rotate-ip", strings.NewReader(`{}`))
	request.SetPathValue("id", strconv.FormatInt(aliyunAccount.ID, 10))
	response := httptest.NewRecorder()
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
	if err = st.UpdateAccountRuntimeDerived(t.Context(), lightsailAccount.ID, 0, true, 0, 0); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/accounts/"+strconv.FormatInt(lightsailAccount.ID, 10)+"/rotate-ip", strings.NewReader(`{}`))
	request.SetPathValue("id", strconv.FormatInt(lightsailAccount.ID, 10))
	response = httptest.NewRecorder()
	server.rotateIP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "static_ip") {
		t.Fatalf("static ip rotate-ip status = %d, body = %s", response.Code, response.Body.String())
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
