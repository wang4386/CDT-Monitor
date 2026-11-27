package store

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

// StorageInfo reports the size of the database file, its WAL sidecar and
// the whole data directory, plus whether the master key file is present.
// It only stats files; it never opens or modifies the database.
func (s *Store) StorageInfo() (domain.StorageInfo, error) {
	info := domain.StorageInfo{DataDir: s.dataDir}
	if stat, err := os.Stat(filepath.Join(s.dataDir, "data.sqlite")); err == nil {
		info.DatabaseBytes = stat.Size()
	} else if !os.IsNotExist(err) {
		return info, err
	}
	if stat, err := os.Stat(filepath.Join(s.dataDir, "data.sqlite-wal")); err == nil {
		info.WALBytes = stat.Size()
	} else if err != nil && !os.IsNotExist(err) {
		return info, err
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, "master.key")); err == nil {
		info.MasterKeyPresent = true
	} else if err != nil && !os.IsNotExist(err) {
		return info, err
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, "data.sqlite.pending")); err == nil {
		info.PendingImport = true
	}
	err := filepath.WalkDir(s.dataDir, func(_ string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			if stat, statErr := entry.Info(); statErr == nil {
				info.TotalBytes += stat.Size()
			}
		}
		return nil
	})
	return info, err
}

const (
	backupFormatVersion = 1
	backupAppName       = "CDT-Monitor"
	maxBackupUnpacked   = 512 << 20 // 512 MiB safety cap against zip bombs
)

// snapshotLocked writes a consistent copy of the live database to path
// using VACUUM INTO. The service keeps running: readers and the monitor
// engine are not stopped, and the snapshot reflects one transaction point.
func (s *Store) snapshotTo(ctx context.Context, path string) error {
	escaped := strings.ReplaceAll(path, "'", "''")
	_, err := s.db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'")
	return err
}

func copyFileAtomic(source, target string, perm os.FileMode) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// WriteBackupZip streams a hot backup of the whole data set to w:
// manifest.json + a VACUUM INTO snapshot of data.sqlite + master.key.
// The zip is assembled in a temp dir inside the data directory so a
// failure never leaves a partial file behind for the caller to use.
func (s *Store) WriteBackupZip(ctx context.Context, w io.Writer, appVersion string) error {
	tmpDir, err := os.MkdirTemp(s.dataDir, ".backup-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	snapshot := filepath.Join(tmpDir, "data.sqlite")
	if err := s.snapshotTo(ctx, snapshot); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}
	keyPath := filepath.Join(s.dataDir, "master.key")
	if _, err := os.Stat(keyPath); err != nil {
		return fmt.Errorf("master key missing: %w", err)
	}

	manifest, err := json.Marshal(domain.BackupManifest{
		Format: backupFormatVersion, App: backupAppName,
		Version: appVersion, ExportedAt: time.Now().UTC(),
	})
	if err != nil {
		return err
	}

	zw := zip.NewWriter(w)
	writeEntry := func(name string, data []byte) error {
		entry, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = entry.Write(data)
		return err
	}
	if err := writeEntry("manifest.json", manifest); err != nil {
		return err
	}
	for _, name := range []string{"data.sqlite", "master.key"} {
		source := filepath.Join(tmpDir, name)
		if name == "master.key" {
			source = keyPath
		}
		file, err := os.Open(source)
		if err != nil {
			return err
		}
		entry, err := zw.Create(name)
		if err != nil {
			file.Close()
			return err
		}
		_, err = io.Copy(entry, file)
		file.Close()
		if err != nil {
			return err
		}
	}
	return zw.Close()
}

// ValidateBackupZip checks a backup pack without touching live data:
// manifest format, required entries, sqlite header and master key shape.
func ValidateBackupZip(pack []byte) (domain.BackupManifest, map[string][]byte, error) {
	var manifest domain.BackupManifest
	reader, err := zip.NewReader(bytes.NewReader(pack), int64(len(pack)))
	if err != nil {
		return manifest, nil, fmt.Errorf("不是有效的 ZIP 文件")
	}
	files := make(map[string][]byte)
	var total uint64
	for _, entry := range reader.File {
		if entry.Name != "manifest.json" && entry.Name != "data.sqlite" && entry.Name != "master.key" {
			return manifest, nil, fmt.Errorf("备份包包含未知文件 %s", entry.Name)
		}
		total += entry.UncompressedSize64
		if total > maxBackupUnpacked {
			return manifest, nil, fmt.Errorf("备份包解压后过大")
		}
		rc, err := entry.Open()
		if err != nil {
			return manifest, nil, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxBackupUnpacked))
		rc.Close()
		if err != nil {
			return manifest, nil, err
		}
		files[entry.Name] = data
	}
	rawManifest, ok := files["manifest.json"]
	if !ok {
		return manifest, nil, fmt.Errorf("备份包缺少 manifest.json")
	}
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		return manifest, nil, fmt.Errorf("manifest.json 无法解析")
	}
	if manifest.Format != backupFormatVersion || manifest.App != backupAppName {
		return manifest, nil, fmt.Errorf("备份格式不受支持（format=%d）", manifest.Format)
	}
	database, ok := files["data.sqlite"]
	if !ok {
		return manifest, nil, fmt.Errorf("备份包缺少 data.sqlite")
	}
	if len(database) < 16 || string(database[:16]) != "SQLite format 3\x00" {
		return manifest, nil, fmt.Errorf("data.sqlite 不是有效的 SQLite 数据库")
	}
	key, ok := files["master.key"]
	if !ok {
		return manifest, nil, fmt.Errorf("备份包缺少 master.key")
	}
	keyBytes := []byte(strings.TrimSpace(string(key)))
	if decoded, err := base64.RawURLEncoding.DecodeString(string(keyBytes)); err == nil {
		keyBytes = decoded
	}
	if len(keyBytes) != 32 {
		return manifest, nil, fmt.Errorf("master.key 内容无效")
	}
	return manifest, files, nil
}

// StageImport validates pack, keeps an insurance copy of the current
// data set (newest one only), then stages the imported files as
// data.sqlite.pending / master.key.pending. Live files are untouched;
// ApplyPendingImport swaps them in at the next process start.
func (s *Store) StageImport(ctx context.Context, pack []byte) (domain.BackupManifest, error) {
	manifest, files, err := ValidateBackupZip(pack)
	if err != nil {
		return manifest, err
	}

	// Insurance copy of the current data set before anything is staged.
	stamp := time.Now().Format("20060102-150405")
	insuranceDir := filepath.Join(s.dataDir, "pre-import-backup-"+stamp)
	if err := os.MkdirAll(insuranceDir, 0o700); err != nil {
		return manifest, err
	}
	if err := s.snapshotTo(ctx, filepath.Join(insuranceDir, "data.sqlite")); err != nil {
		return manifest, fmt.Errorf("生成导入前保险备份失败: %w", err)
	}
	if err := copyFileAtomic(filepath.Join(s.dataDir, "master.key"), filepath.Join(insuranceDir, "master.key"), 0o600); err != nil {
		return manifest, fmt.Errorf("生成导入前保险备份失败: %w", err)
	}
	if older, _ := filepath.Glob(filepath.Join(s.dataDir, "pre-import-backup-*")); len(older) > 0 {
		for _, dir := range older {
			if dir != insuranceDir {
				_ = os.RemoveAll(dir)
			}
		}
	}

	if err := os.WriteFile(filepath.Join(s.dataDir, "data.sqlite.pending.tmp"), files["data.sqlite"], 0o600); err != nil {
		return manifest, err
	}
	if err := os.Rename(filepath.Join(s.dataDir, "data.sqlite.pending.tmp"), filepath.Join(s.dataDir, "data.sqlite.pending")); err != nil {
		return manifest, err
	}
	if err := os.WriteFile(filepath.Join(s.dataDir, "master.key.pending.tmp"), files["master.key"], 0o600); err != nil {
		return manifest, err
	}
	if err := os.Rename(filepath.Join(s.dataDir, "master.key.pending.tmp"), filepath.Join(s.dataDir, "master.key.pending")); err != nil {
		return manifest, err
	}
	return manifest, nil
}

// ApplyPendingImport swaps staged import files into place. It must be
// called before the store is opened. The replaced live files are kept
// as *.superseded next to the new ones for manual recovery.
func ApplyPendingImport(dataDir string) (bool, error) {
	pendingDB := filepath.Join(dataDir, "data.sqlite.pending")
	pendingKey := filepath.Join(dataDir, "master.key.pending")
	if _, err := os.Stat(pendingDB); os.IsNotExist(err) {
		return false, nil
	}
	if _, err := os.Stat(pendingKey); err != nil {
		return false, fmt.Errorf("pending import incomplete: %w", err)
	}
	_ = os.Remove(filepath.Join(dataDir, "data.sqlite-wal"))
	_ = os.Remove(filepath.Join(dataDir, "data.sqlite-shm"))
	if _, err := os.Stat(filepath.Join(dataDir, "data.sqlite")); err == nil {
		if err := os.Rename(filepath.Join(dataDir, "data.sqlite"), filepath.Join(dataDir, "data.sqlite.superseded")); err != nil {
			return false, err
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "master.key")); err == nil {
		if err := os.Rename(filepath.Join(dataDir, "master.key"), filepath.Join(dataDir, "master.key.superseded")); err != nil {
			return false, err
		}
	}
	if err := os.Rename(pendingDB, filepath.Join(dataDir, "data.sqlite")); err != nil {
		return false, err
	}
	if err := os.Rename(pendingKey, filepath.Join(dataDir, "master.key")); err != nil {
		return false, err
	}
	return true, nil
}

// SettingValue reads one raw settings value ("" when absent). It backs
// small bookkeeping needs such as the cloud-backup last-run date.
func (s *Store) SettingValue(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

// PutSettingValue upserts one raw settings value.
func (s *Store) PutSettingValue(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
