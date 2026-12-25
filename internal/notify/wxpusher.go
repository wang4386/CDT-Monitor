package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

const (
	wxPusherSPTEndpoint       = "https://wxpusher.zjiecode.com/api/send/message/simple-push"
	wxPusherAppEndpoint       = "https://wxpusher.zjiecode.com/api/send/message"
	wxPusherSummaryLimitRunes = 100
	wxPusherContentLimitRunes = 40000
)

func truncateRunes(s string, maxRunes int, suffix string) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	suffixRunes := utf8.RuneCountInString(suffix)
	if suffixRunes >= maxRunes {
		return string([]rune(suffix)[:maxRunes])
	}
	return string([]rune(s)[:maxRunes-suffixRunes]) + suffix
}

func parseWxPusherResponse(body []byte, expectedCount int) error {
	// Acceptance is reported for the request and separately for each recipient.
	// Raw server messages may contain credentials. Keep them out of job logs.
	type status struct {
		Code    int   `json:"code"`
		Success *bool `json:"success"`
	}
	var result struct {
		status
		Data []status `json:"data"`
	}
	if json.Unmarshal(body, &result) != nil {
		return errors.New("invalid WxPusher response")
	}
	ok := func(st status) bool { return st.Code == 1000 && (st.Success == nil || *st.Success) }
	if !ok(result.status) || expectedCount <= 0 || len(result.Data) != expectedCount {
		return errors.New("WxPusher did not confirm acceptance")
	}
	for _, item := range result.Data {
		if !ok(item) {
			return errors.New("WxPusher did not confirm acceptance")
		}
	}
	return nil
}

func (s *Service) sendWxPusher(ctx context.Context, config domain.WxPusherConfig, event domain.NotificationEvent) error {
	if !config.ValidMode() {
		return errors.New("invalid WxPusher mode")
	}
	switch config.EffectiveMode() {
	case domain.WxPusherModeSPT:
		if !config.ValidSPT() {
			return errors.New("invalid WxPusher SPT")
		}
		payload, err := json.Marshal(map[string]any{
			"spt":         strings.TrimSpace(config.SPT),
			"content":     eventText(event),
			"contentType": 1,
		})
		if err != nil {
			return errors.New("failed to encode WxPusher payload")
		}
		body, err := s.postJSONNoRedirect(ctx, "WxPusher", wxPusherSPTEndpoint, payload)
		if err != nil {
			return err
		}
		return parseWxPusherResponse(body, 1)
	case domain.WxPusherModeApp:
		appToken := strings.TrimSpace(config.AppToken)
		if appToken == "" {
			return errors.New("missing WxPusher app token")
		}
		uids := config.ParseUIDs()
		if len(uids) == 0 {
			return errors.New("missing WxPusher UID")
		}
		if !config.ValidUIDs() {
			return errors.New("invalid WxPusher UID")
		}
		payload, err := json.Marshal(struct {
			AppToken    string   `json:"appToken"`
			Summary     string   `json:"summary"`
			Content     string   `json:"content"`
			ContentType int      `json:"contentType"`
			UIDs        []string `json:"uids"`
		}{
			AppToken:    appToken,
			Summary:     truncateRunes(event.Title, wxPusherSummaryLimitRunes, "…"),
			Content:     truncateRunes(eventBody(event), wxPusherContentLimitRunes, notifyTruncatedSuffix),
			ContentType: 1,
			UIDs:        uids,
		})
		if err != nil {
			return errors.New("failed to encode WxPusher payload")
		}
		body, err := s.postJSONNoRedirect(ctx, "WxPusher", wxPusherAppEndpoint, payload)
		if err != nil {
			return err
		}
		return parseWxPusherResponse(body, len(uids))
	default:
		return errors.New("invalid WxPusher mode")
	}
}
