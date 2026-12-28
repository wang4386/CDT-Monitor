package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func (s *Service) sendGotify(ctx context.Context, config domain.GotifyConfig, event domain.NotificationEvent) error {
	if !config.ValidServerURL() {
		return errors.New("invalid Gotify server URL")
	}
	token := strings.TrimSpace(config.Token)
	if token == "" {
		return errors.New("missing Gotify token")
	}
	if !config.ValidPriority() {
		return errors.New("Gotify priority must be between 0 and 10")
	}
	parsed, err := url.Parse(strings.TrimSpace(config.ServerURL))
	if err != nil {
		return errors.New("invalid Gotify server URL")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/message"
	payload, err := json.Marshal(struct {
		Title    string `json:"title"`
		Message  string `json:"message"`
		Priority *int   `json:"priority,omitempty"`
	}{
		Title:    event.Title,
		Message:  eventBody(event),
		Priority: config.Priority,
	})
	if err != nil {
		return errors.New("failed to encode Gotify payload")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parsed.String(), bytes.NewReader(payload))
	if err != nil {
		return errors.New("invalid Gotify server URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gotify-Key", token)
	// The app token is sent in X-Gotify-Key. Never replay it at a redirect target.
	client := *s.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("Gotify request timed out")
		}
		return errors.New("Gotify request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Gotify HTTP %d", resp.StatusCode)
	}
	// Never echo raw response bodies, URLs, or tokens into job logs or outbox errors.
	const limit = 16 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var result struct {
		ID int64 `json:"id"`
	}
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil {
		return errors.New("invalid Gotify response")
	}
	if result.ID <= 0 {
		return errors.New("Gotify did not confirm acceptance")
	}
	return nil
}
