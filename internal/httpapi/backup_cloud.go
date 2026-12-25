package httpapi

import (
	"net/http"

	"github.com/wang4386/CDT-Monitor/internal/backupcloud"
)

// Cloud-backup endpoints (Phases C+D). Configuration lives in the
// regular config document (Backup section); these handlers act on the
// saved configuration for one target ("webdav" or "ftp"). Upload and
// download move the full credential pack, so they require the same
// re-authentication as export/import.

func (s *Server) cloudService() *backupcloud.Service {
	return backupcloud.New(s.store, s.logger, s.build.Version)
}

func targetLabel(target string) string {
	if target == "ftp" {
		return "FTP"
	}
	return "WebDAV"
}

func (s *Server) cloudTest(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Target string `json:"target"`
	}
	if err := decodeJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "请求格式无效")
		return
	}
	if err := s.cloudService().TestConnection(r.Context(), request.Target); err != nil {
		writeError(w, http.StatusBadGateway, "cloud_test_failed", err.Error())
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员测试了 "+targetLabel(request.Target)+" 云备份连接 [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": targetLabel(request.Target) + " 连接正常"})
}

func (s *Server) cloudUpload(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Target      string `json:"target"`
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
	name, err := s.cloudService().UploadTo(r.Context(), request.Target)
	if err != nil {
		writeError(w, http.StatusBadGateway, "cloud_upload_failed", err.Error())
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员手动上传了云备份（"+targetLabel(request.Target)+"）："+name+" [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "file": name, "message": "云备份已上传：" + name})
}

func (s *Server) cloudList(w http.ResponseWriter, r *http.Request) {
	files, err := s.cloudService().ListRemote(r.Context(), r.URL.Query().Get("target"))
	if err != nil {
		writeError(w, http.StatusBadGateway, "cloud_list_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) cloudDownload(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Target      string `json:"target"`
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
	pack, err := s.cloudService().Download(r.Context(), request.Target, request.Name)
	if err != nil {
		writeError(w, http.StatusBadGateway, "cloud_download_failed", err.Error())
		return
	}
	manifest, err := s.store.StageImport(r.Context(), pack)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_backup", err.Error())
		return
	}
	_ = s.store.AddLog(r.Context(), "audit", "管理员从云端（"+targetLabel(request.Target)+"）下载备份并暂存导入："+request.Name+" [IP: "+clientIP(r)+"]")
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "restart_required": true, "manifest": manifest,
		"message": "云端备份已下载并暂存，重启程序后生效；导入前的当前数据已留保险备份。备份中的已启用扩展（含 AWS 光帆、DDNS、在线终端）也会按备份状态恢复；若曾启用 AWS 光帆，重启后将立即恢复轮询与超限停机",
	})
}
