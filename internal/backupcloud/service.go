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

// Target is one cloud destination for backup packs (WebDAV or FTP).
type Target interface {
	Test(ctx context.Context) error
	Upload(ctx context.Context, name string, data []byte) error
	List(ctx context.Context) ([]RemoteFile, error)
	Download(ctx context.Context, name string) ([]byte, error)
	Delete(ctx context.Context, name string) error
}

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

// resolveTarget builds the named target ("webdav" or "ftp") from the
// configuration, regardless of its enable toggle (manual actions and
// connection tests must work before enabling).
func resolveTarget(config domain.Config, name string) (Target, error) {
	switch name {
	case "webdav":
		if config.Backup.WebDAVURL == "" {
			return nil, fmt.Errorf("尚未配置 WebDAV 地址")
		}
		return &webdavTarget{
			client: &Client{BaseURL: config.Backup.WebDAVURL, Username: config.Backup.WebDAVUsername, Password: config.Backup.WebDAVPassword},
			dir:    config.Backup.WebDAVDir,
		}, nil
	case "ftp":
		if config.Backup.FTPHost == "" {
			return nil, fmt.Errorf("尚未配置 FTP 主机")
		}
		return &ftpTarget{host: config.Backup.FTPHost, dir: config.Backup.FTPDir, username: config.Backup.FTPUsername, password: config.Backup.FTPPassword}, nil
	default:
		return nil, fmt.Errorf("未知备份目标：%s", name)
	}
}

func enabledTargets(config domain.Config) []string {
	targets := []string{}
	if config.Backup.WebDAVEnabled {
		targets = append(targets, "webdav")
	}
	if config.Backup.FTPEnabled {
		targets = append(targets, "ftp")
	}
	return targets
}

func locationOf(config domain.Config) *time.Location {
	if location, err := time.LoadLocation(config.Timezone); err == nil {
		return location
	}
	return time.Local
}

func (s *Service) buildPack(ctx context.Context) ([]byte, error) {
	var pack bytes.Buffer
	if err := s.store.WriteBackupZip(ctx, &pack, s.version); err != nil {
		return nil, fmt.Errorf("生成备份包失败: %w", err)
	}
	return pack.Bytes(), nil
}

// UploadTo builds a fresh hot backup pack and uploads it to one target
// with a timestamped name, then prunes that target beyond the
// retention count. It returns the uploaded file name.
func (s *Service) UploadTo(ctx context.Context, targetName string) (string, error) {
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return "", err
	}
	target, err := resolveTarget(config, targetName)
	if err != nil {
		return "", err
	}
	pack, err := s.buildPack(ctx)
	if err != nil {
		return "", err
	}
	stamp := time.Now().In(locationOf(config)).Format("20060102-150405")
	name := backupFilePrefix + stamp + ".zip"
	// Two backups inside the same second (e.g. manual retries) must not
	// overwrite each other: suffix -2, -3, ... on collision.
	if existing, listErr := target.List(ctx); listErr == nil {
		taken := make(map[string]bool, len(existing))
		for _, file := range existing {
			taken[file.Name] = true
		}
		for suffix := 2; taken[name] && suffix < 100; suffix++ {
			name = fmt.Sprintf("%s%s-%d.zip", backupFilePrefix, stamp, suffix)
		}
	}
	if err := target.Upload(ctx, name, pack); err != nil {
		return "", err
	}
	s.prune(ctx, config, target)
	return name, nil
}

// UploadAll uploads one fresh pack to every enabled target (scheduled
// runs). It returns one "target:file" entry per success; when at least
// one target succeeds the run counts as done and failures are only
// reported, so a broken target cannot cause a retry storm.
func (s *Service) UploadAll(ctx context.Context) ([]string, error) {
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	targets := enabledTargets(config)
	if len(targets) == 0 {
		return nil, fmt.Errorf("没有已启用的云备份目标")
	}
	done := []string{}
	failures := []string{}
	for _, targetName := range targets {
		name, err := s.UploadTo(ctx, targetName)
		if err != nil {
			failures = append(failures, targetName+": "+err.Error())
			continue
		}
		done = append(done, targetName+":"+name)
	}
	if len(done) == 0 {
		return nil, fmt.Errorf("全部云备份目标上传失败：%s", strings.Join(failures, "；"))
	}
	if len(failures) > 0 && s.logger != nil {
		s.logger.Warn("some cloud backup targets failed", "failures", strings.Join(failures, "; "))
	}
	return done, nil
}

// prune deletes the oldest timestamped packs beyond the retention
// count on one target. Failures are logged only: a failed cleanup must
// not fail the backup itself.
func (s *Service) prune(ctx context.Context, config domain.Config, target Target) {
	retention := config.Backup.Retention
	if retention < 1 {
		return
	}
	files, err := target.List(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("cloud backup prune list failed", "error", err)
		}
		return
	}
	packs := filterPacks(files)
	// List returns newest first (names embed sortable timestamps).
	if len(packs) > retention {
		for _, stale := range packs[retention:] {
			if err := target.Delete(ctx, stale.Name); err != nil && s.logger != nil {
				s.logger.Warn("cloud backup prune delete failed", "file", stale.Name, "error", err)
			}
		}
	}
}

func filterPacks(files []RemoteFile) []RemoteFile {
	packs := []RemoteFile{}
	for _, file := range files {
		if strings.HasPrefix(file.Name, backupFilePrefix) && strings.HasSuffix(file.Name, ".zip") {
			packs = append(packs, file)
		}
	}
	return packs
}

// ListRemote returns the backup packs stored on one target.
func (s *Service) ListRemote(ctx context.Context, targetName string) ([]RemoteFile, error) {
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	target, err := resolveTarget(config, targetName)
	if err != nil {
		return nil, err
	}
	files, err := target.List(ctx)
	if err != nil {
		return nil, err
	}
	return filterPacks(files), nil
}

// TestConnection verifies one target's saved settings.
func (s *Service) TestConnection(ctx context.Context, targetName string) error {
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return err
	}
	target, err := resolveTarget(config, targetName)
	if err != nil {
		return err
	}
	return target.Test(ctx)
}

// Download fetches one named pack from one target for import staging.
func (s *Service) Download(ctx context.Context, targetName, name string) ([]byte, error) {
	if name != baseName(name) || !strings.HasPrefix(name, backupFilePrefix) || !strings.HasSuffix(name, ".zip") {
		return nil, fmt.Errorf("文件名无效")
	}
	config, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	target, err := resolveTarget(config, targetName)
	if err != nil {
		return nil, err
	}
	return target.Download(ctx, name)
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
	if err != nil || !config.Backup.ScheduleEnabled || len(enabledTargets(config)) == 0 {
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
	done, err := s.UploadAll(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("scheduled cloud backup failed", "error", err)
		}
		_ = s.store.AddLog(ctx, "error", "定时云备份失败："+err.Error())
		return
	}
	_ = s.store.PutSettingValue(ctx, "backup_last_run_date", today)
	_ = s.store.AddLog(ctx, "audit", "定时云备份完成："+strings.Join(done, "，"))
	if s.logger != nil {
		s.logger.Info("scheduled cloud backup uploaded", "targets", strings.Join(done, ","))
	}
}
