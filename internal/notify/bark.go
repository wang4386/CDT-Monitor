package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

// Keep Bark body around 3000 bytes so title/metadata still fit under APNs ~4KB limit.
const barkBodyLimitBytes = 3000

func (s *Service) sendBark(ctx context.Context, config domain.BarkConfig, event domain.NotificationEvent) error {
	if !config.ValidServerURL() {
		return errors.New("invalid Bark server URL")
	}
	deviceKey := strings.TrimSpace(config.DeviceKey)
	if deviceKey == "" {
		return errors.New("missing Bark device key")
	}
	if !config.ValidLevel() {
		return errors.New("invalid Bark level")
	}
	parsed, err := url.Parse(config.EffectiveServerURL())
	if err != nil {
		return errors.New("invalid Bark server URL")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/push"
	payload, err := json.Marshal(struct {
		DeviceKey string `json:"device_key"`
		Title     string `json:"title"`
		Body      string `json:"body"`
		Group     string `json:"group,omitempty"`
		Sound     string `json:"sound,omitempty"`
		Level     string `json:"level,omitempty"`
	}{
		DeviceKey: deviceKey,
		Title:     event.Title,
		Body:      truncateUTF8Bytes(eventBody(event), barkBodyLimitBytes, notifyTruncatedSuffix),
		Group:     config.EffectiveGroup(),
		Sound:     strings.TrimSpace(config.Sound),
		Level:     strings.TrimSpace(config.Level),
	})
	if err != nil {
		return errors.New("failed to encode Bark payload")
	}
	body, err := s.postJSONNoRedirect(ctx, "Bark", parsed.String(), payload)
	if err != nil {
		return err
	}
	var result struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(body, &result) != nil {
		return errors.New("invalid Bark response")
	}
	if result.Code == nil || *result.Code != 200 {
		return errors.New("Bark did not confirm acceptance")
	}
	return nil
}
