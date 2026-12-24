package extensions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

// TerminalExtension implements Plan 05: an optional, admin-session-only SSH
// web terminal. All routes live under /api/v1/extensions/terminal and are
// wrapped by a session-only guard injected from httpapi, so API keys can
// never reach them regardless of how API key scopes evolve (Plan 05 §11-2).

const terminalExtensionID = "terminal"

const (
	// terminalWindowTTL is the sliding re-auth window (Plan 06): every
	// successful verification and every established terminal session pushes
	// the expiry this far out, but a window can never outlive
	// terminalWindowMaxAge from its creation — and it is bound to one login
	// session, so it dies with that session at the latest (24h).
	terminalWindowTTL    = 4 * time.Hour
	terminalWindowMaxAge = 24 * time.Hour
	terminalTicketTTL    = 60 * time.Second
	terminalConfirmTTL   = 60 * time.Second
	terminalDialTimeout  = 10 * time.Second
)

// SessionGuard authenticates a request as an admin browser session (never
// an API key) and stores the raw session token in the request context.
type SessionGuard func(next http.Handler) http.Handler

type sessionTokenKey struct{}

// WithSessionToken is used by the httpapi guard implementation.
func WithSessionToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, sessionTokenKey{}, token)
}

func sessionTokenFrom(ctx context.Context) string {
	if v, ok := ctx.Value(sessionTokenKey{}).(string); ok {
		return v
	}
	return ""
}

func sessionHashOf(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])[:16]
}

type terminalWindow struct {
	created time.Time
	expires time.Time
}

// windowKey identifies a re-auth window by the admin login session alone
// (Plan 06, amended 2026-12-08). The window is pure server-side state —
// the browser holds no token, so a page reload keeps the window. Client
// IP and user agent are deliberately NOT part of the key: the login
// session itself is not IP-bound, and a legitimate admin on a mobile or
// proxied network routinely changes egress IP between requests, which
// made an IP-bound window read as "not verified" in Settings right after
// a successful verification in the terminal modal.
func windowKey(b requestBinding) string {
	return b.sessionHash
}

// connectIntent is everything needed to dial, held server-side only. The
// browser never puts credentials in a URL: it POSTs them here and receives
// a single-use ticket for the WebSocket upgrade (Plan 05 §11-7).
type connectIntent struct {
	accountID   int64
	host        string // as entered (display + trust key)
	dialIP      string // resolved, range-checked IP actually dialed
	port        int
	username    string
	authType    string
	secret      *store.TerminalSecret
	saveProfile bool
	fingerprint string // expected host key fingerprint (from trust)
	hostKeyB64  string // expected host key, authorized_keys encoding
}

// requestBinding ties a pending confirmation or a connect ticket to the
// exact caller that requested it (admin session + IP + user agent), so a
// ticket leaked from a URL cannot be redeemed by a different session.
type requestBinding struct {
	sessionHash string
	clientIP    string
	userAgent   string
}

func bindingOf(r *http.Request) requestBinding {
	return requestBinding{
		sessionHash: sessionHashOf(sessionTokenFrom(r.Context())),
		clientIP:    terminalClientIP(r),
		userAgent:   r.UserAgent(),
	}
}

func (b requestBinding) matches(r *http.Request) bool {
	return b.sessionHash == sessionHashOf(sessionTokenFrom(r.Context())) &&
		b.clientIP == terminalClientIP(r) &&
		b.userAgent == r.UserAgent()
}

type pendingConfirm struct {
	intent      connectIntent
	fingerprint string
	keyType     string
	binding     requestBinding
	expires     time.Time
}

type connectTicket struct {
	intent  connectIntent
	confirm string // confirm token this ticket descends from ("" when trust pre-existed)
	binding requestBinding
	expires time.Time
}

type TerminalExtension struct {
	store  *store.Store
	logger *slog.Logger
	guard  SessionGuard

	isEnabled func(context.Context) bool
	lifecycle func(context.Context) (context.Context, context.CancelFunc)

	mu       sync.Mutex
	windows  map[string]terminalWindow
	pending  map[string]*pendingConfirm
	tickets  map[string]*connectTicket
	attempts map[string]*rateWindow

	sessions *terminalSessionManager
}

type rateWindow struct {
	start time.Time
	count int
}

func NewTerminalExtension(st *store.Store, logger *slog.Logger, guard SessionGuard) *TerminalExtension {
	if logger == nil {
		logger = slog.Default()
	}
	e := &TerminalExtension{
		store:    st,
		logger:   logger,
		guard:    guard,
		windows:  make(map[string]terminalWindow),
		pending:  make(map[string]*pendingConfirm),
		tickets:  make(map[string]*connectTicket),
		attempts: make(map[string]*rateWindow),
	}
	e.sessions = newTerminalSessionManager(st, logger)
	return e
}

func (e *TerminalExtension) Meta() Metadata {
	return Metadata{
		ID:          terminalExtensionID,
		Name:        "在线终端",
		Description: "通过 SSH 在浏览器中连接实例的 Web 终端（仅管理员会话，需二次验证）",
		Version:     "1.0.0",
		Category:    "tools",
		Permissions: []string{"network", "database"},
	}
}

func (e *TerminalExtension) SetLifecycleContext(wrap func(context.Context) (context.Context, context.CancelFunc)) {
	e.lifecycle = wrap
}

func (e *TerminalExtension) Tick(context.Context) error {
	// Periodic sweep so expired windows, pending confirmations and
	// tickets (which carry credentials server-side) are released even
	// when no further terminal request arrives to trigger a lazy sweep.
	e.mu.Lock()
	e.sweepLocked()
	e.mu.Unlock()
	return nil
}

// CloseAllSessions terminates any live terminal session and drops every
// outstanding confirmation and ticket (logout hook).
func (e *TerminalExtension) CloseAllSessions(reason string) {
	e.sessions.closeAll(reason)
	e.mu.Lock()
	e.pending = make(map[string]*pendingConfirm)
	e.tickets = make(map[string]*connectTicket)
	e.windows = make(map[string]terminalWindow)
	e.mu.Unlock()
}

// dropIntentsFor revokes outstanding confirmations and tickets of one
// account, so deleting a profile or resetting trust takes effect
// immediately instead of at ticket expiry.
func (e *TerminalExtension) dropIntentsFor(accountID int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, p := range e.pending {
		if p.intent.accountID == accountID {
			delete(e.pending, k)
		}
	}
	for k, t := range e.tickets {
		if t.intent.accountID == accountID {
			delete(e.tickets, k)
		}
	}
}

func (e *TerminalExtension) RegisterRoutes(mux *http.ServeMux, require func(scope string, next http.Handler) http.Handler, isEnabled func(context.Context) bool) {
	if isEnabled != nil {
		e.isEnabled = isEnabled
	}
	guard := func(next http.HandlerFunc) http.Handler {
		return e.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if e.isEnabled == nil || !e.isEnabled(r.Context()) {
				writeError(w, http.StatusNotFound, "extension_disabled", "在线终端扩展尚未启用")
				return
			}
			next(w, r)
		}))
	}

	mux.Handle("POST /api/v1/extensions/terminal/verify", guard(e.verifyPassword))
	mux.Handle("GET /api/v1/extensions/terminal/window", guard(e.windowStatus))
	mux.Handle("GET /api/v1/extensions/terminal/profiles", guard(e.listProfiles))
	mux.Handle("GET /api/v1/extensions/terminal/profiles/{account_id}", guard(e.getProfile))
	mux.Handle("DELETE /api/v1/extensions/terminal/profiles/{account_id}", guard(e.deleteProfile))
	mux.Handle("POST /api/v1/extensions/terminal/profiles/{account_id}/trust/reset", guard(e.resetTrust))
	mux.Handle("POST /api/v1/extensions/terminal/connect", guard(e.connect))
	mux.Handle("POST /api/v1/extensions/terminal/connect/confirm", guard(e.confirmConnect))
	mux.Handle("GET /api/v1/extensions/terminal/connect/ws", guard(e.connectWS))
}

// --- re-auth windows --------------------------------------------------------

func (e *TerminalExtension) allowRate(key string, max int, window time.Duration) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if w, ok := e.attempts[key]; ok && now.Sub(w.start) < window {
		if w.count >= max {
			return false
		}
		w.count++
		return true
	}
	e.attempts[key] = &rateWindow{start: now, count: 1}
	return true
}

const (
	terminalVerifyMaxFailures = 5
	terminalVerifyPeriod      = 15 * time.Minute
	terminalBeginMaxAttempts  = 30
)

// VerifyBlocked reports whether the strict verify limiter currently
// blocks this client. Only FAILED verifications count against it (see
// RecordVerifyFailure): a passkey ceremony the user starts and then
// cancels at the OS prompt never reaches a complete call, and a
// successful verification clears the counter — so a legitimate admin
// cannot lock themselves out by cancelling prompts (2026-12-08 report:
// repeated cancels followed by re-login hit "验证尝试过多" even for the
// correct password, because every begin used to consume the shared
// budget). VerifyBlocked itself never consumes budget.
func (e *TerminalExtension) VerifyBlocked(r *http.Request) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	w, ok := e.attempts["terminal-verify:"+terminalClientIP(r)]
	return ok && time.Since(w.start) < terminalVerifyPeriod && w.count >= terminalVerifyMaxFailures
}

// RecordVerifyFailure counts one failed password or passkey-complete
// verification against the strict limiter.
func (e *TerminalExtension) RecordVerifyFailure(r *http.Request) {
	e.allowRate("terminal-verify:"+terminalClientIP(r), terminalVerifyMaxFailures, terminalVerifyPeriod)
}

// ClearVerifyFailures resets the strict limiter for this client after a
// successful verification.
func (e *TerminalExtension) ClearVerifyFailures(r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.attempts, "terminal-verify:"+terminalClientIP(r))
}

// AllowCeremonyBegin rate-limits passkey ceremony starts on their own,
// generous budget: a begin only mints a challenge, proves nothing, and
// is also fired automatically when the verify form appears (Plan 06 D),
// so it must not share the strict verification budget.
func (e *TerminalExtension) AllowCeremonyBegin(r *http.Request) bool {
	return e.allowRate("terminal-verify-begin:"+terminalClientIP(r), terminalBeginMaxAttempts, terminalVerifyPeriod)
}

// OpenWindow records a successful re-authentication for the caller's
// login session and returns the window expiry. The
// window is server-side state only (Plan 06): nothing is handed to the
// browser, so reloads and new tabs keep it. Re-verifying inside a live
// window keeps the original creation time, so the absolute cap
// (terminalWindowMaxAge) still applies.
func (e *TerminalExtension) OpenWindow(r *http.Request) time.Time {
	key := windowKey(bindingOf(r))
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sweepLocked()
	w, ok := e.windows[key]
	if !ok {
		w = terminalWindow{created: now}
	}
	w.expires = now.Add(terminalWindowTTL)
	if cap := w.created.Add(terminalWindowMaxAge); w.expires.After(cap) {
		w.expires = cap
	}
	e.windows[key] = w
	return w.expires
}

// slideWindow renews a live window after a terminal session has been
// established, under the same absolute cap as OpenWindow.
func (e *TerminalExtension) slideWindow(b requestBinding) {
	key := windowKey(b)
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	w, ok := e.windows[key]
	if !ok || now.After(w.expires) {
		return
	}
	w.expires = now.Add(terminalWindowTTL)
	if cap := w.created.Add(terminalWindowMaxAge); w.expires.After(cap) {
		w.expires = cap
	}
	e.windows[key] = w
}

func (e *TerminalExtension) validWindow(r *http.Request) bool {
	key := windowKey(bindingOf(r))
	e.mu.Lock()
	defer e.mu.Unlock()
	w, ok := e.windows[key]
	if !ok {
		return false
	}
	if time.Now().After(w.expires) {
		delete(e.windows, key)
		return false
	}
	return true
}

// windowStatus reports the caller's window so the UI can skip the verify
// form after a reload (Plan 06). It never opens or extends a window.
func (e *TerminalExtension) windowStatus(w http.ResponseWriter, r *http.Request) {
	key := windowKey(bindingOf(r))
	e.mu.Lock()
	win, ok := e.windows[key]
	e.mu.Unlock()
	if !ok || time.Now().After(win.expires) {
		writeJSON(w, http.StatusOK, map[string]any{"verified": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"verified": true, "expires_at": win.expires.Unix()})
}

func (e *TerminalExtension) requireWindow(w http.ResponseWriter, r *http.Request) bool {
	if e.validWindow(r) {
		return true
	}
	writeError(w, http.StatusUnauthorized, "terminal_verify_required", "终端操作需要先完成二次验证")
	return false
}

func (e *TerminalExtension) sweepLocked() {
	now := time.Now()
	for k, w := range e.windows {
		if now.After(w.expires) {
			delete(e.windows, k)
		}
	}
	for k, p := range e.pending {
		if now.After(p.expires) {
			delete(e.pending, k)
		}
	}
	for k, t := range e.tickets {
		if now.After(t.expires) {
			delete(e.tickets, k)
		}
	}
}

// terminalClientIP mirrors httpapi's clientIP semantics (first X-Forwarded-
// For entry wins). Behind an untrusted proxy this is spoofable, which is
// why the window also binds session and user agent (Plan 05 §9 R4).
func terminalClientIP(r *http.Request) string {
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		parts := strings.Split(fwd, ",")
		if ip := strings.TrimSpace(parts[0]); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

// --- verify -----------------------------------------------------------------

func (e *TerminalExtension) verifyPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeTerminalJSON(w, r, &req); err != nil {
		return
	}
	if e.VerifyBlocked(r) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "验证尝试过多，请稍后再试")
		return
	}
	valid, err := e.store.VerifyAdminPassword(r.Context(), req.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "verify_failed", "验证失败")
		return
	}
	if !valid {
		e.RecordVerifyFailure(r)
		writeError(w, http.StatusUnauthorized, "verify_failed", "管理员密码不正确")
		return
	}
	e.ClearVerifyFailures(r)
	expires := e.OpenWindow(r)
	_ = e.store.AddLog(r.Context(), "audit", "管理员通过密码完成终端二次验证 [IP: "+terminalClientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "expires_at": expires.Unix()})
}

// --- profiles ---------------------------------------------------------------

func (e *TerminalExtension) accountByID(ctx context.Context, id int64) (domain.Account, bool, error) {
	cfg, err := e.store.GetConfig(ctx)
	if err != nil {
		return domain.Account{}, false, err
	}
	for _, acc := range cfg.Accounts {
		if acc.ID == id {
			return acc, true, nil
		}
	}
	return domain.Account{}, false, nil
}

func defaultHost(acc domain.Account) string {
	if strings.TrimSpace(acc.PublicIP) != "" {
		return strings.TrimSpace(acc.PublicIP)
	}
	return strings.TrimSpace(acc.PublicIPv6)
}

func (e *TerminalExtension) listProfiles(w http.ResponseWriter, r *http.Request) {
	if !e.requireWindow(w, r) {
		return
	}
	profiles, err := e.store.ListTerminalProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_profiles_failed", err.Error())
		return
	}
	cfg, err := e.store.GetConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_profiles_failed", err.Error())
		return
	}
	byID := make(map[int64]domain.Account, len(cfg.Accounts))
	for _, acc := range cfg.Accounts {
		byID[acc.ID] = acc
	}
	items := make([]map[string]any, 0, len(profiles))
	covered := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		covered[fmt.Sprintf("%d|%s|%d", p.AccountID, p.Host, p.Port)] = true
		item := map[string]any{
			"account_id": p.AccountID, "host": p.Host, "port": p.Port,
			"username": p.Username, "auth_type": p.AuthType,
			"secret_configured": p.SecretConfigured, "updated_at": p.UpdatedAt,
		}
		if acc, ok := byID[p.AccountID]; ok {
			item["remark"] = acc.Remark
			item["instance_id"] = acc.InstanceID
		}
		if fp, _, ok, err := e.store.GetTerminalTrust(r.Context(), p.AccountID, p.Host, p.Port); err == nil && ok {
			item["fingerprint"] = fp
		}
		items = append(items, item)
	}
	// Trust can exist without a saved profile (the user confirmed a
	// fingerprint but did not save credentials). Surface those endpoints
	// too, or a reinstalled host could never be re-confirmed in the UI.
	if trusts, err := e.store.ListTerminalTrust(r.Context()); err == nil {
		for _, t := range trusts {
			if covered[fmt.Sprintf("%d|%s|%d", t.AccountID, t.Host, t.Port)] {
				continue
			}
			item := map[string]any{
				"account_id": t.AccountID, "host": t.Host, "port": t.Port,
				"fingerprint": t.Fingerprint, "trust_only": true,
			}
			if acc, ok := byID[t.AccountID]; ok {
				item["remark"] = acc.Remark
				item["instance_id"] = acc.InstanceID
			}
			items = append(items, item)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": items})
}

func (e *TerminalExtension) getProfile(w http.ResponseWriter, r *http.Request) {
	if !e.requireWindow(w, r) {
		return
	}
	id, ok := terminalPathID(w, r)
	if !ok {
		return
	}
	acc, found, err := e.accountByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_profile_failed", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "account_not_found", "实例不存在")
		return
	}
	resp := map[string]any{
		"account_id":   id,
		"default_host": defaultHost(acc),
		"has_profile":  false,
	}
	if p, err := e.store.GetTerminalProfile(r.Context(), id); err == nil && p != nil {
		resp["has_profile"] = true
		resp["profile"] = p
		if fp, _, ok, err := e.store.GetTerminalTrust(r.Context(), id, p.Host, p.Port); err == nil && ok {
			resp["fingerprint"] = fp
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (e *TerminalExtension) deleteProfile(w http.ResponseWriter, r *http.Request) {
	if !e.requireWindow(w, r) {
		return
	}
	id, ok := terminalPathID(w, r)
	if !ok {
		return
	}
	if err := e.store.DeleteTerminalProfile(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_profile_failed", err.Error())
		return
	}
	e.dropIntentsFor(id)
	_ = e.store.AddLog(r.Context(), "audit", fmt.Sprintf("删除终端已保存连接 [实例 #%d]", id))
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (e *TerminalExtension) resetTrust(w http.ResponseWriter, r *http.Request) {
	if !e.requireWindow(w, r) {
		return
	}
	id, ok := terminalPathID(w, r)
	if !ok {
		return
	}
	// An optional {host, port} body scopes the reset to one endpoint;
	// without it every trust row of the account is dropped.
	var body struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	_ = decodeTerminalJSONOptional(r, &body)
	var err error
	if body.Host != "" && body.Port > 0 {
		err = e.store.DeleteTerminalTrustEndpoint(r.Context(), id, body.Host, body.Port)
	} else {
		err = e.store.DeleteTerminalTrust(r.Context(), id)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_trust_failed", err.Error())
		return
	}
	e.dropIntentsFor(id)
	_ = e.store.AddLog(r.Context(), "audit", fmt.Sprintf("重置终端主机指纹信任 [实例 #%d]", id))
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func terminalPathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("account_id")), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_account", "实例参数无效")
		return 0, false
	}
	return id, true
}

// decodeTerminalJSONOptional decodes a possibly-empty JSON body without
// writing an error response; malformed input is treated as empty.
func decodeTerminalJSONOptional(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(dst)
}

func decodeTerminalJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "请求格式无效")
		return err
	}
	return nil
}

var errTargetNotPublic = errors.New("目标地址不是可达的公网地址")

// resolveTarget validates a user-supplied target and returns the IP to
// dial. Recorded instance IPs are always allowed; anything else must be a
// public address (Plan 05 §11-5: the panel must not become a jump host
// into private networks).
func resolveTarget(ctx context.Context, host string, recorded []string) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", errors.New("目标主机不能为空")
	}
	for _, rec := range recorded {
		// The recorded-IP exception applies only to actual IP literals;
		// anything else falls through to the checked resolution path.
		if rec = strings.TrimSpace(rec); rec != "" && host == rec && net.ParseIP(rec) != nil {
			return host, nil
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return "", errTargetNotPublic
		}
		return host, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return "", errors.New("无法解析目标主机")
	}
	for _, a := range addrs {
		if !isPublicIP(a.IP) {
			return "", errTargetNotPublic
		}
	}
	return addrs[0].IP.String(), nil
}

func isPublicIP(ip net.IP) bool {
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	// CGNAT 100.64.0.0/10 (also the tailnet range) is not a public target.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return false
	}
	return true
}
