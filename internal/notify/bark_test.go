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
	"unicode/utf8"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func TestBarkEnabledChannels(t *testing.T) {
	var c domain.Config
	c.Notifications.Webhook = domain.WebhookConfig{Enabled: true, URL: "https://example.invalid"}
	c.Notifications.Bark = domain.BarkConfig{Enabled: true}
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("missing Bark device_key must be inactive")
	}
	c.Notifications.Bark.DeviceKey = "bark-key"
	if !slices.Equal(EnabledChannels(c), []string{"webhook", "bark"}) {
		t.Fatalf("webhook and bark should coexist, got %v", EnabledChannels(c))
	}
	c.Notifications.Bark.Level = "critical"
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("invalid Bark level must be inactive")
	}
	c.Notifications.Bark.Level = "timeSensitive"
	c.Notifications.Bark.ServerURL = "ftp://bad.local"
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("invalid Bark server URL must be inactive")
	}
	c.Notifications.Bark.ServerURL = ""
	c.Notifications.Bark.Enabled = false
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("disabled Bark channel was queued")
	}
}

func TestBarkSend(t *testing.T) {
	const deviceKey = "A_bark_secret_device_key"
	const customURL = "http://192.168.1.20:8080/bark/"
	const accepted = `{"code":200,"message":"success","timestamp":1700000000}`
	event := domain.NotificationEvent{
		Type:    "threshold",
		Title:   "流量阈值告警",
		Summary: "使用率达到 96%",
		Fields:  map[string]string{"设定阈值": "95%", "当前流量": "192.00 GB"},
	}

	for _, tc := range []struct {
		name         string
		serverURL    string
		wantEndpoint string
		group        string
		wantGroup    string
		sound        string
		level        string
		status       int
		body         string
		err          error
		ok           bool
	}{
		{"default server and group", "", "https://api.day.app/push", "", "CDT Monitor", "", "", 200, accepted, nil, true},
		{"custom server with options", " " + customURL + " ", "http://192.168.1.20:8080/bark/push", " 告警 ", "告警", " alarm ", " timeSensitive ", 200, accepted, nil, true},
		{"code zero rejected", "", "https://api.day.app/push", "", "CDT Monitor", "", "", 200, `{"code":0}`, nil, false},
		{"code 400 rejected", "", "https://api.day.app/push", "", "CDT Monitor", "", "", 200, `{"code":400,"message":"` + deviceKey + `"}`, nil, false},
		{"missing code rejected", "", "https://api.day.app/push", "", "CDT Monitor", "", "", 200, `{"message":"ok"}`, nil, false},
		{"malformed json", "", "https://api.day.app/push", "", "CDT Monitor", "", "", 200, accepted + "x", nil, false},
		{"oversize response", "", "https://api.day.app/push", "", "CDT Monitor", "", "", 200, accepted + strings.Repeat(" ", 16<<10), nil, false},
		{"redirect blocked", customURL, "http://192.168.1.20:8080/bark/push", "", "CDT Monitor", "", "", 307, accepted, nil, false},
		{"http 401 leaks secret", customURL, "http://192.168.1.20:8080/bark/push", "", "CDT Monitor", "", "", 401, deviceKey + " " + customURL, nil, false},
		{"http 503", customURL, "http://192.168.1.20:8080/bark/push", "", "CDT Monitor", "", "", 503, "boom " + deviceKey, nil, false},
		{"transport error", customURL, "http://192.168.1.20:8080/bark/push", "", "CDT Monitor", "", "", 0, "", errors.New("dial " + customURL + " " + deviceKey), false},
		{"timeout error", customURL, "http://192.168.1.20:8080/bark/push", "", "CDT Monitor", "", "", 0, "", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New()
			calls := 0
			svc.httpClient.Transport = gotifyTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || req.Method != http.MethodPost || req.URL.String() != tc.wantEndpoint ||
					req.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("unexpected request: method=%s url=%s ct=%s", req.Method, req.URL.String(), req.Header.Get("Content-Type"))
				}
				if strings.Contains(req.URL.String(), deviceKey) {
					t.Fatal("Bark device_key must never appear in request URL")
				}
				defer req.Body.Close()
				var payload map[string]any
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					t.Fatalf("decode payload: %v", err)
				}
				if payload["device_key"] != deviceKey || payload["title"] != event.Title || payload["group"] != tc.wantGroup {
					t.Fatalf("unexpected payload: %+v", payload)
				}
				if payload["body"] != eventBody(event) || strings.Contains(payload["body"].(string), event.Title) {
					t.Fatalf("Bark body duplicated title or mismatched eventBody: %q", payload["body"])
				}
				if tc.sound == "" {
					if _, exists := payload["sound"]; exists {
						t.Fatalf("expected sound omitted, got %v", payload["sound"])
					}
				} else if payload["sound"] != strings.TrimSpace(tc.sound) {
					t.Fatalf("sound = %v, want %q", payload["sound"], strings.TrimSpace(tc.sound))
				}
				if tc.level == "" {
					if _, exists := payload["level"]; exists {
						t.Fatalf("expected level omitted, got %v", payload["level"])
					}
				} else if payload["level"] != strings.TrimSpace(tc.level) {
					t.Fatalf("level = %v, want %q", payload["level"], strings.TrimSpace(tc.level))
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
			c.Notifications.Bark = domain.BarkConfig{
				Enabled:   true,
				ServerURL: tc.serverURL,
				DeviceKey: " " + deviceKey + " ",
				Group:     tc.group,
				Sound:     tc.sound,
				Level:     tc.level,
			}
			err := svc.Send(context.Background(), "bark", event, c)
			if calls != 1 || (err == nil) != tc.ok {
				t.Fatalf("calls=%d err=%v ok=%v", calls, err, tc.ok)
			}
			if err != nil {
				msg := err.Error()
				if strings.Contains(msg, deviceKey) || strings.Contains(msg, customURL) || strings.Contains(msg, "192.168.1.20") || strings.Contains(msg, "boom") {
					t.Fatalf("Bark error leaked sensitive or raw details: %q", msg)
				}
			}
		})
	}
}

func TestBarkTruncatesUTF8BodyBoundary(t *testing.T) {
	const deviceKey = "A_bark_trunc_key"
	var gotBody string
	svc := New()
	svc.httpClient.Transport = gotifyTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		var payload struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		gotBody = payload.Body
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":200}`))}, nil
	})
	var c domain.Config
	c.Notifications.Bark = domain.BarkConfig{Enabled: true, DeviceKey: deviceKey}

	// Exact 3000-byte ASCII summary passes through without truncation notice.
	exact := strings.Repeat("a", barkBodyLimitBytes)
	if err := svc.Send(context.Background(), "bark", domain.NotificationEvent{Title: "t", Summary: exact}, c); err != nil {
		t.Fatal(err)
	}
	if gotBody != exact {
		t.Fatalf("exact 3000-byte body was altered: len=%d", len(gotBody))
	}

	// Multibyte Chinese + 4-byte emoji exceeding 3000 bytes truncates cleanly on rune boundary.
	longSummary := strings.Repeat("中", 1005) + "🚨"
	if err := svc.Send(context.Background(), "bark", domain.NotificationEvent{Title: "t", Summary: longSummary}, c); err != nil {
		t.Fatal(err)
	}
	if len(gotBody) > barkBodyLimitBytes || !utf8.ValidString(gotBody) || !strings.HasSuffix(gotBody, notifyTruncatedSuffix) {
		t.Fatalf("invalid truncated Bark body: len=%d validUTF8=%v hasSuffix=%v", len(gotBody), utf8.ValidString(gotBody), strings.HasSuffix(gotBody, notifyTruncatedSuffix))
	}
}

func TestBarkInvalidConfigDoesNotSend(t *testing.T) {
	svc := New()
	svc.httpClient.Transport = gotifyTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid Bark config reached transport")
		return nil, nil
	})
	const canaryKey = "A_bark_canary_key"
	for _, cfg := range []domain.BarkConfig{
		{DeviceKey: "   "},
		{ServerURL: "ftp://192.168.1.1", DeviceKey: canaryKey},
		{ServerURL: "http://192.168.1.1?key=" + canaryKey, DeviceKey: canaryKey},
		{DeviceKey: canaryKey, Level: "critical"},
	} {
		err := svc.sendBark(context.Background(), cfg, domain.NotificationEvent{Title: "t"})
		if err == nil {
			t.Fatalf("invalid config accepted: %+v", cfg)
		}
		if strings.Contains(err.Error(), canaryKey) || strings.Contains(err.Error(), "192.168.1.1") {
			t.Fatalf("error leaked URL or key: %q", err.Error())
		}
	}
}
