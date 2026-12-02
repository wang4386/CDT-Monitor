package httpapi

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestStorageInfoHandlerReturnsSizes(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	server := &Server{store: st, limits: make(map[string]*rateWindow), passkeys: make(map[string]passkeySession)}
	request := httptest.NewRequest(http.MethodGet, "http://monitor.example.com/api/v1/system/storage", nil)
	response := httptest.NewRecorder()
	server.storageInfo(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", response.Code, response.Body.String())
	}
	var info domain.StorageInfo
	if err := json.Unmarshal(response.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.DatabaseBytes <= 0 || !info.MasterKeyPresent {
		t.Errorf("unexpected storage info: %+v", info)
	}
}

func backupTestServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	setupConfig := domain.Config{AdminPassword: "correct-horse"}
	applyConfigDefaults(&setupConfig)
	if err := st.Setup(t.Context(), setupConfig); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: st, limits: make(map[string]*rateWindow), passkeys: make(map[string]passkeySession), backupTokens: make(map[string]time.Time)}
	return server, st
}

func TestExportBackupRequiresVerification(t *testing.T) {
	server, _ := backupTestServer(t)

	// No credentials at all.
	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/backup/export", strings.NewReader(`{}`))
	response := httptest.NewRecorder()
	server.exportBackup(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("no-credentials status = %d, want 401", response.Code)
	}

	// Wrong password.
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/backup/export", strings.NewReader(`{"password":"wrong"}`))
	response = httptest.NewRecorder()
	server.exportBackup(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-password status = %d, want 401", response.Code)
	}

	// Correct password streams a zip.
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/backup/export", strings.NewReader(`{"password":"correct-horse"}`))
	response = httptest.NewRecorder()
	server.exportBackup(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("export status = %d, want 200; body: %s", response.Code, response.Body.String())
	}
	if ct := response.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("Content-Type = %q, want application/zip", ct)
	}
	if _, _, err := store.ValidateBackupZip(response.Body.Bytes()); err != nil {
		t.Errorf("exported pack failed validation: %v", err)
	}
}

func TestBackupTokenIsSingleUse(t *testing.T) {
	server, _ := backupTestServer(t)
	token, err := server.issueBackupToken()
	if err != nil {
		t.Fatal(err)
	}
	body := `{"verify_token":"` + token + `"}`
	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/backup/export", strings.NewReader(body))
	response := httptest.NewRecorder()
	server.exportBackup(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("token export status = %d, want 200", response.Code)
	}
	// Reuse must fail.
	request = httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/backup/export", strings.NewReader(body))
	response = httptest.NewRecorder()
	server.exportBackup(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("token reuse status = %d, want 401", response.Code)
	}
}

func TestImportBackupStagesPack(t *testing.T) {
	server, st := backupTestServer(t)

	// Build a genuine pack from the same store.
	var pack bytes.Buffer
	if err := st.WriteBackupZip(t.Context(), &pack, "v-test"); err != nil {
		t.Fatal(err)
	}

	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	_ = writer.WriteField("password", "correct-horse")
	part, err := writer.CreateFormFile("file", "backup.zip")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(pack.Bytes())
	_ = writer.Close()

	request := httptest.NewRequest(http.MethodPost, "http://monitor.example.com/api/v1/backup/import", &form)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	server.importBackup(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("import status = %d, want 200; body: %s", response.Code, response.Body.String())
	}
	info, err := st.StorageInfo()
	if err != nil {
		t.Fatal(err)
	}
	if !info.PendingImport {
		t.Error("PendingImport = false after import")
	}
}
