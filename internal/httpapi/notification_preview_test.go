package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/engine"
	"github.com/wang4386/CDT-Monitor/internal/notify"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestNotificationPreviewUsesUnsavedWebhookWithoutPersisting(t *testing.T) {
	oldRequests, previewRequests := 0, 0
	oldEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oldRequests++
		w.WriteHeader(http.StatusOK)
	}))
	defer oldEndpoint.Close()
	previewEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		previewRequests++
		var payload struct {
			Text string "json:\"text\""
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Text != "unsaved" {
			t.Errorf("unexpected preview webhook body: %+v, err=%v", payload, err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer previewEndpoint.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
		Notifications: domain.NotificationConfig{Webhook: domain.WebhookConfig{
			Enabled: true, URL: oldEndpoint.URL, Method: "POST", Type: "JSON", Body: "{\"text\":\"saved\"}",
		}},
	}
	if err := st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}

	preview := domain.NotificationConfig{Webhook: domain.WebhookConfig{
		Enabled: true, URL: previewEndpoint.URL, Method: "POST", Type: "JSON", Body: "{\"text\":\"unsaved\"}",
	}}
	body, err := json.Marshal(map[string]any{"notifications": preview})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test/webhook", strings.NewReader(string(body)))
	request.SetPathValue("channel", "webhook")
	response := httptest.NewRecorder()
	server.testNotification(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d, body=%s", response.Code, response.Body.String())
	}
	if previewRequests != 1 || oldRequests != 0 {
		t.Fatalf("expected only the unsaved endpoint to receive a request: preview=%d saved=%d", previewRequests, oldRequests)
	}
	persisted, err := st.GetConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Notifications.Webhook.URL != oldEndpoint.URL || persisted.Notifications.Webhook.Body != "{\"text\":\"saved\"}" {
		t.Fatal("preview unexpectedly persisted the unsaved webhook configuration")
	}
}

func TestNotificationPreviewRejectsInvalidJSON(t *testing.T) {
	server := &Server{}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test/webhook", strings.NewReader("{\"notifications\":{\"webhook\":{"))
	request.SetPathValue("channel", "webhook")
	response := httptest.NewRecorder()
	server.testNotification(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", response.Code)
	}
}

func TestNotificationTestLegacyEmptyBodyStillEnqueues(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
	}
	if err := st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test/webhook", nil)
	request.SetPathValue("channel", "webhook")
	response := httptest.NewRecorder()
	server.testNotification(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("status=%d, want 202; body=%s", response.Code, response.Body.String())
	}
}

func TestDailyReportPreviewUsesUnsavedWebhookAndPreservesStoredConfig(t *testing.T) {
	oldRequests, previewRequests := 0, 0
	oldEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oldRequests++
		w.WriteHeader(http.StatusOK)
	}))
	defer oldEndpoint.Close()
	previewEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		previewRequests++
		if r.Header.Get("X-Stored") != "keep" {
			t.Errorf("saved sensitive webhook headers not reused: %q", r.Header.Get("X-Stored"))
		}
		var event struct {
			Type string `json:"type"`
		}
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil || event.Type != "daily_report" {
			t.Errorf("unexpected daily report event: %+v, err=%v", event, err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer previewEndpoint.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{{
			AccessKeyID: "LTAI-daily-preview", AccessKeySecret: "secret-test", RegionID: "cn-hongkong", InstanceID: "i-daily-preview", MaxTraffic: 200, SiteType: "china",
		}},
		Notifications: domain.NotificationConfig{Webhook: domain.WebhookConfig{
			Enabled: true, URL: oldEndpoint.URL, Method: "POST", Type: "JSON", Headers: `{"X-Stored":"keep"}`,
		}},
	}
	if err := st.Setup(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	preview := domain.NotificationConfig{Webhook: domain.WebhookConfig{
		Enabled: true, URL: previewEndpoint.URL, Method: "POST", Type: "JSON",
	}}
	body, err := json.Marshal(map[string]any{"notifications": preview})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/daily-report", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server := &Server{store: st, engine: engine.New(st, provider.NewRegistry(dailyPreviewProvider{}), notify.New(), slog.Default(), 1)}
	server.triggerDailyReport(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d, body=%s", response.Code, response.Body.String())
	}
	if previewRequests != 1 || oldRequests != 0 {
		t.Fatalf("daily report went to wrong webhook: preview=%d saved=%d", previewRequests, oldRequests)
	}
	persisted, err := st.GetConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Notifications.Webhook.URL != oldEndpoint.URL {
		t.Fatal("daily report preview persisted temporary settings")
	}
}

type dailyPreviewProvider struct{}

func (dailyPreviewProvider) ID() string { return domain.ProviderAliyunCDT }

func (dailyPreviewProvider) GetUsage(context.Context, domain.Account, string, provider.UsageOptions) (domain.UsageReading, error) {
	return domain.UsageReading{UsedGB: 1.25, OutGB: 1.25, At: time.Now().UTC()}, nil
}
func (dailyPreviewProvider) GetInstanceStatus(context.Context, domain.Account, string) (string, error) {
	return domain.StatusRunning, nil
}
func (dailyPreviewProvider) GetInstanceDetails(context.Context, domain.Account, string) (domain.InstanceDetails, error) {
	return domain.InstanceDetails{Status: domain.StatusRunning}, nil
}
func (dailyPreviewProvider) ControlInstance(context.Context, domain.Account, string, string, string) error {
	return nil
}
func (dailyPreviewProvider) GetAccountBalance(context.Context, domain.Account, string) (domain.BillingBalance, error) {
	return domain.BillingBalance{}, nil
}
func (dailyPreviewProvider) GetInstanceBill(context.Context, domain.Account, string, string) (domain.BillingBill, error) {
	return domain.BillingBill{}, nil
}
func (dailyPreviewProvider) RotateIP(context.Context, domain.Account, string) (domain.RotatedIP, error) {
	return domain.RotatedIP{}, provider.ErrUnsupported
}

func TestDailyReportLegacyEmptyBodyStillEnqueues(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
	}); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/daily-report", strings.NewReader("{}"))
	response := httptest.NewRecorder()
	server.triggerDailyReport(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("legacy request status=%d, want 202; body=%s", response.Code, response.Body.String())
	}
}

func TestWxPusherConfigScrubsSPT(t *testing.T) {
	var c domain.Config
	c.Notifications.WxPusher = domain.WxPusherConfig{
		Enabled: true, Mode: domain.WxPusherModeApp,
		SPT: "SPT_demo-only", SPTConfigured: true,
		AppToken: "AT_demo-only", AppTokenConfigured: true,
		UIDs: "UID_demo",
	}
	scrubConfig(&c)
	raw, err := json.Marshal(c.Notifications.WxPusher)
	if err != nil || strings.Contains(string(raw), "SPT_demo-only") || strings.Contains(string(raw), "AT_demo-only") ||
		!c.Notifications.WxPusher.SPTConfigured || !c.Notifications.WxPusher.AppTokenConfigured ||
		!c.Notifications.WxPusher.Enabled || c.Notifications.WxPusher.Mode != domain.WxPusherModeApp || c.Notifications.WxPusher.UIDs != "UID_demo" {
		t.Fatal("API must only expose WxPusher status")
	}
}

func TestScrubConfigCoversAllNotificationSecrets(t *testing.T) {
	p := 5
	c := domain.Config{
		AdminPassword: "CANARY_ADMIN_PASSWORD",
		Notifications: domain.NotificationConfig{
			Email:    domain.EmailConfig{Enabled: true, Password: "CANARY_EMAIL_PASSWORD", PasswordConfigured: true},
			Telegram: domain.TelegramConfig{Enabled: true, Token: "CANARY_TG_TOKEN", TokenConfigured: true, ProxyPass: "CANARY_TG_PROXY", ProxyConfigured: true},
			Webhook:  domain.WebhookConfig{Enabled: true, Headers: `{"X-Key":"CANARY_WH_HEADERS"}`, Secret: "CANARY_WH_SECRET", SecretConfigured: true},
			WxPusher: domain.WxPusherConfig{Enabled: true, Mode: domain.WxPusherModeApp, SPT: "SPT_CANARY_WXPUSHER", SPTConfigured: true, AppToken: "AT_CANARY_WXPUSHER", AppTokenConfigured: true, UIDs: "UID_1"},
			Gotify:   domain.GotifyConfig{Enabled: true, ServerURL: "http://192.168.1.9:8080", Token: "CANARY_GOTIFY_TOKEN", TokenConfigured: true, Priority: &p},
			Bark:     domain.BarkConfig{Enabled: true, ServerURL: "https://bark.example.com", DeviceKey: "CANARY_BARK_KEY", DeviceKeyConfigured: true, Group: "ops", Level: "active"},
			DingTalk: domain.DingTalkConfig{Enabled: true, AccessToken: "CANARY_DT_TOKEN", AccessTokenConfigured: true, Secret: "CANARY_DT_SECRET", SecretConfigured: true},
			WeCom:    domain.WeComConfig{Enabled: true, Key: "CANARY_WECOM_KEY", KeyConfigured: true},
		},
		Backup:   domain.BackupConfig{WebDAVPassword: "CANARY_WEBDAV_PASSWORD", FTPPassword: "CANARY_FTP_PASSWORD"},
		Accounts: []domain.Account{{AccessKeySecret: "CANARY_ACCOUNT_SECRET"}},
	}
	scrubConfig(&c)
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range []string{
		"CANARY_ADMIN_PASSWORD", "CANARY_EMAIL_PASSWORD", "CANARY_TG_TOKEN", "CANARY_TG_PROXY",
		"CANARY_WH_HEADERS", "CANARY_WH_SECRET", "SPT_CANARY_WXPUSHER", "AT_CANARY_WXPUSHER", "CANARY_GOTIFY_TOKEN",
		"CANARY_BARK_KEY", "CANARY_DT_TOKEN", "CANARY_DT_SECRET", "CANARY_WECOM_KEY",
		"CANARY_WEBDAV_PASSWORD", "CANARY_FTP_PASSWORD", "CANARY_ACCOUNT_SECRET",
	} {
		if strings.Contains(string(raw), canary) {
			t.Fatalf("scrubConfig leaked %q", canary)
		}
	}
	if !c.Notifications.Gotify.TokenConfigured || !c.Notifications.Gotify.Enabled || c.Notifications.Gotify.ServerURL != "http://192.168.1.9:8080" ||
		!c.Notifications.Bark.DeviceKeyConfigured || !c.Notifications.Bark.Enabled || c.Notifications.Bark.ServerURL != "https://bark.example.com" ||
		!c.Notifications.DingTalk.AccessTokenConfigured || !c.Notifications.DingTalk.SecretConfigured ||
		!c.Notifications.WeCom.KeyConfigured {
		t.Fatalf("scrubConfig altered non-secret notification fields: %+v", c.Notifications)
	}
}

func TestGotifyNotificationPreviewAndTestRoute(t *testing.T) {
	savedRequests, previewRequests := 0, 0
	const savedToken = "A_gotify_saved_token"
	savedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		savedRequests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	defer savedSrv.Close()
	previewSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		previewRequests++
		if r.URL.Path != "/message" || r.Header.Get("X-Gotify-Key") != savedToken {
			t.Errorf("unexpected preview Gotify request: path=%s keyMatch=%v", r.URL.Path, r.Header.Get("X-Gotify-Key") == savedToken)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":99}`))
	}))
	defer previewSrv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
		Notifications: domain.NotificationConfig{Gotify: domain.GotifyConfig{
			Enabled: true, ServerURL: savedSrv.URL, Token: savedToken,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}
	body, err := json.Marshal(map[string]any{
		"notifications": domain.NotificationConfig{Gotify: domain.GotifyConfig{
			Enabled: true, ServerURL: previewSrv.URL,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test/gotify", strings.NewReader(string(body)))
	req.SetPathValue("channel", "gotify")
	resp := httptest.NewRecorder()
	server.testNotification(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d, body=%s", resp.Code, resp.Body.String())
	}
	if previewRequests != 1 || savedRequests != 0 {
		t.Fatalf("preview=%d saved=%d", previewRequests, savedRequests)
	}

	unknownReq := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test/unknown", nil)
	unknownReq.SetPathValue("channel", "unknown")
	unknownResp := httptest.NewRecorder()
	server.testNotification(unknownResp, unknownReq)
	if unknownResp.Code != http.StatusBadRequest {
		t.Fatalf("unknown channel status=%d, want 400", unknownResp.Code)
	}
}

func TestSaveConfigRejectsInvalidGotifyFormat(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
	}); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}
	badPriority := 11
	for _, g := range []domain.GotifyConfig{
		{ServerURL: "ftp://secret-host.local", Token: "secret-gotify-tok"},
		{ServerURL: "http://127.0.0.1:8080", Token: "secret-gotify-tok", Priority: &badPriority},
	} {
		body, _ := json.Marshal(domain.Config{
			TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600,
			Notifications: domain.NotificationConfig{Gotify: g},
		})
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
		resp := httptest.NewRecorder()
		server.saveConfig(resp, req)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400; body=%s", resp.Code, resp.Body.String())
		}
		if strings.Contains(resp.Body.String(), "secret-gotify-tok") || strings.Contains(resp.Body.String(), "secret-host.local") {
			t.Fatalf("error response leaked URL or token: %s", resp.Body.String())
		}
	}
}

func TestBarkNotificationPreviewAndPhase2Routes(t *testing.T) {
	savedRequests, previewRequests := 0, 0
	const savedKey = "A_bark_saved_key"
	savedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		savedRequests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200}`))
	}))
	defer savedSrv.Close()
	previewSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		previewRequests++
		var payload struct {
			DeviceKey string `json:"device_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || r.URL.Path != "/push" || payload.DeviceKey != savedKey {
			t.Errorf("unexpected preview Bark request: path=%s keyMatch=%v err=%v", r.URL.Path, payload.DeviceKey == savedKey, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200}`))
	}))
	defer previewSrv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
		Notifications: domain.NotificationConfig{Bark: domain.BarkConfig{
			Enabled: true, ServerURL: savedSrv.URL, DeviceKey: savedKey,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}
	body, err := json.Marshal(map[string]any{
		"notifications": domain.NotificationConfig{Bark: domain.BarkConfig{
			Enabled: true, ServerURL: previewSrv.URL,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test/bark", strings.NewReader(string(body)))
	req.SetPathValue("channel", "bark")
	resp := httptest.NewRecorder()
	server.testNotification(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("bark preview status=%d, body=%s", resp.Code, resp.Body.String())
	}
	if previewRequests != 1 || savedRequests != 0 {
		t.Fatalf("preview=%d saved=%d", previewRequests, savedRequests)
	}

	// DingTalk and WeCom pass the channel whitelist (missing credentials fail before network).
	for _, ch := range []string{"dingtalk", "wecom"} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test/"+ch, strings.NewReader(`{"notifications":{}}`))
		r.SetPathValue("channel", ch)
		w := httptest.NewRecorder()
		server.testNotification(w, r)
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "invalid_channel") {
			t.Fatalf("channel %q unexpectedly failed whitelist check: status=%d body=%s", ch, w.Code, w.Body.String())
		}
	}
}

func TestSaveConfigRejectsInvalidBarkFormat(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
	}); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}
	for _, b := range []domain.BarkConfig{
		{ServerURL: "ftp://secret-bark.local", DeviceKey: "secret-bark-key"},
		{ServerURL: "https://api.day.app", DeviceKey: "secret-bark-key", Level: "critical"},
	} {
		body, _ := json.Marshal(domain.Config{
			TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600,
			Notifications: domain.NotificationConfig{Bark: b},
		})
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
		resp := httptest.NewRecorder()
		server.saveConfig(resp, req)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400; body=%s", resp.Code, resp.Body.String())
		}
		if strings.Contains(resp.Body.String(), "secret-bark-key") || strings.Contains(resp.Body.String(), "secret-bark.local") || strings.Contains(resp.Body.String(), "critical") {
			t.Fatalf("error response leaked sensitive or raw details: %s", resp.Body.String())
		}
	}
}

func TestSaveConfigRejectsInvalidWxPusherFormat(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "Asia/Shanghai",
	}); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, engine: engine.New(st, nil, notify.New(), slog.Default(), 1)}
	for _, w := range []domain.WxPusherConfig{
		{Mode: "canary-mode", AppToken: "AT_secret"},
		{Mode: domain.WxPusherModeApp, AppToken: "AT_secret", UIDs: "UID_ok\ncanary-bad-uid"},
	} {
		body, _ := json.Marshal(domain.Config{
			TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600,
			Notifications: domain.NotificationConfig{WxPusher: w},
		})
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
		resp := httptest.NewRecorder()
		server.saveConfig(resp, req)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400; body=%s", resp.Code, resp.Body.String())
		}
		if strings.Contains(resp.Body.String(), "AT_secret") || strings.Contains(resp.Body.String(), "canary") {
			t.Fatalf("error response leaked sensitive or raw details: %s", resp.Body.String())
		}
	}
}
