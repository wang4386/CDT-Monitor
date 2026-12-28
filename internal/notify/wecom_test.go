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

func TestWeComEnabledChannels(t *testing.T) {
	var c domain.Config
	c.Notifications.Webhook = domain.WebhookConfig{Enabled: true, URL: "https://example.invalid"}
	c.Notifications.WeCom = domain.WeComConfig{Enabled: true}
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("missing WeCom key must be inactive")
	}
	c.Notifications.WeCom.Key = "wecom-key"
	if !slices.Equal(EnabledChannels(c), []string{"webhook", "wecom"}) {
		t.Fatalf("webhook and wecom should coexist, got %v", EnabledChannels(c))
	}
	c.Notifications.WeCom.Enabled = false
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("disabled WeCom channel was queued")
	}
}

func TestWeComSend(t *testing.T) {
	const key = "A_wecom_secret_key"
	event := domain.NotificationEvent{
		Type:    "threshold",
		Title:   "流量阈值告警",
		Summary: "使用率达到 96%",
		Fields:  map[string]string{"设定阈值": "95%", "当前流量": "192.00 GB"},
	}

	for _, tc := range []struct {
		name     string
		status   int
		body     string
		err      error
		ok       bool
		wantText string
	}{
		{"accepted", 200, `{"errcode":0,"errmsg":"ok"}`, nil, true, ""},
		{"missing errcode", 200, `{"errmsg":"ok"}`, nil, false, "did not confirm acceptance"},
		{"errcode 93000", 200, `{"errcode":93000,"errmsg":"invalid ` + key + `"}`, nil, false, "93000"},
		{"errcode 45009", 200, `{"errcode":45009,"errmsg":"api freq out of limit"}`, nil, false, "45009"},
		{"errcode 40008", 200, `{"errcode":40008,"errmsg":"invalid msgtype"}`, nil, false, "40008"},
		{"errcode 40058", 200, `{"errcode":40058,"errmsg":"invalid param"}`, nil, false, "40058"},
		{"unknown errcode sanitized", 200, `{"errcode":88888,"errmsg":"leak ` + key + `"}`, nil, false, "88888"},
		{"malformed json", 200, `{"errcode":0}x`, nil, false, "invalid WeCom response"},
		{"oversize response", 200, `{"errcode":0}` + strings.Repeat(" ", 16<<10), nil, false, "invalid WeCom response"},
		{"redirect blocked", 302, `{"errcode":0}`, nil, false, "HTTP 302"},
		{"http 502 leaks key", 502, "boom " + key, nil, false, "HTTP 502"},
		{"transport error", 0, "", errors.New("Post https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + key), false, "request failed"},
		{"timeout error", 0, "", context.DeadlineExceeded, false, "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New()
			calls := 0
			svc.httpClient.Transport = gotifyTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || req.Method != http.MethodPost ||
					req.URL.Scheme != "https" || req.URL.Host != "qyapi.weixin.qq.com" || req.URL.Path != "/cgi-bin/webhook/send" ||
					req.URL.Query().Get("key") != key || req.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("unexpected request: method=%s url=%s ct=%s", req.Method, req.URL.String(), req.Header.Get("Content-Type"))
				}
				defer req.Body.Close()
				var payload struct {
					MsgType string `json:"msgtype"`
					Text    struct {
						Content string `json:"content"`
					} `json:"text"`
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					t.Fatalf("decode payload: %v", err)
				}
				if payload.MsgType != "text" || payload.Text.Content != eventText(event) {
					t.Fatalf("unexpected payload: %+v", payload)
				}
				if tc.err != nil {
					return nil, tc.err
				}
				resp := &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
				if tc.status == 302 {
					resp.Header.Set("Location", "https://example.invalid/redirect")
				}
				return resp, nil
			})
			var c domain.Config
			c.Notifications.WeCom = domain.WeComConfig{Enabled: true, Key: " " + key + " "}
			err := svc.Send(context.Background(), "wecom", event, c)
			if calls != 1 || (err == nil) != tc.ok {
				t.Fatalf("calls=%d err=%v ok=%v", calls, err, tc.ok)
			}
			if err != nil {
				msg := err.Error()
				if !strings.Contains(msg, tc.wantText) {
					t.Fatalf("err = %q, want substring %q", msg, tc.wantText)
				}
				if strings.Contains(msg, key) || strings.Contains(msg, "invalid ") && strings.Contains(msg, "msgtype") || strings.Contains(msg, "leak ") || strings.Contains(msg, "boom") || strings.Contains(msg, "api freq") {
					t.Fatalf("WeCom error leaked sensitive or raw response details: %q", msg)
				}
			}
		})
	}
}

func TestWeComTruncatesUTF8BodyStrictlyAt2048Bytes(t *testing.T) {
	var gotContent string
	svc := New()
	svc.httpClient.Transport = gotifyTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		var payload struct {
			Text struct {
				Content string `json:"content"`
			} `json:"text"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		gotContent = payload.Text.Content
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"errcode":0}`))}, nil
	})
	var c domain.Config
	c.Notifications.WeCom = domain.WeComConfig{Enabled: true, Key: "wc-key"}

	// Build an event whose eventText is exactly 2048 bytes: must remain intact.
	prefixLen := len(eventText(domain.NotificationEvent{Title: "t"}))
	exactEvent := domain.NotificationEvent{Title: "t", Summary: strings.Repeat("x", wecomBodyLimitBytes-prefixLen)}
	if err := svc.Send(context.Background(), "wecom", exactEvent, c); err != nil {
		t.Fatal(err)
	}
	if len(gotContent) != wecomBodyLimitBytes || gotContent != eventText(exactEvent) {
		t.Fatalf("exact 2048-byte WeCom content altered: len=%d", len(gotContent))
	}

	// 2049 bytes must truncate with notice.
	overEvent := domain.NotificationEvent{Title: "t", Summary: strings.Repeat("x", wecomBodyLimitBytes-prefixLen+1)}
	if err := svc.Send(context.Background(), "wecom", overEvent, c); err != nil {
		t.Fatal(err)
	}
	if len(gotContent) > wecomBodyLimitBytes || !utf8.ValidString(gotContent) ||
		!strings.HasSuffix(gotContent, notifyTruncatedSuffix) ||
		!strings.Contains(gotContent, "控制台") || !strings.Contains(gotContent, "邮件") {
		t.Fatalf("invalid truncated ASCII WeCom content: len=%d valid=%v", len(gotContent), utf8.ValidString(gotContent))
	}

	// Multibyte Chinese + 4-byte emoji hitting byte boundaries must never split a rune.
	for _, offset := range []int{0, 1, 2, 3} {
		mbEvent := domain.NotificationEvent{
			Title:   "日报",
			Summary: strings.Repeat("a", offset) + strings.Repeat("中", 700) + "🚨",
		}
		if err := svc.Send(context.Background(), "wecom", mbEvent, c); err != nil {
			t.Fatal(err)
		}
		if len(gotContent) > wecomBodyLimitBytes || !utf8.ValidString(gotContent) ||
			!strings.HasSuffix(gotContent, notifyTruncatedSuffix) {
			t.Fatalf("offset=%d invalid truncated multibyte WeCom content: len=%d valid=%v", offset, len(gotContent), utf8.ValidString(gotContent))
		}
	}
}
