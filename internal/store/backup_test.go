package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestStorageInfoReportsDatabaseAndMasterKey(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	info, err := st.StorageInfo()
	if err != nil {
		t.Fatal(err)
	}
	if info.DataDir != dir {
		t.Errorf("DataDir = %q, want %q", info.DataDir, dir)
	}
	if !info.MasterKeyPresent {
		t.Error("MasterKeyPresent = false, want true after Open creates master.key")
	}
	if info.DatabaseBytes <= 0 {
		t.Errorf("DatabaseBytes = %d, want > 0", info.DatabaseBytes)
	}
	if info.TotalBytes < info.DatabaseBytes {
		t.Errorf("TotalBytes = %d, want >= DatabaseBytes %d", info.TotalBytes, info.DatabaseBytes)
	}
}

func TestBackupZipRoundTripAndImportStaging(t *testing.T) {
	ctx := t.Context()

	// Source store with a marker log entry.
	sourceDir := t.TempDir()
	source, err := Open(sourceDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.AddLog(ctx, "audit", "marker-from-source"); err != nil {
		t.Fatal(err)
	}
	var pack bytes.Buffer
	if err := source.WriteBackupZip(ctx, &pack, "v-test"); err != nil {
		t.Fatal(err)
	}
	source.Close()

	manifest, _, err := ValidateBackupZip(pack.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Format != 1 || manifest.Version != "v-test" {
		t.Errorf("unexpected manifest: %+v", manifest)
	}

	// Target store stages the import without touching live data.
	targetDir := t.TempDir()
	target, err := Open(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.StageImport(ctx, pack.Bytes()); err != nil {
		t.Fatal(err)
	}
	info, err := target.StorageInfo()
	if err != nil {
		t.Fatal(err)
	}
	if !info.PendingImport {
		t.Error("PendingImport = false after StageImport")
	}
	if _, err := os.Stat(filepath.Join(targetDir, "pre-import-backup-*")); err == nil {
		t.Error("insurance backup path check misfired")
	}
	matches, _ := filepath.Glob(filepath.Join(targetDir, "pre-import-backup-*"))
	if len(matches) != 1 {
		t.Errorf("insurance backups = %d, want 1", len(matches))
	}
	target.Close()

	applied, err := ApplyPendingImport(targetDir)
	if err != nil || !applied {
		t.Fatalf("ApplyPendingImport = %v, %v", applied, err)
	}
	reopened, err := Open(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	logs, err := reopened.ListLogs(ctx, "audit", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range logs {
		if entry.Message == "marker-from-source" {
			found = true
		}
	}
	if !found {
		t.Error("marker log from source backup not present after import")
	}
}

func TestValidateBackupZipRejectsGarbage(t *testing.T) {
	if _, _, err := ValidateBackupZip([]byte("not a zip")); err == nil {
		t.Fatal("expected error for non-zip input")
	}
}
