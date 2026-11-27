package backupcloud

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

const backupFilePrefix = "cdt-monitor-backup-"

// Service performs manual and scheduled cloud backups. It only reads
// configuration and produces hot backup packs through the store, so it
// never blocks or stops the monitor engine.
type Service struct {
	store   *store.Store
	logger  *slog.Logger
	version string
}

func New(st *store.Store, logger *slog.Logger, version string) *Service {
	return &Service{store: st, logger: logger, version: version}
}

func clientFromConfig(config domain.Config) *Client {
	return &Client{BaseURL: config.Backup.WebDAVURL, Username: config.Backup.WebDAVUsername, Password: config.Backup.WebDAVPassword}
}

func locationOf(config domain.Config) *time.Location {
	if location, err := time.LoadLocation(config.Timezone); err == nil {
		return location
	}
	return time.Local
}

// UploadNow builds a fresh hot backup pack and uploads it with a
// timestamped name, then prunes older packs beyond the retention
// count. It returns the uploaded file name.
func (s *Service) UploadNow(ctx context.Context) (string, error) {
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return "", err
	}
	if config.Backup.WebDAVURL == "" {
		return "", fmt.Errorf("尚未配置 WebDAV 地址")
	}
	var pack bytes.Buffer
	if err := s.store.WriteBackupZip(ctx, &pack, s.version); err != nil {
		return "", fmt.Errorf("生成备份包失败: %w", err)
	}
	client := clientFromConfig(config)
	stamp := time.Now().In(locationOf(config)).Format("20060102-150405")
	name := backupFilePrefix + stamp + ".zip"
	// Two backups inside the same second (e.g. manual retries) must not
	// overwrite each other: suffix -2, -3, ... on collision.
	if existing, listErr := client.List(ctx, config.Backup.WebDAVDir); listErr == nil {
		taken := make(map[string]bool, len(existing))
		for _, file := range existing {
			taken[file.Name] = true
		}
		for suffix := 2; taken[name] && suffix < 100; suffix++ {
			name = fmt.Sprintf("%s%s-%d.zip", backupFilePrefix, stamp, suffix)
		}
	}
	if err := client.Upload(ctx, config.Backup.WebDAVDir, name, pack.Bytes()); err != nil {
		return "", err
	}
	s.prune(ctx, config, client)
	return name, nil
}

// prune deletes the oldest timestamped packs beyond the retention
// count. Failures are logged only: a failed cleanup must not fail the
// backup itself.
func (s *Service) prune(ctx context.Context, config domain.Config, client *Client) {
	retention := config.Backup.Retention
	if retention < 1 {
		return
	}
	files, err := client.List(ctx, config.Backup.WebDAVDir)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("cloud backup prune list failed", "error", err)
		}
		return
	}
	packs := []RemoteFile{}
	for _, file := range files {
		if strings.HasPrefix(file.Name, backupFilePrefix) && strings.HasSuffix(file.Name, ".zip") {
			packs = append(packs, file)
		}
	}
	// List returns newest first (names embed sortable timestamps).
	if len(packs) > retention {
		for _, stale := range packs[retention:] {
			if err := client.Delete(ctx, config.Backup.WebDAVDir, stale.Name); err != nil && s.logger != nil {
				s.logger.Warn("cloud backup prune delete failed", "file", stale.Name, "error", err)
			}
		}
	}
}

// ListRemote returns the backup packs currently stored in the cloud.
func (s *Service) ListRemote(ctx context.Context) ([]RemoteFile, error) {
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	if config.Backup.WebDAVURL == "" {
		return nil, fmt.Errorf("尚未配置 WebDAV 地址")
	}
	files, err := clientFromConfig(config).List(ctx, config.Backup.WebDAVDir)
	if err != nil {
		return nil, err
	}
	packs := []RemoteFile{}
	for _, file := range files {
		if strings.HasPrefix(file.Name, backupFilePrefix) && strings.HasSuffix(file.Name, ".zip") {
			packs = append(packs, file)
		}
	}
	return packs, nil
}

// TestConnection verifies the saved WebDAV settings.
func (s *Service) TestConnection(ctx context.Context) error {
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return err
	}
	if config.Backup.WebDAVURL == "" {
		return fmt.Errorf("尚未配置 WebDAV 地址")
	}
	return clientFromConfig(config).Test(ctx, config.Backup.WebDAVDir)
}

// Download fetches one named pack from the cloud for import staging.
func (s *Service) Download(ctx context.Context, name string) ([]byte, error) {
	if name != baseName(name) || !strings.HasPrefix(name, backupFilePrefix) || !strings.HasSuffix(name, ".zip") {
		return nil, fmt.Errorf("文件名无效")
	}
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	if config.Backup.WebDAVURL == "" {
		return nil, fmt.Errorf("尚未配置 WebDAV 地址")
	}
	return clientFromConfig(config).Download(ctx, config.Backup.WebDAVDir, name)
}

func baseName(name string) string {
	if index := strings.LastIndexAny(name, "/\\"); index >= 0 {
		return name[index+1:]
	}
	return name
}

// Run is the daily scheduler: it checks every 30 seconds whether the
// configured backup time has been reached and no backup has run yet
// today (tracked in settings, so restarts do not double-run).
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runDue(ctx)
		}
	}
}

func (s *Service) runDue(ctx context.Context) {
	config, err := s.store.GetConfig(ctx)
	if err != nil || !config.Backup.WebDAVEnabled || !config.Backup.ScheduleEnabled {
		return
	}
	now := time.Now().In(locationOf(config))
	if now.Format("15:04") != config.Backup.ScheduleTime {
		return
	}
	today := now.Format("2006-01-02")
	last, err := s.store.SettingValue(ctx, "backup_last_run_date")
	if err != nil || last == today {
		return
	}
	name, err := s.UploadNow(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("scheduled cloud backup failed", "error", err)
		}
		_ = s.store.AddLog(ctx, "error", "定时云备份失败："+err.Error())
		return
	}
	_ = s.store.PutSettingValue(ctx, "backup_last_run_date", today)
	_ = s.store.AddLog(ctx, "audit", "定时云备份完成："+name)
	if s.logger != nil {
		s.logger.Info("scheduled cloud backup uploaded", "file", name)
	}
}
