package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func TestDingTalkEnabledChannels(t *testing.T) {
	var c domain.Config
	c.Notifications.Webhook = domain.WebhookConfig{Enabled: true, URL: "https://example.invalid"}
	c.Notifications.DingTalk = domain.DingTalkConfig{Enabled: true}
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("missing DingTalk access_token must be inactive")
	}
	c.Notifications.DingTalk.AccessToken = "dt-token"
	if !slices.Equal(EnabledChannels(c), []string{"webhook", "dingtalk"}) {
		t.Fatalf("webhook and dingtalk should coexist, got %v", EnabledChannels(c))
	}
	c.Notifications.DingTalk.Enabled = false
	if !slices.Equal(EnabledChannels(c), []string{"webhook"}) {
		t.Fatal("disabled DingTalk channel was queued")
	}
}

func TestDingTalkSend(t *testing.T) {
	const token = "A_dingtalk_secret_token"
	const secret = "SEC_dingtalk_signing_secret"
	event := domain.NotificationEvent{
		Type:    "threshold",
		Title:   "流量阈值告警",
		Summary: "使用率达到 96%",
		Fields:  map[string]string{"设定阈值": "95%", "当前流量": "192.00 GB"},
	}

	for _, tc := range []struct {
		name     string
		secret   string
		status   int
		body     string
		err      error
		ok       bool
		wantText string
	}{
		{"accepted unsigned", "", 200, `{"errcode":0,"errmsg":"ok"}`, nil, true, ""},
		{"accepted signed", secret, 200, `{"errcode":0,"errmsg":"ok"}`, nil, true, ""},
		{"missing errcode", "", 200, `{"errmsg":"ok"}`, nil, false, "did not confirm acceptance"},
		{"errcode 300001", "", 200, `{"errcode":300001,"errmsg":"raw ` + token + `"}`, nil, false, "300001"},
		{"errcode 300005", "", 200, `{"errcode":300005,"errmsg":"raw ` + token + `"}`, nil, false, "300005"},
		{"errcode 310000", secret, 200, `{"errcode":310000,"errmsg":"sign ` + secret + `"}`, nil, false, "310000"},
		{"errcode 130101", "", 200, `{"errcode":130101,"errmsg":"too fast"}`, nil, false, "130101"},
		{"errcode 410100", "", 200, `{"errcode":410100,"errmsg":"limit"}`, nil, false, "410100"},
		{"errcode 460101", "", 200, `{"errcode":460101,"errmsg":"too long"}`, nil, false, "460101"},
		{"unknown errcode sanitized", "", 200, `{"errcode":99999,"errmsg":"leak ` + token + `"}`, nil, false, "99999"},
		{"malformed json", "", 200, `{"errcode":0}x`, nil, false, "invalid DingTalk response"},
		{"oversize response", "", 200, `{"errcode":0}` + strings.Repeat(" ", 16<<10), nil, false, "invalid DingTalk response"},
		{"redirect blocked", secret, 302, `{"errcode":0}`, nil, false, "HTTP 302"},
		{"http 500 leaks token", secret, 500, "boom " + token + " " + secret, nil, false, "HTTP 500"},
		{"transport error", secret, 0, "", errors.New("Post https://oapi.dingtalk.com/robot/send?access_token=" + token + "&sign=" + secret), false, "request failed"},
		{"timeout error", secret, 0, "", context.DeadlineExceeded, false, "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New()
			calls := 0
			svc.httpClient.Transport = gotifyTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || req.Method != http.MethodPost ||
					req.URL.Scheme != "https" || req.URL.Host != "oapi.dingtalk.com" || req.URL.Path != "/robot/send" ||
					req.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("unexpected request: method=%s url=%s ct=%s", req.Method, req.URL.String(), req.Header.Get("Content-Type"))
				}
				q := req.URL.Query()
				if q.Get("access_token") != token {
					t.Fatalf("access_token mismatch")
				}
				if tc.secret == "" {
					if q.Get("timestamp") != "" || q.Get("sign") != "" {
						t.Fatal("unsigned DingTalk request must not include timestamp or sign")
					}
				} else {
					ts := q.Get("timestamp")
					sig := q.Get("sign")
					if _, err := strconv.ParseInt(ts, 10, 64); err != nil {
						t.Fatalf("invalid timestamp %q: %v", ts, err)
					}
					mac := hmac.New(sha256.New, []byte(tc.secret))
					_, _ = mac.Write([]byte(ts + "\n" + tc.secret))
					want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
					if sig != want {
						t.Fatalf("signature mismatch: got=%q want=%q", sig, want)
					}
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
			c.Notifications.DingTalk = domain.DingTalkConfig{
				Enabled:     true,
				AccessToken: " " + token + " ",
				Secret:      " " + tc.secret + " ",
			}
			err := svc.Send(context.Background(), "dingtalk", event, c)
			if calls != 1 || (err == nil) != tc.ok {
				t.Fatalf("calls=%d err=%v ok=%v", calls, err, tc.ok)
			}
			if err != nil {
				msg := err.Error()
				if !strings.Contains(msg, tc.wantText) {
					t.Fatalf("err = %q, want substring %q", msg, tc.wantText)
				}
				if strings.Contains(msg, token) || strings.Contains(msg, secret) || strings.Contains(msg, "raw ") || strings.Contains(msg, "leak ") || strings.Contains(msg, "boom") || strings.Contains(msg, "too fast") {
					t.Fatalf("DingTalk error leaked sensitive or raw response details: %q", msg)
				}
			}
		})
	}
}

func TestDingTalkTruncatesUTF8BodyBoundary(t *testing.T) {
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
	c.Notifications.DingTalk = domain.DingTalkConfig{Enabled: true, AccessToken: "dt-token"}
	longEvent := domain.NotificationEvent{Title: "日报", Summary: strings.Repeat("汉", 6200) + "🚨"}
	if err := svc.Send(context.Background(), "dingtalk", longEvent, c); err != nil {
		t.Fatal(err)
	}
	if len(gotContent) > dingTalkBodyLimitBytes || !utf8.ValidString(gotContent) || !strings.HasSuffix(gotContent, notifyTruncatedSuffix) {
		t.Fatalf("invalid truncated DingTalk content: len=%d validUTF8=%v hasSuffix=%v", len(gotContent), utf8.ValidString(gotContent), strings.HasSuffix(gotContent, notifyTruncatedSuffix))
	}
}
