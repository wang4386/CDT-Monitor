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

type wxTransport func(*http.Request) (*http.Response, error)

func (f wxTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWxPusherEnabledChannels(t *testing.T) {
	var c domain.Config
	c.Notifications.Webhook = domain.WebhookConfig{Enabled: true, URL: "https://example.invalid"}
	c.Notifications.WxPusher.Enabled = true
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("missing SPT must be inactive")
	}
	c.Notifications.WxPusher.SPT = "SPT_demo-only"
	if !slices.Equal(EnabledChannels(c), []string{"webhook", "wxpusher"}) {
		t.Fatal("webhook and wxpusher should coexist")
	}
	c.Notifications.WxPusher.Enabled = false
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("disabled channel was queued")
	}
}

func TestWxPusherSend(t *testing.T) {
	const token = "SPT_demo-only"
	const accepted = `{"code":1000,"success":true,"data":[{"code":1000}]}`
	event := domain.NotificationEvent{Title: "测试", Summary: "text \"🚀\"\nline", Fields: map[string]string{"阈值": "95%"}}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ok     bool
	}{
		{"accepted", 200, accepted, true},
		{"top-level failure", 200, `{"code":1001,"msg":"SPT_demo-only","data":[{"code":1000}]}`, false},
		{"recipient failure", 200, `{"code":1000,"data":[{"code":1001}]}`, false},
		{"explicit failure", 200, `{"code":1000,"data":[{"code":1000,"success":false}]}`, false},
		{"missing recipient", 200, `{"code":1000,"data":[]}`, false},
		{"multiple recipients", 200, `{"code":1000,"data":[{"code":1000},{"code":1000}]}`, false},
		{"malformed", 200, accepted + "x", false},
		{"oversize", 200, accepted + strings.Repeat(" ", 16<<10), false},
		{"redirect", 307, accepted, false},
		{"http error", 503, token, false},
		{"transport error", 0, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New()
			calls := 0
			svc.httpClient.Transport = wxTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || req.Method != "POST" || req.URL.String() != "https://wxpusher.zjiecode.com/api/send/message/simple-push" || req.Header.Get("Content-Type") != "application/json" {
					t.Fatal("unexpected request")
				}
				defer req.Body.Close()
				var payload map[string]any
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || len(payload) != 3 || payload["spt"] != token || payload["contentType"] != float64(1) || payload["content"] != eventText(event) {
					t.Fatal("incorrect personal push payload")
				}
				if tc.status == 0 {
					return nil, errors.New(token)
				}
				resp := &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
				if tc.status == 307 {
					resp.Header.Set("Location", "https://example.invalid/redirect")
				}
				return resp, nil
			})
			var c domain.Config
			c.Notifications.WxPusher.SPT = " " + token + " "
			err := svc.Send(context.Background(), "wxpusher", event, c)
			if calls != 1 || (err == nil) != tc.ok {
				t.Fatal("unexpected request count or acceptance result")
			}
			if err != nil && strings.Contains(err.Error(), token) {
				t.Fatal("error exposed SPT")
			}
		})
	}
}

func TestWxPusherInvalidCredentialsDoNotSend(t *testing.T) {
	svc := New()
	svc.httpClient.Transport = wxTransport(func(*http.Request) (*http.Response, error) { t.Fatal("invalid SPT reached transport"); return nil, nil })
	for _, token := range []string{"", "APP_not-spt", "SPT_a b", "SPT_" + strings.Repeat("x", 241)} {
		if err := svc.sendWxPusher(context.Background(), domain.WxPusherConfig{SPT: token}, domain.NotificationEvent{}); err == nil {
			t.Fatal("invalid SPT accepted")
		}
	}
}

func TestWxPusherDualModeEnabledChannels(t *testing.T) {
	var c domain.Config
	c.Notifications.WxPusher = domain.WxPusherConfig{Enabled: true, Mode: domain.WxPusherModeApp, AppToken: "AT_demo"}
	if len(EnabledChannels(c)) != 0 {
		t.Fatalf("app mode missing UIDs must not be active: %v", EnabledChannels(c))
	}
	c.Notifications.WxPusher.UIDs = "UID_alpha"
	if !slices.Equal(EnabledChannels(c), []string{"wxpusher"}) {
		t.Fatalf("valid app mode should be active without SPT: %v", EnabledChannels(c))
	}
	c.Notifications.WxPusher.Mode = domain.WxPusherModeSPT
	if len(EnabledChannels(c)) != 0 {
		t.Fatalf("spt mode missing SPT must not be active even with app credentials: %v", EnabledChannels(c))
	}
	c.Notifications.WxPusher.SPT = "SPT_demo-only"
	if !slices.Equal(EnabledChannels(c), []string{"wxpusher"}) {
		t.Fatalf("valid spt mode should be active: %v", EnabledChannels(c))
	}
	c.Notifications.WxPusher.Mode = "invalid"
	if len(EnabledChannels(c)) != 0 {
		t.Fatalf("invalid mode must not be active: %v", EnabledChannels(c))
	}
}

func TestWxPusherAppModeSend(t *testing.T) {
	const appToken = "AT_demo-app-secret"
	const uid1 = "UID_first-user"
	const uid2 = "UID_second-user"
	const acceptedTwo = `{"code":1000,"success":true,"data":[{"code":1000,"success":true},{"code":1000}]}`
	event := domain.NotificationEvent{Title: "测试标题", Summary: "text \"🚀\"\nline", Fields: map[string]string{"阈值": "95%"}}
	for _, tc := range []struct {
		name   string
		uids   string
		wantN  int
		status int
		body   string
		err    error
		ok     bool
	}{
		{"accepted single", uid1, 1, 200, `{"code":1000,"data":[{"code":1000}]}`, nil, true},
		{"accepted multi dedup", " " + uid1 + "\r\n" + uid2 + ", " + uid1 + "，\n", 2, 200, acceptedTwo, nil, true},
		{"top-level code failure", uid1 + "\n" + uid2, 2, 200, `{"code":1001,"msg":"` + appToken + `","data":[{"code":1000},{"code":1000}]}`, nil, false},
		{"top-level success false", uid1 + "\n" + uid2, 2, 200, `{"code":1000,"success":false,"data":[{"code":1000},{"code":1000}]}`, nil, false},
		{"partial recipient failure", uid1 + "\n" + uid2, 2, 200, `{"code":1000,"data":[{"code":1000},{"code":1001,"status":"` + uid2 + `"}]}`, nil, false},
		{"recipient success false", uid1 + "\n" + uid2, 2, 200, `{"code":1000,"data":[{"code":1000},{"code":1000,"success":false}]}`, nil, false},
		{"missing recipient result", uid1 + "\n" + uid2, 2, 200, `{"code":1000,"data":[{"code":1000}]}`, nil, false},
		{"extra recipient result", uid1, 1, 200, acceptedTwo, nil, false},
		{"empty data", uid1, 1, 200, `{"code":1000,"data":[]}`, nil, false},
		{"malformed", uid1 + "\n" + uid2, 2, 200, acceptedTwo + "x", nil, false},
		{"oversize", uid1 + "\n" + uid2, 2, 200, acceptedTwo + strings.Repeat(" ", 16<<10), nil, false},
		{"redirect", uid1 + "\n" + uid2, 2, 307, acceptedTwo, nil, false},
		{"http error leaks secrets", uid1 + "\n" + uid2, 2, 503, appToken + " " + uid1, nil, false},
		{"transport error", uid1 + "\n" + uid2, 2, 0, "", errors.New("dial " + appToken + " " + uid1), false},
		{"timeout error", uid1 + "\n" + uid2, 2, 0, "", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New()
			calls := 0
			svc.httpClient.Transport = wxTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || req.Method != http.MethodPost || req.URL.String() != "https://wxpusher.zjiecode.com/api/send/message" || req.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("unexpected request: method=%s url=%s contentType=%s", req.Method, req.URL.String(), req.Header.Get("Content-Type"))
				}
				defer req.Body.Close()
				var payload struct {
					AppToken    string   `json:"appToken"`
					Summary     string   `json:"summary"`
					Content     string   `json:"content"`
					ContentType int      `json:"contentType"`
					UIDs        []string `json:"uids"`
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					t.Fatalf("decode payload: %v", err)
				}
				if payload.AppToken != appToken || payload.Summary != event.Title || payload.Content != eventBody(event) || payload.ContentType != 1 || len(payload.UIDs) != tc.wantN {
					t.Fatalf("unexpected app push payload: %+v", payload)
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
			c.Notifications.WxPusher = domain.WxPusherConfig{
				Enabled:  true,
				Mode:     domain.WxPusherModeApp,
				AppToken: " " + appToken + " ",
				UIDs:     tc.uids,
			}
			err := svc.Send(context.Background(), "wxpusher", event, c)
			if calls != 1 || (err == nil) != tc.ok {
				t.Fatalf("calls=%d err=%v ok=%v", calls, err, tc.ok)
			}
			if err != nil {
				msg := err.Error()
				if strings.Contains(msg, appToken) || strings.Contains(msg, uid1) || strings.Contains(msg, uid2) {
					t.Fatalf("error exposed sensitive data: %q", msg)
				}
			}
		})
	}
}

func TestWxPusherAppModeTruncatesRunes(t *testing.T) {
	longEvent := domain.NotificationEvent{
		Title:   strings.Repeat("标", 120),
		Summary: strings.Repeat("文", 40050),
	}
	svc := New()
	svc.httpClient.Transport = wxTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		var payload struct {
			Summary string `json:"summary"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if n := utf8.RuneCountInString(payload.Summary); n != 100 || !strings.HasSuffix(payload.Summary, "…") {
			t.Fatalf("summary rune count = %d, want 100 with ellipsis", n)
		}
		if n := utf8.RuneCountInString(payload.Content); n != 40000 || !strings.HasSuffix(payload.Content, notifyTruncatedSuffix) {
			t.Fatalf("content rune count = %d, want 40000 with truncation suffix", n)
		}
		if !utf8.ValidString(payload.Summary) || !utf8.ValidString(payload.Content) {
			t.Fatal("truncated payload contains invalid UTF-8")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":1000,"data":[{"code":1000}]}`))}, nil
	})
	var c domain.Config
	c.Notifications.WxPusher = domain.WxPusherConfig{
		Enabled:  true,
		Mode:     domain.WxPusherModeApp,
		AppToken: "AT_demo",
		UIDs:     "UID_one",
	}
	if err := svc.Send(context.Background(), "wxpusher", longEvent, c); err != nil {
		t.Fatalf("unexpected send error: %v", err)
	}
}

func TestWxPusherAppModeInvalidConfigDoesNotSend(t *testing.T) {
	svc := New()
	svc.httpClient.Transport = wxTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid WxPusher config reached transport")
		return nil, nil
	})
	for _, cfg := range []domain.WxPusherConfig{
		{Mode: "bad-mode", AppToken: "AT_canary", UIDs: "UID_canary"},
		{Mode: domain.WxPusherModeApp, AppToken: "   ", UIDs: "UID_canary"},
		{Mode: domain.WxPusherModeApp, AppToken: "AT_canary", UIDs: ""},
		{Mode: domain.WxPusherModeApp, AppToken: "AT_canary", UIDs: "UID_ok\nbad_canary"},
	} {
		err := svc.sendWxPusher(context.Background(), cfg, domain.NotificationEvent{Title: "t"})
		if err == nil {
			t.Fatalf("invalid config accepted: %+v", cfg)
		}
		if strings.Contains(err.Error(), "canary") || strings.Contains(err.Error(), "bad-mode") {
			t.Fatalf("error leaked sensitive or raw input: %q", err.Error())
		}
	}
}
