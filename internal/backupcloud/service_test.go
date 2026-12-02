package backupcloud

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestServiceUploadPruneAndDownload(t *testing.T) {
	fake := newFakeWebDAV()
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	ctx := t.Context()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword:    "service-password",
		TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Backup: domain.BackupConfig{
			WebDAVEnabled: true, WebDAVURL: server.URL, WebDAVDir: "cdt-monitor",
			WebDAVUsername: "u", WebDAVPassword: "p", Retention: 2,
		},
	}
	if err := st.Setup(ctx, config); err != nil {
		t.Fatal(err)
	}
	// GetConfig must round-trip the backup section with the password.
	loaded, err := st.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Backup.WebDAVURL != server.URL || loaded.Backup.WebDAVPassword != "p" || loaded.Backup.Retention != 2 {
		t.Fatalf("backup config round-trip failed: %+v", loaded.Backup)
	}

	service := New(st, nil, "v-test")
	for i := 0; i < 3; i++ {
		if _, err := service.UploadTo(ctx, "webdav"); err != nil {
			t.Fatal(err)
		}
	}
	files, err := service.ListRemote(ctx, "webdav")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("retention prune kept %d files, want 2", len(files))
	}
	pack, err := service.Download(ctx, "webdav", files[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ValidateBackupZip(pack); err != nil {
		t.Fatalf("downloaded pack invalid: %v", err)
	}
	if _, err := service.Download(ctx, "webdav", "../evil.zip"); err == nil {
		t.Fatal("expected path traversal name to be rejected")
	}
	if !strings.HasPrefix(files[0].Name, "cdt-monitor-backup-") {
		t.Fatalf("unexpected file name %q", files[0].Name)
	}
}
