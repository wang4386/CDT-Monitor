package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

const (
	dingTalkWebhookEndpoint = "https://oapi.dingtalk.com/robot/send"
	dingTalkBodyLimitBytes  = 18000
)

func appendDingTalkSignature(endpoint, secret string, now time.Time) (string, error) {
	timestamp := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "\n" + secret))
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	query.Set("timestamp", timestamp)
	query.Set("sign", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func dingTalkErrCodeError(code int) error {
	switch code {
	case 300001:
		return errors.New("钉钉机器人 access_token 无效或参数错误（errcode 300001）")
	case 300005:
		return errors.New("钉钉机器人 access_token 不存在或已失效（errcode 300005）")
	case 310000:
		return errors.New("钉钉拒绝请求：签名、关键词或 IP 白名单校验未通过（errcode 310000）")
	case 130101:
		return errors.New("钉钉发送频率超限，请稍后重试（errcode 130101）")
	case 410100:
		return errors.New("钉钉发送频率超限触发限流，请稍后重试（errcode 410100）")
	case 460101:
		return errors.New("钉钉消息体超过大小限制（errcode 460101）")
	default:
		return fmt.Errorf("钉钉未确认受理（errcode %d）", code)
	}
}

func (s *Service) sendDingTalk(ctx context.Context, config domain.DingTalkConfig, event domain.NotificationEvent) error {
	accessToken := strings.TrimSpace(config.AccessToken)
	if accessToken == "" {
		return errors.New("missing DingTalk access token")
	}
	parsed, err := url.Parse(dingTalkWebhookEndpoint)
	if err != nil {
		return errors.New("invalid DingTalk request")
	}
	query := parsed.Query()
	query.Set("access_token", accessToken)
	parsed.RawQuery = query.Encode()
	endpoint := parsed.String()
	if secret := strings.TrimSpace(config.Secret); secret != "" {
		endpoint, err = appendDingTalkSignature(endpoint, secret, time.Now())
		if err != nil {
			return errors.New("failed to sign DingTalk request")
		}
	}
	payload, err := json.Marshal(struct {
		MsgType string `json:"msgtype"`
		Text    struct {
			Content string `json:"content"`
		} `json:"text"`
	}{
		MsgType: "text",
		Text: struct {
			Content string `json:"content"`
		}{
			Content: truncateUTF8Bytes(eventText(event), dingTalkBodyLimitBytes, notifyTruncatedSuffix),
		},
	})
	if err != nil {
		return errors.New("failed to encode DingTalk payload")
	}
	body, err := s.postJSONNoRedirect(ctx, "DingTalk", endpoint, payload)
	if err != nil {
		return err
	}
	var result struct {
		ErrCode *int `json:"errcode"`
	}
	if json.Unmarshal(body, &result) != nil {
		return errors.New("invalid DingTalk response")
	}
	if result.ErrCode == nil {
		return errors.New("DingTalk did not confirm acceptance")
	}
	if *result.ErrCode != 0 {
		return dingTalkErrCodeError(*result.ErrCode)
	}
	return nil
}
