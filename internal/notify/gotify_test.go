package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

type gotifyTransport func(*http.Request) (*http.Response, error)

func (f gotifyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNotificationChannelDescriptorSendContract(t *testing.T) {
	svc := New()
	svc.httpClient.Transport = gotifyTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("transport blocked")
	})
	event := domain.NotificationEvent{Title: "contract", Summary: "body"}
	for _, spec := range domain.NotificationChannelSpecs() {
		err := svc.Send(context.Background(), spec.ID, event, domain.Config{})
		if err == nil {
			t.Fatalf("channel %q unexpectedly succeeded with zero config", spec.ID)
		}
		if strings.Contains(err.Error(), "unsupported notification channel") {
			t.Fatalf("channel %q is missing a sender in Service.Send: %v", spec.ID, err)
		}
	}
}

func TestGotifyEnabledChannels(t *testing.T) {
	var c domain.Config
	c.Notifications.Webhook = domain.WebhookConfig{Enabled: true, URL: "https://example.invalid"}
	c.Notifications.Gotify = domain.GotifyConfig{Enabled: true, ServerURL: "http://192.168.1.5:8080"}
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("missing Gotify token must be inactive")
	}
	c.Notifications.Gotify.Token = "app-token"
	c.Notifications.Gotify.ServerURL = ""
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("missing Gotify server URL must be inactive")
	}
	c.Notifications.Gotify.ServerURL = "http://192.168.1.5:8080"
	if !slices.Equal(EnabledChannels(c), []string{"webhook", "gotify"}) {
		t.Fatalf("webhook and gotify should coexist, got %v", EnabledChannels(c))
	}
	over := 11
	c.Notifications.Gotify.Priority = &over
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("out-of-range Gotify priority must be inactive")
	}
	c.Notifications.Gotify.Priority = nil
	c.Notifications.Gotify.Enabled = false
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("disabled channel was queued")
	}
}

func TestEmailReadyMatchesSendEmail(t *testing.T) {
	var c domain.Config
	c.Notifications.Email = domain.EmailConfig{Enabled: true, To: "ops@example.com"}
	if len(EnabledChannels(c)) != 0 {
		t.Fatalf("incomplete email config should not be queued: %v", EnabledChannels(c))
	}
	c.Notifications.Email.Host = "smtp.example.com"
	c.Notifications.Email.Port = 465
	c.Notifications.Email.Username = "sender@example.com"
	if !slices.Equal(EnabledChannels(c), []string{"email"}) {
		t.Fatalf("complete email config without password should be queued: %v", EnabledChannels(c))
	}
}

func TestGotifySend(t *testing.T) {
	const token = "A_gotify_secret_token"
	const serverURL = "http://192.168.1.10:8080/gotify/"
	const wantEndpoint = "http://192.168.1.10:8080/gotify/message"
	const accepted = `{"id":42,"appid":1,"title":"测试","message":"body"}`
	zero := 0
	eight := 8
	event := domain.NotificationEvent{
		Type:    "threshold",
		Title:   "流量阈值告警",
		Summary: "使用率达到 96%",
		Fields:  map[string]string{"设定阈值": "95%", "当前流量": "192.00 GB"},
	}
	for _, tc := range []struct {
		name     string
		priority *int
		status   int
		body     string
		err      error
		ok       bool
	}{
		{"accepted without priority", nil, 200, accepted, nil, true},
		{"accepted priority zero", &zero, 200, accepted, nil, true},
		{"accepted priority eight", &eight, 200, accepted, nil, true},
		{"zero id rejected", nil, 200, `{"id":0}`, nil, false},
		{"negative id rejected", nil, 200, `{"id":-1}`, nil, false},
		{"missing id rejected", nil, 200, `{"appid":1}`, nil, false},
		{"malformed", nil, 200, accepted + "x", nil, false},
		{"oversize", nil, 200, accepted + strings.Repeat(" ", 16<<10), nil, false},
		{"redirect", nil, 307, accepted, nil, false},
		{"http error leaks secret", nil, 401, token + " " + serverURL, nil, false},
		{"server error", nil, 503, "boom " + token, nil, false},
		{"transport error", nil, 0, "", errors.New("dial " + serverURL + " token=" + token), false},
		{"timeout error", nil, 0, "", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New()
			calls := 0
			svc.httpClient.Transport = gotifyTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || req.Method != http.MethodPost || req.URL.String() != wantEndpoint ||
					req.Header.Get("Content-Type") != "application/json" || req.Header.Get("X-Gotify-Key") != token {
					t.Fatalf("unexpected request: method=%s url=%s contentType=%s keySet=%v",
						req.Method, req.URL.String(), req.Header.Get("Content-Type"), req.Header.Get("X-Gotify-Key") == token)
				}
				if strings.Contains(req.URL.String(), token) || req.URL.RawQuery != "" {
					t.Fatal("Gotify token must never appear in URL")
				}
				defer req.Body.Close()
				var payload map[string]any
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					t.Fatalf("failed to decode payload: %v", err)
				}
				if payload["title"] != event.Title {
					t.Fatalf("title = %v, want %q", payload["title"], event.Title)
				}
				msg, _ := payload["message"].(string)
				if msg != eventBody(event) || strings.Contains(msg, event.Title) || strings.Contains(msg, "[CDT Monitor]") {
					t.Fatalf("Gotify message duplicated title or mismatched eventBody: %q", msg)
				}
				if tc.priority == nil {
					if _, exists := payload["priority"]; exists || len(payload) != 2 {
						t.Fatalf("expected priority to be omitted, got payload=%v", payload)
					}
				} else {
					if got, exists := payload["priority"]; !exists || got != float64(*tc.priority) || len(payload) != 3 {
						t.Fatalf("priority = %v (exists=%v), want %d", got, exists, *tc.priority)
					}
				}
				if tc.err != nil {
					return nil, tc.err
				}
				resp := &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
				if tc.status == 307 {
					resp.Header.Set("Location", "https://example.invalid/redirect")
				}
				return resp, nil
			})
			var c domain.Config
			c.Notifications.Gotify = domain.GotifyConfig{
				Enabled:   true,
				ServerURL: " " + serverURL + " ",
				Token:     " " + token + " ",
				Priority:  tc.priority,
			}
			err := svc.Send(context.Background(), "gotify", event, c)
			if calls != 1 || (err == nil) != tc.ok {
				t.Fatalf("calls=%d err=%v ok=%v", calls, err, tc.ok)
			}
			if err != nil {
				msg := err.Error()
				if strings.Contains(msg, token) || strings.Contains(msg, serverURL) || strings.Contains(msg, "192.168.1.10") || strings.Contains(msg, "boom") {
					t.Fatalf("error exposed sensitive or raw response details: %q", msg)
				}
			}
		})
	}
}

func TestGotifyInvalidConfigDoesNotSend(t *testing.T) {
	svc := New()
	svc.httpClient.Transport = gotifyTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid Gotify config reached transport")
		return nil, nil
	})
	badPriority := 11
	const canaryToken = "A_gotify_test_secret_987"
	for _, cfg := range []domain.GotifyConfig{
		{ServerURL: "", Token: canaryToken},
		{ServerURL: "ftp://192.168.1.1", Token: canaryToken},
		{ServerURL: "http://192.168.1.1?token=" + canaryToken, Token: canaryToken},
		{ServerURL: "http://192.168.1.1", Token: "   "},
		{ServerURL: "http://192.168.1.1", Token: canaryToken, Priority: &badPriority},
	} {
		err := svc.sendGotify(context.Background(), cfg, domain.NotificationEvent{Title: "t"})
		if err == nil {
			t.Fatalf("invalid config accepted: %+v", cfg)
		}
		if strings.Contains(err.Error(), canaryToken) || strings.Contains(err.Error(), "192.168.1.1") {
			t.Fatalf("error leaked URL or token: %q", err.Error())
		}
	}
}

func TestEventTextDeterministicOrderAndDailyReportDedup(t *testing.T) {
	event := domain.NotificationEvent{
		Type:    "threshold",
		Title:   "流量告警",
		Summary: "使用率超过阈值",
		Fields: map[string]string{
			"c": "3",
			"a": "1",
			"b": "2",
		},
	}
	wantBody := "使用率超过阈值\na: 1\nb: 2\nc: 3"
	wantText := "[CDT Monitor] 流量告警\n" + wantBody
	for i := 0; i < 20; i++ {
		if got := eventBody(event); got != wantBody {
			t.Fatalf("eventBody = %q, want %q", got, wantBody)
		}
		if got := eventText(event); got != wantText {
			t.Fatalf("eventText = %q, want %q", got, wantText)
		}
	}

	// Email HTML table rows should also follow sorted key order.
	htmlBody := renderEmail(event)
	idxA, idxB, idxC := strings.Index(htmlBody, ">a<"), strings.Index(htmlBody, ">b<"), strings.Index(htmlBody, ">c<")
	if !(idxA >= 0 && idxA < idxB && idxB < idxC) {
		t.Fatalf("renderEmail rows not sorted: a=%d b=%d c=%d", idxA, idxB, idxC)
	}

	// Daily report summary already contains details, so plain-text bodies must not duplicate Fields.
	report := domain.NotificationEvent{
		Type:    "daily_report",
		Title:   "CDT Monitor · 每日流量与账单日报 (2026-12-25)",
		Summary: "【CDT Monitor 每日消费与流量日报】\n📅 统计日期：2026-12-25\n",
		Fields:  map[string]string{"统计日期": "2026-12-25", "流量消耗总和": "12.34 GB"},
	}
	if got := eventBody(report); got != report.Summary {
		t.Fatalf("daily report eventBody duplicated fields: %q", got)
	}
	if got := eventText(report); got != "[CDT Monitor] "+report.Title+"\n"+report.Summary {
		t.Fatalf("daily report eventText duplicated fields: %q", got)
	}
	if got := renderEmail(report); !strings.Contains(got, "流量消耗总和") {
		t.Fatal("renderEmail should retain structured fields table for daily reports")
	}

	// Defensive edge case: daily_report with empty Summary still appends sorted Fields.
	emptySummaryReport := domain.NotificationEvent{
		Type:   "daily_report",
		Title:  "日报",
		Fields: map[string]string{"b": "2", "a": "1"},
	}
	if got := eventBody(emptySummaryReport); got != "\na: 1\nb: 2" {
		t.Fatalf("empty-summary daily report dropped fields: %q", got)
	}
}
