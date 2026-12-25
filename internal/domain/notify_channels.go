package domain

import (
	"slices"
	"strings"
)

// NotificationChannelSpec is a static, zero-reflection descriptor for a
// notification channel. Function fields may be nil; callers must nil-check.
type NotificationChannelSpec struct {
	ID            string
	SensitiveKeys []string
	ApplyDefaults func(*NotificationConfig)
	Scrub         func(*NotificationConfig)
	MergePreview  func(current *NotificationConfig, preview NotificationConfig)
	Ready         func(NotificationConfig) bool
	Validate      func(NotificationConfig) error
}

var notificationChannelSpecs = []NotificationChannelSpec{
	{
		ID:            "email",
		SensitiveKeys: []string{"notify_password"},
		ApplyDefaults: func(n *NotificationConfig) {
			if n.Email.Port == 0 {
				n.Email.Port = 465
			}
			if n.Email.Security == "" {
				n.Email.Security = "ssl"
			}
		},
		Scrub: func(n *NotificationConfig) {
			n.Email.Password = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if preview.Email.Password == "" {
				preview.Email.Password = current.Email.Password
			}
			current.Email = preview.Email
		},
		Ready: func(n NotificationConfig) bool {
			e := n.Email
			return e.Enabled &&
				strings.TrimSpace(e.Host) != "" &&
				e.Port > 0 &&
				strings.TrimSpace(e.Username) != "" &&
				strings.TrimSpace(e.To) != ""
		},
	},
	{
		ID:            "telegram",
		SensitiveKeys: []string{"notify_tg_token", "notify_tg_proxy_pass"},
		ApplyDefaults: func(n *NotificationConfig) {
			if n.Telegram.ProxyType == "" {
				n.Telegram.ProxyType = "none"
			}
		},
		Scrub: func(n *NotificationConfig) {
			n.Telegram.Token = ""
			n.Telegram.ProxyPass = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if preview.Telegram.Token == "" {
				preview.Telegram.Token = current.Telegram.Token
			}
			if preview.Telegram.ProxyPass == "" {
				preview.Telegram.ProxyPass = current.Telegram.ProxyPass
			}
			current.Telegram = preview.Telegram
		},
		Ready: func(n NotificationConfig) bool {
			return n.Telegram.Enabled && n.Telegram.Token != "" && n.Telegram.ChatID != ""
		},
	},
	{
		ID:            "webhook",
		SensitiveKeys: []string{"notify_wh_headers", "notify_wh_secret"},
		ApplyDefaults: func(n *NotificationConfig) {
			if n.Webhook.Method == "" {
				n.Webhook.Method = "GET"
			}
			if n.Webhook.Type == "" {
				n.Webhook.Type = "JSON"
			}
			if n.Webhook.Provider == "" {
				n.Webhook.Provider = "generic"
			}
		},
		Scrub: func(n *NotificationConfig) {
			n.Webhook.Headers = ""
			n.Webhook.Secret = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if preview.Webhook.Headers == "" {
				preview.Webhook.Headers = current.Webhook.Headers
			}
			if preview.Webhook.Secret == "" {
				preview.Webhook.Secret = current.Webhook.Secret
			}
			current.Webhook = preview.Webhook
		},
		Ready: func(n NotificationConfig) bool {
			return n.Webhook.Enabled && n.Webhook.URL != ""
		},
	},
	{
		ID:            "wxpusher",
		SensitiveKeys: []string{"notify_wxpusher_spt", "notify_wxpusher_app_token"},
		ApplyDefaults: func(n *NotificationConfig) {
			if strings.TrimSpace(n.WxPusher.Mode) == "" {
				n.WxPusher.Mode = WxPusherModeSPT
			}
		},
		Scrub: func(n *NotificationConfig) {
			n.WxPusher.SPT = ""
			n.WxPusher.AppToken = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if strings.TrimSpace(preview.WxPusher.SPT) == "" {
				preview.WxPusher.SPT = current.WxPusher.SPT
			}
			if strings.TrimSpace(preview.WxPusher.AppToken) == "" {
				preview.WxPusher.AppToken = current.WxPusher.AppToken
			}
			current.WxPusher = preview.WxPusher
		},
		Ready: func(n NotificationConfig) bool {
			w := n.WxPusher
			if !w.Enabled {
				return false
			}
			switch w.EffectiveMode() {
			case WxPusherModeSPT:
				return w.ValidSPT()
			case WxPusherModeApp:
				return strings.TrimSpace(w.AppToken) != "" && len(w.ParseUIDs()) > 0 && w.ValidUIDs()
			default:
				return false
			}
		},
		Validate: func(n NotificationConfig) error {
			return n.WxPusher.ValidateFormat()
		},
	},
	{
		ID:            "gotify",
		SensitiveKeys: []string{"notify_gotify_token"},
		Scrub: func(n *NotificationConfig) {
			n.Gotify.Token = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if preview.Gotify.Token == "" {
				preview.Gotify.Token = current.Gotify.Token
			}
			current.Gotify = preview.Gotify
		},
		Ready: func(n NotificationConfig) bool {
			g := n.Gotify
			return g.Enabled &&
				g.ValidServerURL() &&
				strings.TrimSpace(g.Token) != "" &&
				g.ValidPriority()
		},
		Validate: func(n NotificationConfig) error {
			return n.Gotify.ValidateFormat()
		},
	},
	{
		ID:            "bark",
		SensitiveKeys: []string{"notify_bark_device_key"},
		ApplyDefaults: func(n *NotificationConfig) {
			if strings.TrimSpace(n.Bark.ServerURL) == "" {
				n.Bark.ServerURL = DefaultBarkServerURL
			}
			if strings.TrimSpace(n.Bark.Group) == "" {
				n.Bark.Group = DefaultBarkGroup
			}
		},
		Scrub: func(n *NotificationConfig) {
			n.Bark.DeviceKey = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if preview.Bark.DeviceKey == "" {
				preview.Bark.DeviceKey = current.Bark.DeviceKey
			}
			current.Bark = preview.Bark
		},
		Ready: func(n NotificationConfig) bool {
			b := n.Bark
			return b.Enabled &&
				b.ValidServerURL() &&
				strings.TrimSpace(b.DeviceKey) != "" &&
				b.ValidLevel()
		},
		Validate: func(n NotificationConfig) error {
			return n.Bark.ValidateFormat()
		},
	},
	{
		ID:            "dingtalk",
		SensitiveKeys: []string{"notify_dingtalk_access_token", "notify_dingtalk_secret"},
		Scrub: func(n *NotificationConfig) {
			n.DingTalk.AccessToken = ""
			n.DingTalk.Secret = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if preview.DingTalk.AccessToken == "" {
				preview.DingTalk.AccessToken = current.DingTalk.AccessToken
			}
			if preview.DingTalk.Secret == "" {
				preview.DingTalk.Secret = current.DingTalk.Secret
			}
			current.DingTalk = preview.DingTalk
		},
		Ready: func(n NotificationConfig) bool {
			return n.DingTalk.Enabled && strings.TrimSpace(n.DingTalk.AccessToken) != ""
		},
	},
	{
		ID:            "wecom",
		SensitiveKeys: []string{"notify_wecom_key"},
		Scrub: func(n *NotificationConfig) {
			n.WeCom.Key = ""
		},
		MergePreview: func(current *NotificationConfig, preview NotificationConfig) {
			if preview.WeCom.Key == "" {
				preview.WeCom.Key = current.WeCom.Key
			}
			current.WeCom = preview.WeCom
		},
		Ready: func(n NotificationConfig) bool {
			return n.WeCom.Enabled && strings.TrimSpace(n.WeCom.Key) != ""
		},
	},
}

// NotificationChannelSpecs returns a copy of the registered notification channel
// descriptors in canonical order.
func NotificationChannelSpecs() []NotificationChannelSpec {
	out := make([]NotificationChannelSpec, len(notificationChannelSpecs))
	for i, spec := range notificationChannelSpecs {
		spec.SensitiveKeys = slices.Clone(spec.SensitiveKeys)
		out[i] = spec
	}
	return out
}

// IsNotificationChannel reports whether id matches a registered notification channel.
func IsNotificationChannel(id string) bool {
	for _, spec := range notificationChannelSpecs {
		if spec.ID == id {
			return true
		}
	}
	return false
}
