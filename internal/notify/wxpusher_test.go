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
