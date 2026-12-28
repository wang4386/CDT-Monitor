package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/wang4386/CDT-Monitor/internal/security"
)

// storageInfo serves GET /api/v1/system/storage (admin scope, registered
// in server.go). Read-only: it reports data-directory sizes for the
// backup tab and never touches the database contents.
func (s *Server) storageInfo(w http.ResponseWriter, r *http.Request) {
	info, err := s.store.StorageInfo()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_info_failed", "读取存储信息失败")
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// --- Backup re-authentication -------------------------------------------
// Export and import move the whole data set (including the master key),
// so they require a fresh proof on top of the admin session: either the
// admin password, or a one-time token minted by a backup passkey
// ceremony. Tokens live 5 minutes, are stored hashed and single-use.

func hashBackupToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Server) issueBackupToken() (string, error) {
	token, err := security.NewToken(32)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backupTokens == nil {
		s.backupTokens = make(map[string]time.Time)
	}
	s.backupTokens[hashBackupToken(token)] = time.Now().Add(5 * time.Minute)
	return token, nil
}

func (s *Server) consumeBackupToken(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := hashBackupToken(token)
	expiry, ok := s.backupTokens[hash]
	if !ok {
		return false
	}
	delete(s.backupTokens, hash)
	return time.Now().Before(expiry)
}

// verifyBackupAccess returns true when the request carries a valid
// one-time passkey token or the correct admin password. Password checks
// share a dedicated rate limit so the backup endpoints cannot be used
// to brute-force the admin password.
func (s *Server) verifyBackupAccess(w http.ResponseWriter, r *http.Request, password, token string) bool {
	if token != "" {
		if s.consumeBackupToken(token) {
			return true
		}
		writeError(w, http.StatusUnauthorized, "verify_failed", "通行密钥验证已失效，请重新验证")
		return false
	}
	if password == "" {
		writeError(w, http.StatusUnauthorized, "verify_required", "导出与导入前需要验证管理员密码或通行密钥")
		return false
	}
	if !s.allowRate("backup-verify:"+clientIP(r), 5, 15*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "验证尝试过多，请稍后再试")
		return false
	}
	valid, err := s.store.VerifyAdminPassword(r.Context(), password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "verify_failed", "验证失败")
		return false
	}
	if !valid {
		writeError(w, http.StatusUnauthorized, "verify_failed", "管理员密码不正确")
		return false
	}
	return true
}

// beginBackupPasskey starts a WebAuthn assertion ceremony whose only
// purpose is minting a one-time backup token (kind "backup-verify").
func (s *Server) beginBackupPasskey(w http.ResponseWriter, r *http.Request) {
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
	s.savePasskeySession(id, passkeySession{kind: "backup-verify", session: *session, expires: time.Now().Add(5 * time.Minute)})
	writeJSON(w, http.StatusOK, map[string]any{"session_id": id, "public_key": assertion})
}

func (s *Server) completeBackupPasskey(w http.ResponseWriter, r *http.Request) {
	if !requestSecure(r) {
		writeError(w, http.StatusBadRequest, "https_required", "Passkey 验证只能在 HTTPS 安全上下文中使用")
		return
	}
	ceremony, ok := s.takePasskeySession(r.URL.Query().Get("session_id"), "backup-verify")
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
	token, err := s.issueBackupToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "verify_failed", "无法生成验证令牌")
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员通过 Passkey 完成备份二次验证 [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"verify_token": token, "expires_in_seconds": 300})
}

// exportBackup serves POST /api/v1/backup/export. The backup is built
// hot (VACUUM INTO snapshot) and streamed as a zip download.
func (s *Server) exportBackup(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Password    string `json:"password"`
		VerifyToken string `json:"verify_token"`
	}
	if err := decodeJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "请求格式无效")
		return
	}
	if !s.verifyBackupAccess(w, r, request.Password, request.VerifyToken) {
		return
	}
	filename := "cdt-monitor-backup-" + time.Now().Format("20060102-150405") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	if err := s.store.WriteBackupZip(r.Context(), w, s.build.Version); err != nil {
		// Headers are already sent; the partial download is unusable and
		// the failure is only visible in the server log.
		if s.logger != nil {
			s.logger.Error("backup export failed", "error", err)
		}
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员导出了完整备份包 [IP: "+clientIP(r)+"]")
}

// importBackup serves POST /api/v1/backup/import (multipart). It only
// validates and stages the pack; the swap happens at the next start
// (see store.ApplyPendingImport), so a bad pack can never take the
// running service down.
func (s *Server) importBackup(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, (64<<20)+1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_upload", "上传格式无效或文件过大（上限 64 MiB）")
		return
	}
	password := r.FormValue("password")
	token := r.FormValue("verify_token")
	if !s.verifyBackupAccess(w, r, password, token) {
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "file_required", "请选择备份文件")
		return
	}
	defer file.Close()
	pack, err := io.ReadAll(io.LimitReader(file, (64<<20)+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_upload", "读取上传文件失败")
		return
	}
	manifest, err := s.store.StageImport(r.Context(), pack)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_backup", err.Error())
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员导入了备份包（待重启生效） [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "restart_required": true,
		"manifest": manifest,
		"message":  "备份已校验并暂存，重启程序后生效；导入前的当前数据已留保险备份。备份中的已启用扩展（含 AWS 光帆、DDNS、在线终端）也会按备份状态恢复；若曾启用 AWS 光帆，重启后将立即恢复轮询与超限停机",
	})
}

// restartForImport serves POST /api/v1/backup/restart. It asks the
// process supervisor (wired in main) to shut the process down so the
// staged import is applied on the next start. Without a supervisor the
// process simply exits and the admin restarts it manually.
func (s *Server) restartForImport(w http.ResponseWriter, r *http.Request) {
	info, err := s.store.StorageInfo()
	if err != nil || !info.PendingImport {
		writeError(w, http.StatusBadRequest, "no_pending_import", "没有待生效的导入备份")
		return
	}
	if s.restartFunc == nil {
		writeError(w, http.StatusNotImplemented, "restart_unavailable", "当前运行方式不支持在线重启，请手动重启程序")
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员触发重启以应用导入的备份 [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "程序即将退出并由守护进程拉起；若未自动拉起请手动启动"})
	go s.restartFunc()
}
