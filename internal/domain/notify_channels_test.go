package domain

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestNotificationChannelSpecsContract(t *testing.T) {
	specs := NotificationChannelSpecs()
	wantIDs := []string{"email", "telegram", "webhook", "wxpusher", "gotify", "bark", "dingtalk", "wecom"}
	gotIDs := make([]string, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	seenKeys := make(map[string]bool)

	for _, spec := range specs {
		if spec.ID == "" {
			t.Fatal("notification channel spec has empty ID")
		}
		if seen[spec.ID] {
			t.Fatalf("duplicate notification channel ID %q", spec.ID)
		}
		seen[spec.ID] = true
		gotIDs = append(gotIDs, spec.ID)
		if !IsNotificationChannel(spec.ID) {
			t.Fatalf("IsNotificationChannel(%q) = false, want true", spec.ID)
		}
		if spec.Scrub == nil {
			t.Fatalf("channel %q missing Scrub", spec.ID)
		}
		if spec.MergePreview == nil {
			t.Fatalf("channel %q missing MergePreview", spec.ID)
		}
		if spec.Ready == nil {
			t.Fatalf("channel %q missing Ready", spec.ID)
		}
		for _, key := range spec.SensitiveKeys {
			if key == "" || !strings.HasPrefix(key, "notify_") {
				t.Fatalf("channel %q has invalid sensitive key %q", spec.ID, key)
			}
			if seenKeys[key] {
				t.Fatalf("duplicate sensitive key %q across channel specs", key)
			}
			seenKeys[key] = true
		}
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("channel IDs = %v, want %v", gotIDs, wantIDs)
	}
	for _, unknown := range []string{"", "unknown"} {
		if IsNotificationChannel(unknown) {
			t.Fatalf("IsNotificationChannel(%q) = true, want false", unknown)
		}
	}

	// Returned slices must be isolated copies.
	specs[0].ID = "mutated"
	if len(specs[0].SensitiveKeys) > 0 {
		specs[0].SensitiveKeys[0] = "mutated_key"
	}
	fresh := NotificationChannelSpecs()
	if fresh[0].ID != "email" || fresh[0].SensitiveKeys[0] != "notify_password" {
		t.Fatalf("NotificationChannelSpecs returned mutable backing state: %+v", fresh[0])
	}
}

func TestNotificationChannelScrubAndSensitiveKeysContract(t *testing.T) {
	priority := 6
	cfg := NotificationConfig{
		Email: EmailConfig{
			Enabled: true, To: "ops@example.com", Host: "smtp.example.com", Port: 465,
			Username: "bot@example.com", Password: "CANARY_EMAIL_PASSWORD", PasswordConfigured: true, Security: "ssl",
		},
		Telegram: TelegramConfig{
			Enabled: true, Token: "CANARY_TG_TOKEN", TokenConfigured: true, ChatID: "12345",
			ProxyType: "socks5", ProxyPass: "CANARY_TG_PROXY_PASS", ProxyConfigured: true,
		},
		Webhook: WebhookConfig{
			Enabled: true, URL: "https://hooks.example.com/notify", Method: "POST", Type: "JSON",
			Headers: `{"Authorization":"Bearer CANARY_WH_HEADERS"}`, Provider: "dingtalk",
			Secret: "CANARY_WH_SECRET", SecretConfigured: true,
		},
		WxPusher: WxPusherConfig{
			Enabled: true, Mode: WxPusherModeApp, SPT: "SPT_CANARY_WXPUSHER", SPTConfigured: true,
			AppToken: "AT_CANARY_WXPUSHER", AppTokenConfigured: true, UIDs: "UID_canary_1\nUID_canary_2",
		},
		Gotify: GotifyConfig{
			Enabled: true, ServerURL: "http://192.168.1.20:8080", Token: "CANARY_GOTIFY_TOKEN",
			TokenConfigured: true, Priority: &priority,
		},
		Bark: BarkConfig{
			Enabled: true, ServerURL: "https://bark.example.com", DeviceKey: "CANARY_BARK_KEY",
			DeviceKeyConfigured: true, Group: "ops", Sound: "bell", Level: "timeSensitive",
		},
		DingTalk: DingTalkConfig{
			Enabled: true, AccessToken: "CANARY_DT_TOKEN", AccessTokenConfigured: true,
			Secret: "CANARY_DT_SECRET", SecretConfigured: true,
		},
		WeCom: WeComConfig{
			Enabled: true, Key: "CANARY_WECOM_KEY", KeyConfigured: true,
		},
	}
	canaries := []string{
		"CANARY_EMAIL_PASSWORD",
		"CANARY_TG_TOKEN",
		"CANARY_TG_PROXY_PASS",
		"CANARY_WH_HEADERS",
		"CANARY_WH_SECRET",
		"SPT_CANARY_WXPUSHER",
		"AT_CANARY_WXPUSHER",
		"CANARY_GOTIFY_TOKEN",
		"CANARY_BARK_KEY",
		"CANARY_DT_TOKEN",
		"CANARY_DT_SECRET",
		"CANARY_WECOM_KEY",
	}

	// Build a map from json tag (channel ID) to struct value before scrub.
	beforeVal := reflect.ValueOf(cfg)
	beforeType := beforeVal.Type()
	specByID := make(map[string]NotificationChannelSpec)
	for _, spec := range NotificationChannelSpecs() {
		specByID[spec.ID] = spec
	}
	for i := 0; i < beforeType.NumField(); i++ {
		field := beforeType.Field(i)
		id := strings.Split(field.Tag.Get("json"), ",")[0]
		if _, ok := specByID[id]; !ok {
			t.Fatalf("NotificationConfig field %s (json=%q) has no descriptor", field.Name, id)
		}
	}

	for _, spec := range NotificationChannelSpecs() {
		spec.Scrub(&cfg)
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range canaries {
		if strings.Contains(string(raw), canary) {
			t.Fatalf("scrubbed NotificationConfig leaked canary %q: %s", canary, string(raw))
		}
	}

	// Verify every secret-looking field is empty after Scrub and covered by SensitiveKeys.
	afterVal := reflect.ValueOf(cfg)
	for i := 0; i < afterVal.NumField(); i++ {
		field := beforeType.Field(i)
		id := strings.Split(field.Tag.Get("json"), ",")[0]
		spec := specByID[id]
		chVal := afterVal.Field(i)
		chType := chVal.Type()
		secretCount := 0
		for j := 0; j < chType.NumField(); j++ {
			sf := chType.Field(j)
			if sf.Type.Kind() != reflect.String {
				continue
			}
			lower := strings.ToLower(sf.Name)
			_, hasConfiguredFlag := chType.FieldByName(sf.Name + "Configured")
			isSecret := hasConfiguredFlag ||
				strings.Contains(lower, "password") ||
				strings.Contains(lower, "token") ||
				strings.Contains(lower, "secret") ||
				strings.Contains(lower, "pass") ||
				strings.Contains(lower, "header") ||
				strings.Contains(lower, "apikey") ||
				strings.Contains(lower, "credential") ||
				lower == "spt"
			if !isSecret {
				continue
			}
			secretCount++
			if got := chVal.Field(j).String(); got != "" {
				t.Fatalf("channel %q secret field %s was not cleared by Scrub: %q", id, sf.Name, got)
			}
		}
		if secretCount != len(spec.SensitiveKeys) {
			t.Fatalf("channel %q has %d secret fields but %d SensitiveKeys (%v)", id, secretCount, len(spec.SensitiveKeys), spec.SensitiveKeys)
		}
	}

	// Non-secret fields and *_configured flags must be preserved.
	if !cfg.Email.Enabled || !cfg.Email.PasswordConfigured || cfg.Email.Host != "smtp.example.com" ||
		!cfg.Telegram.Enabled || !cfg.Telegram.TokenConfigured || !cfg.Telegram.ProxyConfigured ||
		!cfg.Webhook.Enabled || !cfg.Webhook.SecretConfigured || cfg.Webhook.URL != "https://hooks.example.com/notify" || cfg.Webhook.Provider != "dingtalk" ||
		!cfg.WxPusher.Enabled || cfg.WxPusher.Mode != WxPusherModeApp || !cfg.WxPusher.SPTConfigured || !cfg.WxPusher.AppTokenConfigured || cfg.WxPusher.UIDs != "UID_canary_1\nUID_canary_2" ||
		!cfg.Gotify.Enabled || !cfg.Gotify.TokenConfigured || cfg.Gotify.ServerURL != "http://192.168.1.20:8080" ||
		cfg.Gotify.Priority == nil || *cfg.Gotify.Priority != 6 ||
		!cfg.Bark.Enabled || !cfg.Bark.DeviceKeyConfigured || cfg.Bark.ServerURL != "https://bark.example.com" || cfg.Bark.Group != "ops" || cfg.Bark.Sound != "bell" || cfg.Bark.Level != "timeSensitive" ||
		!cfg.DingTalk.Enabled || !cfg.DingTalk.AccessTokenConfigured || !cfg.DingTalk.SecretConfigured ||
		!cfg.WeCom.Enabled || !cfg.WeCom.KeyConfigured {
		t.Fatalf("Scrub modified non-secret fields: %+v", cfg)
	}
}

func TestNotificationChannelApplyDefaults(t *testing.T) {
	var cfg NotificationConfig
	for _, spec := range NotificationChannelSpecs() {
		if spec.ApplyDefaults != nil {
			spec.ApplyDefaults(&cfg)
		}
	}
	if cfg.Email.Port != 465 || cfg.Email.Security != "ssl" {
		t.Fatalf("unexpected email defaults: %+v", cfg.Email)
	}
	if cfg.Telegram.ProxyType != "none" {
		t.Fatalf("unexpected telegram defaults: %+v", cfg.Telegram)
	}
	if cfg.Webhook.Method != "GET" || cfg.Webhook.Type != "JSON" || cfg.Webhook.Provider != "generic" {
		t.Fatalf("unexpected webhook defaults: %+v", cfg.Webhook)
	}
	if cfg.WxPusher.Mode != WxPusherModeSPT {
		t.Fatalf("unexpected wxpusher defaults: %+v", cfg.WxPusher)
	}
	if cfg.Gotify.Priority != nil {
		t.Fatalf("gotify default priority should be nil, got %d", *cfg.Gotify.Priority)
	}
	if cfg.Bark.ServerURL != DefaultBarkServerURL || cfg.Bark.Group != DefaultBarkGroup {
		t.Fatalf("unexpected bark defaults: %+v", cfg.Bark)
	}
}

func TestBarkConfigValidationAndReady(t *testing.T) {
	for _, validURL := range []string{
		"",
		"   ",
		"https://api.day.app",
		"http://127.0.0.1:8080",
		"http://192.168.1.10:8080/bark/",
		"http://[::1]:8080",
	} {
		b := BarkConfig{ServerURL: validURL}
		if !b.ValidServerURL() {
			t.Fatalf("ValidServerURL(%q) = false, want true", validURL)
		}
		if err := b.ValidateFormat(); err != nil {
			t.Fatalf("ValidateFormat(%q) unexpected error: %v", validURL, err)
		}
	}
	for _, badURL := range []string{
		"ftp://bark.example.com",
		"javascript:alert(1)",
		"http://",
		"http://bark.example.com:65536",
		"http://bark.example.com?key=secret-bark-key",
		"http://bark.example.com#frag",
		"http://bark.example.com/bad path",
	} {
		b := BarkConfig{ServerURL: badURL, DeviceKey: "secret-bark-key"}
		if b.ValidServerURL() {
			t.Fatalf("ValidServerURL(%q) = true, want false", badURL)
		}
		err := b.ValidateFormat()
		if err == nil {
			t.Fatalf("ValidateFormat(%q) = nil, want error", badURL)
		}
		if strings.Contains(err.Error(), badURL) || strings.Contains(err.Error(), "secret-bark-key") {
			t.Fatalf("ValidateFormat leaked raw URL or key: %q", err.Error())
		}
	}
	for _, level := range []string{"", "   ", "active", "timeSensitive", "passive"} {
		if err := (BarkConfig{Level: level}).ValidateFormat(); err != nil {
			t.Fatalf("valid level %q rejected: %v", level, err)
		}
	}
	for _, badLevel := range []string{"critical", "ACTIVE", "timesensitive"} {
		err := (BarkConfig{Level: badLevel}).ValidateFormat()
		if err == nil {
			t.Fatalf("invalid level %q accepted", badLevel)
		}
		if strings.Contains(err.Error(), badLevel) {
			t.Fatalf("ValidateFormat leaked raw level: %q", err.Error())
		}
	}
	if err := (BarkConfig{Enabled: true}).ValidateFormat(); err != nil {
		t.Fatalf("enabled Bark missing device key should be allowed on save: %v", err)
	}

	specMap := make(map[string]NotificationChannelSpec)
	for _, spec := range NotificationChannelSpecs() {
		specMap[spec.ID] = spec
	}
	barkSpec := specMap["bark"]
	if barkSpec.Ready(NotificationConfig{Bark: BarkConfig{Enabled: true}}) {
		t.Fatal("missing device key must not be ready")
	}
	if barkSpec.Ready(NotificationConfig{Bark: BarkConfig{Enabled: false, DeviceKey: "dev-key"}}) {
		t.Fatal("disabled Bark must not be ready")
	}
	if barkSpec.Ready(NotificationConfig{Bark: BarkConfig{Enabled: true, DeviceKey: "dev-key", ServerURL: "ftp://bad"}}) {
		t.Fatal("invalid Bark URL must not be ready")
	}
	if barkSpec.Ready(NotificationConfig{Bark: BarkConfig{Enabled: true, DeviceKey: "dev-key", Level: "critical"}}) {
		t.Fatal("invalid Bark level must not be ready")
	}
	if !barkSpec.Ready(NotificationConfig{Bark: BarkConfig{Enabled: true, DeviceKey: "dev-key", Level: "timeSensitive"}}) {
		t.Fatal("valid Bark config with default ServerURL must be ready")
	}
}

func TestDingTalkAndWeComReady(t *testing.T) {
	specMap := make(map[string]NotificationChannelSpec)
	for _, spec := range NotificationChannelSpecs() {
		specMap[spec.ID] = spec
	}
	dt := specMap["dingtalk"]
	if dt.Ready(NotificationConfig{DingTalk: DingTalkConfig{Enabled: true, AccessToken: "   "}}) {
		t.Fatal("blank DingTalk access_token must not be ready")
	}
	if dt.Ready(NotificationConfig{DingTalk: DingTalkConfig{Enabled: false, AccessToken: "tok"}}) {
		t.Fatal("disabled DingTalk must not be ready")
	}
	if !dt.Ready(NotificationConfig{DingTalk: DingTalkConfig{Enabled: true, AccessToken: "tok"}}) {
		t.Fatal("DingTalk without optional secret must be ready")
	}

	wc := specMap["wecom"]
	if wc.Ready(NotificationConfig{WeCom: WeComConfig{Enabled: true, Key: "   "}}) {
		t.Fatal("blank WeCom key must not be ready")
	}
	if wc.Ready(NotificationConfig{WeCom: WeComConfig{Enabled: false, Key: "k"}}) {
		t.Fatal("disabled WeCom must not be ready")
	}
	if !wc.Ready(NotificationConfig{WeCom: WeComConfig{Enabled: true, Key: "k"}}) {
		t.Fatal("valid WeCom config must be ready")
	}
}

func TestGotifyConfigValidationAndReady(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	for _, validURL := range []string{
		"http://127.0.0.1:8080",
		"http://192.168.1.10:8080/",
		"http://10.0.0.2/gotify",
		"http://[::1]:8080/sub/",
		"https://gotify.example.com",
		"HTTP://gotify:80",
		"  https://gotify.example.com/push  ",
	} {
		g := GotifyConfig{ServerURL: validURL}
		if !g.ValidServerURL() {
			t.Fatalf("ValidServerURL(%q) = false, want true", validURL)
		}
		if err := g.ValidateFormat(); err != nil {
			t.Fatalf("ValidateFormat(%q) unexpected error: %v", validURL, err)
		}
	}
	for _, badURL := range []string{
		"ftp://gotify.example.com",
		"javascript:alert(1)",
		"http:gotify.example.com",
		"http://",
		"https://:8080",
		"http://gotify.example.com:0",
		"http://gotify.example.com:65536",
		"http://gotify.example.com:abc",
		"http://gotify.example.com?token=secret-token",
		"http://gotify.example.com#frag",
		"http://gotify.example.com/my path",
	} {
		g := GotifyConfig{ServerURL: badURL, Token: "secret-token"}
		if g.ValidServerURL() {
			t.Fatalf("ValidServerURL(%q) = true, want false", badURL)
		}
		err := g.ValidateFormat()
		if err == nil {
			t.Fatalf("ValidateFormat(%q) = nil, want error", badURL)
		}
		if strings.Contains(err.Error(), badURL) || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("ValidateFormat leaked raw URL or token: %q", err.Error())
		}
	}

	// Enabled with missing required fields is allowed at save time (format check only).
	if err := (GotifyConfig{Enabled: true}).ValidateFormat(); err != nil {
		t.Fatalf("missing ServerURL/Token should be allowed on save: %v", err)
	}
	for _, p := range []*int{nil, intPtr(0), intPtr(5), intPtr(10)} {
		if err := (GotifyConfig{Priority: p}).ValidateFormat(); err != nil {
			t.Fatalf("valid priority rejected: %v", err)
		}
	}
	for _, p := range []*int{intPtr(-1), intPtr(11)} {
		if err := (GotifyConfig{Priority: p}).ValidateFormat(); err == nil {
			t.Fatalf("invalid priority %d accepted", *p)
		}
	}

	specMap := make(map[string]NotificationChannelSpec)
	for _, spec := range NotificationChannelSpecs() {
		specMap[spec.ID] = spec
	}
	gotifySpec := specMap["gotify"]
	if gotifySpec.Ready(NotificationConfig{Gotify: GotifyConfig{Enabled: true, ServerURL: "http://127.0.0.1:8080"}}) {
		t.Fatal("missing token must not be ready")
	}
	if gotifySpec.Ready(NotificationConfig{Gotify: GotifyConfig{Enabled: true, Token: "app-token"}}) {
		t.Fatal("missing server URL must not be ready")
	}
	if gotifySpec.Ready(NotificationConfig{Gotify: GotifyConfig{Enabled: false, ServerURL: "http://127.0.0.1:8080", Token: "app-token"}}) {
		t.Fatal("disabled channel must not be ready")
	}
	if gotifySpec.Ready(NotificationConfig{Gotify: GotifyConfig{Enabled: true, ServerURL: "http://127.0.0.1:8080", Token: "app-token", Priority: intPtr(11)}}) {
		t.Fatal("out-of-range priority must not be ready")
	}
	if !gotifySpec.Ready(NotificationConfig{Gotify: GotifyConfig{Enabled: true, ServerURL: "http://127.0.0.1:8080", Token: "app-token", Priority: intPtr(0)}}) {
		t.Fatal("valid Gotify config with priority 0 must be ready")
	}
}

func TestEmailReadyAlignsWithSendEmail(t *testing.T) {
	var ready func(NotificationConfig) bool
	for _, spec := range NotificationChannelSpecs() {
		if spec.ID == "email" {
			ready = spec.Ready
			break
		}
	}
	base := EmailConfig{Enabled: true, Host: "smtp.example.com", Port: 25, Username: "sender@example.com", To: "ops@example.com"}
	if !ready(NotificationConfig{Email: base}) {
		t.Fatal("SMTP config without password should still be ready")
	}
	for name, mutate := range map[string]func(*EmailConfig){
		"disabled":         func(c *EmailConfig) { c.Enabled = false },
		"missing host":     func(c *EmailConfig) { c.Host = "  " },
		"zero port":        func(c *EmailConfig) { c.Port = 0 },
		"missing username": func(c *EmailConfig) { c.Username = "" },
		"missing to":       func(c *EmailConfig) { c.To = "" },
	} {
		cfg := base
		mutate(&cfg)
		if ready(NotificationConfig{Email: cfg}) {
			t.Fatalf("email case %q should not be ready", name)
		}
	}
}

func TestNotificationChannelMergePreview(t *testing.T) {
	p0 := 3
	p1 := 8
	saved := NotificationConfig{
		Email:    EmailConfig{Host: "old.smtp", Password: "old-email-password"},
		Telegram: TelegramConfig{ChatID: "old-chat", Token: "old-tg-token", ProxyPass: "old-proxy-pass"},
		Webhook:  WebhookConfig{URL: "https://old.hook", Headers: "old-headers", Secret: "old-secret"},
		WxPusher: WxPusherConfig{Mode: WxPusherModeSPT, SPT: "SPT_old-token", AppToken: "AT_old-token", UIDs: "UID_old"},
		Gotify:   GotifyConfig{ServerURL: "http://old.gotify", Token: "old-gotify-token", Priority: &p0},
		Bark:     BarkConfig{ServerURL: "http://old.bark", DeviceKey: "old-bark-key", Group: "old-group"},
		DingTalk: DingTalkConfig{AccessToken: "old-dt-token", Secret: "old-dt-secret"},
		WeCom:    WeComConfig{Key: "old-wecom-key"},
	}
	draft := NotificationConfig{
		Email:    EmailConfig{Host: "new.smtp"},
		Telegram: TelegramConfig{ChatID: "new-chat"},
		Webhook:  WebhookConfig{URL: "https://new.hook"},
		WxPusher: WxPusherConfig{Enabled: true, Mode: WxPusherModeApp, UIDs: "UID_new"},
		Gotify:   GotifyConfig{Enabled: true, ServerURL: "http://new.gotify", Priority: &p1},
		Bark:     BarkConfig{Enabled: true, ServerURL: "http://new.bark", Group: "new-group", Sound: "bell", Level: "passive"},
		DingTalk: DingTalkConfig{Enabled: true},
		WeCom:    WeComConfig{Enabled: true},
	}
	merged := saved
	for _, spec := range NotificationChannelSpecs() {
		spec.MergePreview(&merged, draft)
	}
	if merged.Email.Host != "new.smtp" || merged.Email.Password != "old-email-password" ||
		merged.Telegram.ChatID != "new-chat" || merged.Telegram.Token != "old-tg-token" || merged.Telegram.ProxyPass != "old-proxy-pass" ||
		merged.Webhook.URL != "https://new.hook" || merged.Webhook.Headers != "old-headers" || merged.Webhook.Secret != "old-secret" ||
		!merged.WxPusher.Enabled || merged.WxPusher.Mode != WxPusherModeApp || merged.WxPusher.SPT != "SPT_old-token" || merged.WxPusher.AppToken != "AT_old-token" || merged.WxPusher.UIDs != "UID_new" ||
		!merged.Gotify.Enabled || merged.Gotify.ServerURL != "http://new.gotify" || merged.Gotify.Token != "old-gotify-token" ||
		merged.Gotify.Priority == nil || *merged.Gotify.Priority != 8 ||
		!merged.Bark.Enabled || merged.Bark.ServerURL != "http://new.bark" || merged.Bark.DeviceKey != "old-bark-key" ||
		merged.Bark.Group != "new-group" || merged.Bark.Sound != "bell" || merged.Bark.Level != "passive" ||
		!merged.DingTalk.Enabled || merged.DingTalk.AccessToken != "old-dt-token" || merged.DingTalk.Secret != "old-dt-secret" ||
		!merged.WeCom.Enabled || merged.WeCom.Key != "old-wecom-key" {
		t.Fatalf("merged preview unexpected: %+v", merged)
	}
	if saved.Gotify.ServerURL != "http://old.gotify" || draft.Gotify.Token != "" ||
		saved.Bark.ServerURL != "http://old.bark" || draft.Bark.DeviceKey != "" ||
		draft.WxPusher.SPT != "" || draft.WxPusher.AppToken != "" ||
		draft.DingTalk.AccessToken != "" || draft.WeCom.Key != "" {
		t.Fatal("MergePreview mutated caller inputs")
	}
}

func TestWxPusherConfigValidationAndReady(t *testing.T) {
	specMap := make(map[string]NotificationChannelSpec)
	for _, spec := range NotificationChannelSpecs() {
		specMap[spec.ID] = spec
	}
	wxSpec := specMap["wxpusher"]

	// Legacy empty mode defaults to spt.
	if got := (WxPusherConfig{}).EffectiveMode(); got != WxPusherModeSPT {
		t.Fatalf("EffectiveMode() = %q, want %q", got, WxPusherModeSPT)
	}
	if !wxSpec.Ready(NotificationConfig{WxPusher: WxPusherConfig{Enabled: true, SPT: "SPT_valid-token"}}) {
		t.Fatal("legacy empty mode with valid SPT must be ready")
	}
	if wxSpec.Ready(NotificationConfig{WxPusher: WxPusherConfig{Enabled: true, AppToken: "AT_tok", UIDs: "UID_1"}}) {
		t.Fatal("spt mode must not be ready based only on app credentials")
	}

	// App mode only requires app_token and valid UID_ recipients; SPT is ignored.
	if !wxSpec.Ready(NotificationConfig{WxPusher: WxPusherConfig{Enabled: true, Mode: WxPusherModeApp, AppToken: "AT_tok", UIDs: "UID_1\nUID_2, UID_1，UID_3"}}) {
		t.Fatal("valid app mode config must be ready even without SPT")
	}
	for name, cfg := range map[string]WxPusherConfig{
		"disabled":        {Enabled: false, Mode: WxPusherModeApp, AppToken: "AT_tok", UIDs: "UID_1"},
		"missing token":   {Enabled: true, Mode: WxPusherModeApp, AppToken: "  ", UIDs: "UID_1"},
		"missing uids":    {Enabled: true, Mode: WxPusherModeApp, AppToken: "AT_tok", UIDs: " \n , "},
		"invalid uid":     {Enabled: true, Mode: WxPusherModeApp, AppToken: "AT_tok", UIDs: "UID_1\nbad_uid"},
		"invalid mode":    {Enabled: true, Mode: "webhook", SPT: "SPT_valid-token", AppToken: "AT_tok", UIDs: "UID_1"},
		"spt missing spt": {Enabled: true, Mode: WxPusherModeSPT, AppToken: "AT_tok", UIDs: "UID_1"},
	} {
		if wxSpec.Ready(NotificationConfig{WxPusher: cfg}) {
			t.Fatalf("case %q must not be ready", name)
		}
	}

	// ParseUIDs splits on newline/comma/Chinese comma, trims, and deduplicates.
	if got := (WxPusherConfig{UIDs: " UID_a\r\nUID_b, UID_a ，UID_c \n"}).ParseUIDs(); !slices.Equal(got, []string{"UID_a", "UID_b", "UID_c"}) {
		t.Fatalf("ParseUIDs() = %v", got)
	}

	// Enabled missing required fields is allowed on save.
	if err := wxSpec.Validate(NotificationConfig{WxPusher: WxPusherConfig{Enabled: true, Mode: WxPusherModeApp}}); err != nil {
		t.Fatalf("enabled app mode missing required fields should save: %v", err)
	}
	if err := wxSpec.Validate(NotificationConfig{WxPusher: WxPusherConfig{Enabled: true, Mode: WxPusherModeSPT, UIDs: "not-a-uid"}}); err != nil {
		t.Fatalf("invalid uid in spt mode should not block save: %v", err)
	}

	// Invalid mode and malformed UIDs in app mode are rejected without echoing raw values.
	for name, cfg := range map[string]WxPusherConfig{
		"bad mode":        {Mode: "CANARY_MODE"},
		"bare prefix":     {Mode: WxPusherModeApp, UIDs: "UID_"},
		"wrong prefix":    {Mode: WxPusherModeApp, UIDs: "AT_CANARY_UID"},
		"mixed invalid":   {Mode: WxPusherModeApp, UIDs: "UID_ok\nCANARY_BAD_UID"},
		"space separated": {Mode: WxPusherModeApp, UIDs: "UID_one UID_two"},
	} {
		err := wxSpec.Validate(NotificationConfig{WxPusher: cfg})
		if err == nil {
			t.Fatalf("case %q should be rejected", name)
		}
		if strings.Contains(err.Error(), "CANARY") || strings.Contains(err.Error(), "UID_") || strings.Contains(err.Error(), "AT_") {
			t.Fatalf("case %q leaked raw input: %q", name, err.Error())
		}
	}
}
