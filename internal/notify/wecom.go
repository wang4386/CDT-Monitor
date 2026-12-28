package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

const (
	wecomWebhookEndpoint = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send"
	// Official WeCom group robot text.content limit is 2048 UTF-8 bytes.
	wecomBodyLimitBytes = 2048
)

func wecomErrCodeError(code int) error {
	switch code {
	case 93000:
		return errors.New("企业微信机器人 key 无效或已被移出群聊（errcode 93000）")
	case 45009:
		return errors.New("企业微信发送频率超限，请稍后重试（errcode 45009）")
	case 40008:
		return errors.New("企业微信消息类型不合法（errcode 40008）")
	case 40058:
		return errors.New("企业微信消息参数不合法或内容超长（errcode 40058）")
	default:
		return fmt.Errorf("企业微信未确认受理（errcode %d）", code)
	}
}

func (s *Service) sendWeCom(ctx context.Context, config domain.WeComConfig, event domain.NotificationEvent) error {
	key := strings.TrimSpace(config.Key)
	if key == "" {
		return errors.New("missing WeCom webhook key")
	}
	parsed, err := url.Parse(wecomWebhookEndpoint)
	if err != nil {
		return errors.New("invalid WeCom request")
	}
	query := parsed.Query()
	query.Set("key", key)
	parsed.RawQuery = query.Encode()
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
			Content: truncateUTF8Bytes(eventText(event), wecomBodyLimitBytes, notifyTruncatedSuffix),
		},
	})
	if err != nil {
		return errors.New("failed to encode WeCom payload")
	}
	body, err := s.postJSONNoRedirect(ctx, "WeCom", parsed.String(), payload)
	if err != nil {
		return err
	}
	var result struct {
		ErrCode *int `json:"errcode"`
	}
	if json.Unmarshal(body, &result) != nil {
		return errors.New("invalid WeCom response")
	}
	if result.ErrCode == nil {
		return errors.New("WeCom did not confirm acceptance")
	}
	if *result.ErrCode != 0 {
		return wecomErrCodeError(*result.ErrCode)
	}
	return nil
}
