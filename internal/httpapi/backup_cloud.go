package httpapi

import (
	"net/http"

	"github.com/wang4386/CDT-Monitor/internal/backupcloud"
)

// Cloud-backup endpoints (Phase C). Configuration lives in the regular
// config document (Backup section); these handlers only act on the
// saved configuration. Upload and download move the full credential
// pack, so they require the same re-authentication as export/import.

func (s *Server) cloudService() *backupcloud.Service {
	return backupcloud.New(s.store, s.logger, s.build.Version)
}

func (s *Server) webdavTest(w http.ResponseWriter, r *http.Request) {
	if err := s.cloudService().TestConnection(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, "webdav_test_failed", err.Error())
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员测试了 WebDAV 云备份连接 [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "WebDAV 连接正常"})
}

func (s *Server) webdavUpload(w http.ResponseWriter, r *http.Request) {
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
	name, err := s.cloudService().UploadNow(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "webdav_upload_failed", err.Error())
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员手动上传了云备份："+name+" [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "file": name, "message": "云备份已上传：" + name})
}

func (s *Server) webdavList(w http.ResponseWriter, r *http.Request) {
	files, err := s.cloudService().ListRemote(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "webdav_list_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) webdavDownload(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name        string `json:"name"`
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
	pack, err := s.cloudService().Download(r.Context(), request.Name)
	if err != nil {
		writeError(w, http.StatusBadGateway, "webdav_download_failed", err.Error())
		return
	}
	manifest, err := s.store.StageImport(r.Context(), pack)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_backup", err.Error())
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员从云端下载备份并暂存导入："+request.Name+" [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "restart_required": true, "manifest": manifest,
		"message": "云端备份已下载并暂存，重启程序后生效；导入前的当前数据已留保险备份",
	})
}
