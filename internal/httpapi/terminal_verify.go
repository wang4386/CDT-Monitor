package httpapi

import (
	"net/http"
	"time"

	"github.com/go-webauthn/webauthn/protocol"

	"github.com/wang4386/CDT-Monitor/internal/security"
)

// Terminal re-authentication via Passkey (Plan 05 §11-3). The ceremony is
// deliberately separate from the backup one: its challenge kind is
// "terminal-verify" and it mints a terminal window token, never a backup
// token, so the two privileges cannot substitute for each other.

func (s *Server) terminalEnabled(r *http.Request) bool {
	return s.extensions != nil && s.extensions.IsEnabled(r.Context(), "terminal")
}

func (s *Server) beginTerminalPasskey(w http.ResponseWriter, r *http.Request) {
	if !s.terminalEnabled(r) {
		writeError(w, http.StatusNotFound, "extension_disabled", "在线终端扩展尚未启用")
		return
	}
	if s.terminal == nil || !s.terminal.AllowVerifyAttempt(r) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "验证尝试过多，请稍后再试")
		return
	}
	if !requestSecure(r) {
		writeError(w, http.StatusBadRequest, "https_required", "Passkey 验证只能在 HTTPS 安全上下文中使用")
		return
	}
	credentials, err := s.store.LoadPasskeyCredentials(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "passkey_failed", "Passkey 数据加载失败")
		return
	}
	if len(credentials) == 0 {
		writeError(w, http.StatusNotFound, "passkey_not_configured", "尚未创建管理员 Passkey")
		return
	}
	user := &adminWebAuthnUser{credentials: credentials}
	assertion, session, err := s.webAuthn(r).BeginLogin(user)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "passkey_failed", err.Error())
		return
	}
	id, err := security.NewToken(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "passkey_failed", "无法创建 Passkey 挑战")
		return
	}
	s.savePasskeySession(id, passkeySession{kind: "terminal-verify", session: *session, expires: time.Now().Add(5 * time.Minute)})
	writeJSON(w, http.StatusOK, map[string]any{"session_id": id, "public_key": assertion})
}

func (s *Server) completeTerminalPasskey(w http.ResponseWriter, r *http.Request) {
	if !s.terminalEnabled(r) {
		writeError(w, http.StatusNotFound, "extension_disabled", "在线终端扩展尚未启用")
		return
	}
	if s.terminal == nil || !s.terminal.AllowVerifyAttempt(r) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "验证尝试过多，请稍后再试")
		return
	}
	if !requestSecure(r) {
		writeError(w, http.StatusBadRequest, "https_required", "Passkey 验证只能在 HTTPS 安全上下文中使用")
		return
	}
	ceremony, ok := s.takePasskeySession(r.URL.Query().Get("session_id"), "terminal-verify")
	if !ok {
		writeError(w, http.StatusBadRequest, "passkey_session_expired", "Passkey 挑战已过期，请重新开始")
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponse(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "passkey_invalid", "Passkey 响应无效")
		return
	}
	credentials, err := s.store.LoadPasskeyCredentials(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "passkey_failed", "Passkey 数据加载失败")
		return
	}
	user := &adminWebAuthnUser{credentials: credentials}
	credential, err := s.webAuthn(r).ValidateLogin(user, ceremony.session, parsed)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "passkey_invalid", "Passkey 验证失败")
		return
	}
	if err = s.store.UpdatePasskeyCredential(r.Context(), *credential); err != nil {
		writeError(w, http.StatusInternalServerError, "passkey_failed", "Passkey 状态保存失败")
		return
	}
	if s.terminal == nil {
		writeError(w, http.StatusInternalServerError, "verify_failed", "终端扩展未初始化")
		return
	}
	token, err := s.terminal.IssueWindowToken(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "verify_failed", "无法生成验证令牌")
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员通过 Passkey 完成终端二次验证 [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"window_token": token, "expires_in_seconds": 900})
}
