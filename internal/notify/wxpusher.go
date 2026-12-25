package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func (s *Service) sendWxPusher(ctx context.Context, config domain.WxPusherConfig, event domain.NotificationEvent) error {
	if !config.ValidSPT() {
		return errors.New("invalid WxPusher SPT")
	}
	payload, err := json.Marshal(map[string]any{
		"spt":         strings.TrimSpace(config.SPT),
		"content":     eventText(event),
		"contentType": 1,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://wxpusher.zjiecode.com/api/send/message/simple-push", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// The SPT is in the request body. Never replay it at a redirect target.
	client := *s.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("WxPusher request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("WxPusher HTTP %d", resp.StatusCode)
	}
	// Acceptance is reported for the request and separately for the recipient.
	// Raw server messages may contain credentials. Keep them out of job logs.
	type status struct {
		Code    int   `json:"code"`
		Success *bool `json:"success"`
	}
	var result struct {
		status
		Data []status `json:"data"`
	}
	const limit = 16 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil {
		return errors.New("invalid WxPusher response")
	}
	ok := func(s status) bool { return s.Code == 1000 && (s.Success == nil || *s.Success) }
	if !ok(result.status) || len(result.Data) != 1 || !ok(result.Data[0]) {
		return errors.New("WxPusher did not confirm acceptance")
	}
	return nil
}
