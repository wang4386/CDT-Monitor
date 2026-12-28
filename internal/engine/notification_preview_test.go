package engine

import (
	"testing"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func TestApplyNotificationPreviewKeepsStoredSecrets(t *testing.T) {
	stored := domain.Config{Notifications: domain.NotificationConfig{
		Email:    domain.EmailConfig{Password: "stored-email-password", Host: "old.smtp.example"},
		Telegram: domain.TelegramConfig{Token: "stored-bot-token", ProxyPass: "stored-proxy-password", ChatID: "old"},
		Webhook:  domain.WebhookConfig{URL: "https://old.example", Headers: "{\"X-Test\":\"stored\"}", Secret: "stored-signing-secret"},
	}}

	email := applyNotificationPreview(stored, "email", domain.NotificationConfig{
		Email: domain.EmailConfig{Host: "new.smtp.example", To: "new@example.com"},
	})
	if email.Notifications.Email.Host != "new.smtp.example" || email.Notifications.Email.Password != "stored-email-password" {
		t.Fatalf("email preview did not use current form and stored password: %+v", email.Notifications.Email)
	}
	if email.Notifications.Telegram.ChatID != "old" {
		t.Fatal("email preview changed the Telegram configuration")
	}

	telegram := applyNotificationPreview(stored, "telegram", domain.NotificationConfig{
		Telegram: domain.TelegramConfig{ChatID: "new"},
	})
	if telegram.Notifications.Telegram.ChatID != "new" || telegram.Notifications.Telegram.Token != "stored-bot-token" || telegram.Notifications.Telegram.ProxyPass != "stored-proxy-password" {
		t.Fatalf("telegram preview did not preserve stored credentials: %+v", telegram.Notifications.Telegram)
	}

	webhook := applyNotificationPreview(stored, "webhook", domain.NotificationConfig{
		Webhook: domain.WebhookConfig{URL: "https://new.example", Method: "POST", Type: "JSON"},
	})
	if webhook.Notifications.Webhook.URL != "https://new.example" || webhook.Notifications.Webhook.Headers != "{\"X-Test\":\"stored\"}" || webhook.Notifications.Webhook.Secret != "stored-signing-secret" {
		t.Fatalf("webhook preview did not preserve stored credentials: %+v", webhook.Notifications.Webhook)
	}
	if stored.Notifications.Webhook.URL != "https://old.example" {
		t.Fatal("preview modified the original saved configuration")
	}
}

func TestApplyNotificationPreviewPrefersNewCredentials(t *testing.T) {
	stored := domain.Config{Notifications: domain.NotificationConfig{
		Email:    domain.EmailConfig{Password: "old"},
		Telegram: domain.TelegramConfig{Token: "old", ProxyPass: "old"},
		Webhook:  domain.WebhookConfig{Headers: "old", Secret: "old"},
	}}
	email := applyNotificationPreview(stored, "email", domain.NotificationConfig{
		Email: domain.EmailConfig{Password: "new"},
	})
	telegram := applyNotificationPreview(stored, "telegram", domain.NotificationConfig{
		Telegram: domain.TelegramConfig{Token: "new", ProxyPass: "new"},
	})
	webhook := applyNotificationPreview(stored, "webhook", domain.NotificationConfig{
		Webhook: domain.WebhookConfig{Headers: "new", Secret: "new"},
	})
	if email.Notifications.Email.Password != "new" || telegram.Notifications.Telegram.Token != "new" || telegram.Notifications.Telegram.ProxyPass != "new" || webhook.Notifications.Webhook.Headers != "new" || webhook.Notifications.Webhook.Secret != "new" {
		t.Fatal("preview did not prefer user-entered credentials")
	}
}

func TestDailyReportNotificationPreviewUsesAllCurrentChannels(t *testing.T) {
	saved := domain.Config{Notifications: domain.NotificationConfig{
		Email:    domain.EmailConfig{Host: "old.mail.example", Password: "old-mail-pass", Enabled: true},
		Telegram: domain.TelegramConfig{ChatID: "old-chat", Token: "saved-bot-token", Enabled: true},
		Webhook:  domain.WebhookConfig{URL: "https://old.example", Headers: `{"X-Saved":"value"}`, Secret: "saved-secret", Enabled: true},
	}}
	draft := domain.NotificationConfig{
		Email:    domain.EmailConfig{Host: "new.mail.example", Enabled: true},
		Telegram: domain.TelegramConfig{ChatID: "new-chat", Enabled: true},
		Webhook:  domain.WebhookConfig{URL: "https://new.example", Enabled: true},
	}
	for _, channel := range []string{"email", "telegram", "webhook"} {
		saved = applyNotificationPreview(saved, channel, draft)
	}
	if saved.Notifications.Email.Host != "new.mail.example" || saved.Notifications.Email.Password != "old-mail-pass" {
		t.Fatal("email current settings / saved password were not combined")
	}
	if saved.Notifications.Telegram.ChatID != "new-chat" || saved.Notifications.Telegram.Token != "saved-bot-token" {
		t.Fatal("telegram current settings / saved token were not combined")
	}
	if saved.Notifications.Webhook.URL != "https://new.example" || saved.Notifications.Webhook.Headers != `{"X-Saved":"value"}` || saved.Notifications.Webhook.Secret != "saved-secret" {
		t.Fatal("webhook current settings / saved secrets were not combined")
	}
}

func TestWxPusherPreview(t *testing.T) {
	var saved domain.Config
	saved.Notifications.WxPusher = domain.WxPusherConfig{
		Mode:     domain.WxPusherModeSPT,
		SPT:      "SPT_saved-demo",
		AppToken: "AT_saved-demo",
		UIDs:     "UID_saved",
	}
	draft := domain.NotificationConfig{WxPusher: domain.WxPusherConfig{Enabled: true, Mode: domain.WxPusherModeSPT}}
	p := applyNotificationPreview(saved, "wxpusher", draft)
	if !p.Notifications.WxPusher.Enabled || p.Notifications.WxPusher.SPT != "SPT_saved-demo" || p.Notifications.WxPusher.AppToken != "AT_saved-demo" {
		t.Fatal("missing stored WxPusher credentials")
	}
	draft.WxPusher = domain.WxPusherConfig{Enabled: true, Mode: domain.WxPusherModeApp, UIDs: "UID_new"}
	p = applyNotificationPreview(saved, "wxpusher", draft)
	if p.Notifications.WxPusher.Mode != domain.WxPusherModeApp || p.Notifications.WxPusher.AppToken != "AT_saved-demo" || p.Notifications.WxPusher.SPT != "SPT_saved-demo" || p.Notifications.WxPusher.UIDs != "UID_new" {
		t.Fatalf("unexpected app mode preview: %+v", p.Notifications.WxPusher)
	}
	draft.WxPusher.SPT = "SPT_new-demo"
	draft.WxPusher.AppToken = "AT_new-demo"
	p = applyNotificationPreview(saved, "wxpusher", draft)
	if p.Notifications.WxPusher.SPT != "SPT_new-demo" || p.Notifications.WxPusher.AppToken != "AT_new-demo" ||
		saved.Notifications.WxPusher.SPT != "SPT_saved-demo" || saved.Notifications.WxPusher.AppToken != "AT_saved-demo" {
		t.Fatal("preview must use draft without changing saved credentials")
	}
}

func TestGotifyPreview(t *testing.T) {
	p := 7
	var saved domain.Config
	saved.Notifications.Gotify = domain.GotifyConfig{Enabled: true, ServerURL: "http://127.0.0.1:8080", Token: "gotify-saved-token"}
	draft := domain.NotificationConfig{Gotify: domain.GotifyConfig{Enabled: true, ServerURL: "http://192.168.1.2:8080", Priority: &p}}
	merged := applyNotificationPreview(saved, "gotify", draft)
	if !merged.Notifications.Gotify.Enabled || merged.Notifications.Gotify.ServerURL != "http://192.168.1.2:8080" ||
		merged.Notifications.Gotify.Token != "gotify-saved-token" || merged.Notifications.Gotify.Priority == nil || *merged.Notifications.Gotify.Priority != 7 {
		t.Fatalf("unexpected merged Gotify preview: %+v", merged.Notifications.Gotify)
	}
	draft.Gotify.Token = "gotify-new-token"
	merged = applyNotificationPreview(saved, "gotify", draft)
	if merged.Notifications.Gotify.Token != "gotify-new-token" || saved.Notifications.Gotify.Token != "gotify-saved-token" {
		t.Fatal("preview must prefer draft token without mutating saved config")
	}
}

func TestBarkDingTalkWeComPreview(t *testing.T) {
	var saved domain.Config
	saved.Notifications.Bark = domain.BarkConfig{Enabled: true, ServerURL: "http://127.0.0.1:8080", DeviceKey: "bark-saved-key", Group: "old"}
	saved.Notifications.DingTalk = domain.DingTalkConfig{Enabled: true, AccessToken: "dt-saved-token", Secret: "dt-saved-secret"}
	saved.Notifications.WeCom = domain.WeComConfig{Enabled: true, Key: "wc-saved-key"}

	draft := domain.NotificationConfig{
		Bark:     domain.BarkConfig{Enabled: true, ServerURL: "http://192.168.1.3:8080", Group: "new", Level: "passive"},
		DingTalk: domain.DingTalkConfig{Enabled: true},
		WeCom:    domain.WeComConfig{Enabled: true},
	}
	merged := saved
	for _, ch := range []string{"bark", "dingtalk", "wecom"} {
		merged = applyNotificationPreview(merged, ch, draft)
	}
	if merged.Notifications.Bark.DeviceKey != "bark-saved-key" || merged.Notifications.Bark.ServerURL != "http://192.168.1.3:8080" ||
		merged.Notifications.Bark.Group != "new" || merged.Notifications.Bark.Level != "passive" {
		t.Fatalf("unexpected Bark preview: %+v", merged.Notifications.Bark)
	}
	if merged.Notifications.DingTalk.AccessToken != "dt-saved-token" || merged.Notifications.DingTalk.Secret != "dt-saved-secret" {
		t.Fatalf("unexpected DingTalk preview: %+v", merged.Notifications.DingTalk)
	}
	if merged.Notifications.WeCom.Key != "wc-saved-key" {
		t.Fatalf("unexpected WeCom preview: %+v", merged.Notifications.WeCom)
	}

	draft.Bark.DeviceKey = "bark-new-key"
	draft.DingTalk.AccessToken = "dt-new-token"
	draft.DingTalk.Secret = "dt-new-secret"
	draft.WeCom.Key = "wc-new-key"
	merged = saved
	for _, ch := range []string{"bark", "dingtalk", "wecom"} {
		merged = applyNotificationPreview(merged, ch, draft)
	}
	if merged.Notifications.Bark.DeviceKey != "bark-new-key" || saved.Notifications.Bark.DeviceKey != "bark-saved-key" ||
		merged.Notifications.DingTalk.AccessToken != "dt-new-token" || saved.Notifications.DingTalk.AccessToken != "dt-saved-token" ||
		merged.Notifications.DingTalk.Secret != "dt-new-secret" || saved.Notifications.DingTalk.Secret != "dt-saved-secret" ||
		merged.Notifications.WeCom.Key != "wc-new-key" || saved.Notifications.WeCom.Key != "wc-saved-key" {
		t.Fatal("preview must prefer draft credentials without mutating saved config")
	}
}
