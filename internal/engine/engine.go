package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/notify"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/scheduler"
	"github.com/wang4386/CDT-Monitor/internal/security"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

const (
	JobMonitorAccount  = "monitor_account"
	JobRefreshAccount  = "refresh_account"
	JobControlInstance = "control_instance"
	JobRotateIP        = "rotate_ip"
	JobTestNotify      = "test_notification"
	JobDailyReport     = "daily_report"
)

func resolveKeepAlive(account domain.Account, config domain.Config) bool {
	if account.KeepAlive != nil {
		return *account.KeepAlive
	}
	return config.KeepAlive
}

func resolveShutdownMode(account domain.Account, config domain.Config) string {
	if account.ShutdownMode == "KeepCharging" || account.ShutdownMode == "StopCharging" {
		return account.ShutdownMode
	}
	if config.ShutdownMode != "" {
		return config.ShutdownMode
	}
	return "KeepCharging"
}

// effectiveQuota 返回账号生效的月度额度（GiB）：手动 max_traffic 优先，为 0 时用自动推导额度。
func effectiveQuota(account domain.Account) float64 {
	if account.MaxTraffic > 0 {
		return account.MaxTraffic
	}
	if account.AutoQuota > 0 {
		return account.AutoQuota
	}
	return 0
}

func clampActionForCapability(account domain.Account, action string) string {
	if action == "stop_and_notify" && !provider.CapabilitiesForAccount(account).ThresholdStop {
		return "notify_only"
	}
	return action
}

func unsupportedError(providerID, what string) error {
	return fmt.Errorf("%s 不支持%s", provider.DisplayName(providerID), what)
}

type Engine struct {
	store             *store.Store
	providers         *provider.Registry
	notify            *notify.Service
	logger            *slog.Logger
	owner             string
	wake              chan struct{}
	workers           int
	started           sync.Once
	accountLocks      sync.Map
	heartbeatThrottle sync.Map
	now               func() time.Time
}

var ErrMonitorBusy = errors.New("monitor scheduler lease is held by another process")

func New(st *store.Store, registry *provider.Registry, notifier *notify.Service, logger *slog.Logger, workers int) *Engine {
	if workers < 1 {
		workers = 4
	}
	owner, _ := security.NewToken(12)
	return &Engine{store: st, providers: registry, notify: notifier, logger: logger, owner: owner, wake: make(chan struct{}, 1), workers: workers, now: time.Now}
}

// IsProviderEnabled 判断指定厂商扩展是否启用。
// 若注入了 Registry，则以 Registry 为唯一真相源；否则直读 store（未配置 store 时仅启用阿里云）。
func (e *Engine) IsProviderEnabled(ctx context.Context, providerID string) (bool, error) {
	if e.providers != nil {
		return e.providers.IsEnabled(ctx, providerID)
	}
	if e.store != nil {
		return e.store.IsProviderEnabled(ctx, providerID)
	}
	return provider.NormalizeProvider(providerID) == domain.ProviderAliyunCDT, nil
}

func (e *Engine) clientFor(ctx context.Context, account domain.Account) (provider.Client, error) {
	if e.providers == nil {
		return nil, errors.New("未配置云厂商客户端")
	}
	return e.providers.Lookup(ctx, account)
}

func (e *Engine) shouldLogDisabledHeartbeat(accountID int64, now time.Time) bool {
	if prev, ok := e.heartbeatThrottle.Load(accountID); ok {
		if last, ok := prev.(time.Time); ok && now.Sub(last) < 10*time.Minute {
			return false
		}
	}
	e.heartbeatThrottle.Store(accountID, now)
	return true
}

func (e *Engine) Start(ctx context.Context) {
	e.started.Do(func() {
		go e.scheduler(ctx)
		for index := 0; index < e.workers; index++ {
			go e.worker(ctx, index)
		}
		go e.notificationWorker(ctx)
	})
}

func (e *Engine) Enqueue(ctx context.Context, jobType string, accountID int64, payload, uniqueKey string) (domain.Job, error) {
	maxAttempts := 3
	switch jobType {
	case JobDailyReport:
		// A transient traffic API outage at shutdown must not exhaust the
		// report job in only a few seconds.
		maxAttempts = 12
	case JobRotateIP:
		// 换 IP 内部执行停机与开机，失败时不得自动重试，避免反复重启实例。
		maxAttempts = 1
	}
	job, err := e.store.EnqueueJob(ctx, jobType, accountID, payload, uniqueKey, maxAttempts)
	if err == nil {
		e.signal()
	}
	return job, err
}

func (e *Engine) EnqueueRefreshAll(ctx context.Context) ([]domain.Job, error) {
	accounts, err := e.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	minute := time.Now().UTC().Format("200601021504")
	jobs := make([]domain.Job, 0, len(accounts))
	for _, account := range accounts {
		enabled, enErr := e.IsProviderEnabled(ctx, account.Provider)
		if enErr != nil {
			return jobs, enErr
		}
		if !enabled {
			continue
		}
		job, enqueueErr := e.Enqueue(ctx, JobRefreshAccount, account.ID, `{}`, JobUniqueKey(JobRefreshAccount, account.ID, minute))
		if enqueueErr != nil {
			return jobs, enqueueErr
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (e *Engine) RunOnce(ctx context.Context) error {
	acquired, err := e.store.AcquireLease(ctx, "monitor", e.owner, 75*time.Second)
	if err != nil {
		return err
	}
	if !acquired {
		return ErrMonitorBusy
	}
	e.checkDailyReport(ctx, time.Now())
	return e.enqueueMonitorCycle(ctx, time.Now())
}

func (e *Engine) scheduler(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	_ = e.RunOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := e.RunOnce(ctx); err != nil && !errors.Is(err, ErrMonitorBusy) {
				e.logger.Warn("scheduler cycle skipped", "error", err)
			}
			if now.Minute()%30 == 0 && now.Second() < 15 {
				_ = e.store.Prune(ctx)
			}
		}
	}
}

func (e *Engine) enqueueMonitorCycle(ctx context.Context, now time.Time) error {
	accounts, err := e.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	minute := now.UTC().Format("200601021504")
	for _, account := range accounts {
		enabled, enErr := e.IsProviderEnabled(ctx, account.Provider)
		if enErr != nil {
			return enErr
		}
		if !enabled {
			continue
		}
		uniqueKey := fmt.Sprintf("monitor:%d:%s", account.ID, minute)
		if _, err = e.Enqueue(ctx, JobMonitorAccount, account.ID, `{}`, uniqueKey); err != nil {
			return err
		}
	}
	return e.store.SetLastMonitorRun(ctx, now.UTC())
}

func (e *Engine) worker(ctx context.Context, index int) {
	ticker := time.NewTicker(800 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-ticker.C:
		}
		for {
			job, err := e.store.ClaimJob(ctx)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				e.logger.Error("claim job", "worker", index, "error", err)
				break
			}
			result, runErr := e.runJob(ctx, job)
			if runErr != nil {
				e.logger.Warn("job failed", "job_id", job.ID, "type", job.Type, "error", runErr)
				if errors.Is(runErr, provider.ErrDisabled) {
					_ = e.store.FailJobTerminal(ctx, job.ID, runErr)
				} else {
					_ = e.store.FailJob(ctx, job, runErr)
				}
				continue
			}
			_ = e.store.CompleteJob(ctx, job.ID, result)
		}
	}
}

func (e *Engine) runJob(ctx context.Context, job domain.Job) (string, error) {
	timeout := 55 * time.Second
	if job.Type == JobRotateIP {
		// 换 IP 内部是停机 -> 启动 + 两次状态轮询，最坏约 45 秒，
		// 给足余量避免被超时中断。
		timeout = 120 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch job.Type {
	case JobMonitorAccount:
		return e.processAccount(ctx, job.AccountID, false)
	case JobRefreshAccount:
		return e.processAccount(ctx, job.AccountID, true)
	case JobControlInstance:
		var payload struct {
			Action string `json:"action"`
			Source string `json:"source"`
		}
		if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
			return "", err
		}
		return e.control(ctx, job.AccountID, payload.Action, payload.Source)
	case JobRotateIP:
		return e.rotateIP(ctx, job.AccountID)
	case JobTestNotify:
		var payload struct {
			Channel string `json:"channel"`
		}
		if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
			return "", err
		}
		return "notification sent", e.SendTestNotification(ctx, payload.Channel, nil)
	case JobDailyReport:
		var payload struct {
			Force      bool    `json:"force"`
			AccountID  int64   `json:"account_id"`
			AccountIDs []int64 `json:"account_ids"`
			ReportDate string  `json:"report_date"`
		}
		_ = json.Unmarshal([]byte(job.Payload), &payload)
		if len(payload.AccountIDs) > 0 {
			return e.generateAndSendDailyReportForAccounts(ctx, payload.AccountIDs, payload.ReportDate, job.ID)
		}
		return e.generateAndSendDailyReport(ctx, payload.Force, payload.AccountID)
	default:
		return "", fmt.Errorf("unknown job type %q", job.Type)
	}
}

// SendTestNotification uses optional unsaved notification settings without persisting them.
func (e *Engine) SendTestNotification(ctx context.Context, channel string, preview *domain.NotificationConfig) error {
	config, err := e.store.GetConfig(ctx)
	if err != nil {
		return err
	}
	if preview != nil {
		config = applyNotificationPreview(config, channel, *preview)
	}
	event := newEvent("test", "通知通道测试", "CDT Monitor 的通知配置工作正常。", 0, map[string]string{"发送时间": time.Now().Format("2006-01-02 15:04:05")})
	return e.notify.Send(ctx, channel, event, config)
}

// SendDailyReportPreview builds the normal report but uses the current unsaved
// notification settings for test delivery only.
func (e *Engine) SendDailyReportPreview(ctx context.Context, accountID int64, notifications domain.NotificationConfig) (string, error) {
	return e.generateAndSendDailyReportSelected(ctx, true, accountID, nil, "", "", &notifications)
}

// Empty secret fields mean "keep the stored credential", consistent with SaveConfig.
func applyNotificationPreview(current domain.Config, channel string, preview domain.NotificationConfig) domain.Config {
	switch channel {
	case "email":
		if preview.Email.Password == "" {
			preview.Email.Password = current.Notifications.Email.Password
		}
		current.Notifications.Email = preview.Email
	case "telegram":
		if preview.Telegram.Token == "" {
			preview.Telegram.Token = current.Notifications.Telegram.Token
		}
		if preview.Telegram.ProxyPass == "" {
			preview.Telegram.ProxyPass = current.Notifications.Telegram.ProxyPass
		}
		current.Notifications.Telegram = preview.Telegram
	case "wxpusher":
		if preview.WxPusher.SPT == "" {
			preview.WxPusher.SPT = current.Notifications.WxPusher.SPT
		}
		current.Notifications.WxPusher = preview.WxPusher
	case "webhook":
		if preview.Webhook.Headers == "" {
			preview.Webhook.Headers = current.Notifications.Webhook.Headers
		}
		if preview.Webhook.Secret == "" {
			preview.Webhook.Secret = current.Notifications.Webhook.Secret
		}
		current.Notifications.Webhook = preview.Webhook
	}
	return current
}

func (e *Engine) processAccount(ctx context.Context, accountID int64, force bool) (string, error) {
	lock := e.accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	config, err := e.store.GetConfig(ctx)
	if err != nil {
		return "", err
	}
	account, err := e.store.GetAccount(ctx, accountID)
	if err != nil {
		return "", err
	}
	// 早退闸门：解密 Secret、调度、网络与阈值判断之前先确认扩展启用状态。
	enabled, enErr := e.IsProviderEnabled(ctx, account.Provider)
	if enErr != nil {
		return "", enErr
	}
	if !enabled {
		if force {
			return "", fmt.Errorf("%w: %s 扩展已停用", provider.ErrDisabled, provider.DisplayName(account.Provider))
		}
		msg := fmt.Sprintf("[%s] 扩展（%s）已停用，跳过本轮监控", masked(account.AccessKeyID), provider.DisplayName(account.Provider))
		if e.shouldLogDisabledHeartbeat(account.ID, time.Now()) {
			_ = e.store.AddLog(ctx, "heartbeat", msg)
		}
		return msg, nil
	}
	secret, err := e.store.AccountSecret(ctx, accountID)
	if err != nil {
		return "", err
	}
	location, err := time.LoadLocation(config.Timezone)
	if err != nil {
		location = time.FixedZone("CST", 8*3600)
	}
	now := e.now().In(location)

	actions := make([]string, 0, 2)
	statusChangedBySchedule := false
	mode := account.ScheduleMode
	if mode == "" {
		mode = "simple"
		if account.StartCron != "" || account.StopCron != "" {
			mode = "advanced"
		}
	}
	// 能力闸门：不支持定时开关机的厂商（如 AWS 光帆）必须在调度前拦截，
	// 不记录动作事件、不发任何网络请求。
	caps := provider.CapabilitiesForAccount(account)
	scheduledAllowed := account.ScheduleEnabled && caps.ScheduledPower
	dailyStartDue := scheduledAllowed && mode == "simple" && dueWithin(now, account.StartTime, 10*time.Minute)
	dailyStopDue := scheduledAllowed && mode == "simple" && dueWithin(now, account.StopTime, 10*time.Minute)
	cronStartAt, cronStartDue := scheduler.LastOccurrenceWithin(account.StartCron, now, 10*time.Minute)
	cronStopAt, cronStopDue := scheduler.LastOccurrenceWithin(account.StopCron, now, 10*time.Minute)
	cronStartDue = scheduledAllowed && mode == "advanced" && cronStartDue
	cronStopDue = scheduledAllowed && mode == "advanced" && cronStopDue
	scheduledAction, cronSchedule := "", false
	var cronOccurrence time.Time
	var cronExpression string
	if dailyStopDue {
		scheduledAction = "stop"
	} else if cronStopDue {
		scheduledAction, cronSchedule, cronOccurrence, cronExpression = "stop", true, cronStopAt, account.StopCron
	} else if dailyStartDue {
		scheduledAction = "start"
	} else if cronStartDue {
		scheduledAction, cronSchedule, cronOccurrence, cronExpression = "start", true, cronStartAt, account.StartCron
	}
	if scheduledAction != "" {
		var changed bool
		var runErr error
		if cronSchedule {
			changed, runErr = e.executeCronScheduledAction(ctx, config, account, secret, scheduledAction, cronExpression, cronOccurrence)
		} else {
			changed, runErr = e.executeScheduledAction(ctx, config, account, secret, scheduledAction, now)
		}
		if runErr != nil {
			return "", runErr
		}
		if changed {
			actionLabel := "scheduled_" + scheduledAction
			if cronSchedule {
				actionLabel = "cron_" + scheduledAction
			}
			actions = append(actions, actionLabel)
			if scheduledAction == "start" {
				account.InstanceStatus = domain.StatusStarting
			} else {
				account.InstanceStatus = domain.StatusStopping
			}
			statusChangedBySchedule = true
		}
	}

	interval := time.Duration(config.APIInterval) * time.Second
	if transient(account.InstanceStatus) {
		interval = time.Minute
	}
	elapsed := time.Since(account.UpdatedAt)
	due := force || account.UpdatedAt.IsZero() || elapsed >= interval || elapsed < -time.Minute || now.Minute() == 0 || statusChangedBySchedule
	traffic, status := account.TrafficUsed, account.InstanceStatus
	trafficUpdatedAt := account.UpdatedAt
	var trafficIn, trafficOut float64 = account.TrafficIn, account.TrafficOut
	quota := effectiveQuota(account)
	var autoQuota, staticIP = account.AutoQuota, account.StaticIP
	bundleID := account.BundleID
	var client provider.Client
	fetchTraffic := func(c provider.Client) (domain.UsageReading, error) {
		if c == nil {
			return domain.UsageReading{}, errors.New("未配置云厂商客户端")
		}
		// 仅实例级配额厂商（AWS 光帆）需要回填近 24 小时小时桶，且只在
		// 首次接入 / 强制刷新 / 距上次回填超过 1 小时时拉取，避免每轮重复请求小时指标。
		includeHourly := false
		if caps.QuotaScope == "instance" {
			gap, gapErr := e.store.ShouldBackfillHourly(ctx, account.ID, time.Now())
			includeHourly = force || (gapErr == nil && gap)
		}
		reading, err := c.GetUsage(ctx, account, secret, provider.UsageOptions{IncludeHourly: includeHourly})
		if err != nil {
			return domain.UsageReading{}, err
		}
		if reading.At.IsZero() {
			reading.At = time.Now().UTC()
		}
		if !provider.SameBillingMonth(account.Provider, reading.At, time.Now()) {
			return domain.UsageReading{}, errors.New("流量查询跨越账期月边界")
		}
		if ledgerErr := e.validateDailyLedger(ctx, account, reading); ledgerErr != nil {
			return domain.UsageReading{}, ledgerErr
		}
		return reading, nil
	}
	if due {
		var lookupErr error
		client, lookupErr = e.clientFor(ctx, account)
		if errors.Is(lookupErr, provider.ErrDisabled) {
			if force {
				return "", lookupErr
			}
			msg := fmt.Sprintf("[%s] 扩展（%s）已停用，跳过本轮监控", masked(account.AccessKeyID), provider.DisplayName(account.Provider))
			if e.shouldLogDisabledHeartbeat(account.ID, time.Now()) {
				_ = e.store.AddLog(ctx, "heartbeat", msg)
			}
			return msg, nil
		}
		if lookupErr != nil && e.providers != nil {
			return "", lookupErr
		}
		var trafficErr, statusErr, detailsErr error
		var details domain.InstanceDetails
		var reading domain.UsageReading
		var wait sync.WaitGroup
		wait.Add(2)
		go func() {
			defer wait.Done()
			reading, trafficErr = fetchTraffic(client)
		}()
		go func() {
			defer wait.Done()
			if client == nil {
				statusErr = errors.New("未配置云厂商客户端")
				return
			}
			if account.InstanceID == "" {
				status, statusErr = client.GetInstanceStatus(ctx, account, secret)
				return
			}
			details, detailsErr = client.GetInstanceDetails(ctx, account, secret)
			if detailsErr == nil {
				status = details.Status
			}
		}()
		wait.Wait()
		if trafficErr == nil {
			traffic = reading.UsedGB
			trafficIn, trafficOut = reading.InGB, reading.OutGB
			if !reading.At.IsZero() {
				trafficUpdatedAt = reading.At
			}
			if reading.QuotaGB != nil {
				autoQuota = *reading.QuotaGB
				if account.MaxTraffic <= 0 {
					quota = autoQuota
				}
			}
		} else {
			traffic = account.TrafficUsed
			_ = e.store.AddLog(ctx, "error", fmt.Sprintf("流量查询失败 [%s]: %v", masked(account.AccessKeyID), trafficErr))
		}
		if detailsErr == nil {
			staticIP = details.StaticIP
			if details.BundleID != "" {
				bundleID = details.BundleID
			}
			if details.QuotaGB != nil && *details.QuotaGB > 0 {
				autoQuota = *details.QuotaGB
				if account.MaxTraffic <= 0 {
					quota = autoQuota
				}
			}
		}
		if details.IPv6Error != nil {
			_ = e.store.AddLog(ctx, "warning", fmt.Sprintf("IPv6 补充查询失败 [%s]（需 ecs:DescribeNetworkInterfaces 权限）: %v", masked(account.AccessKeyID), details.IPv6Error))
			// Keep the last address on lookup failure; a successful empty result clears it.
			details.PublicIPv6 = account.PublicIPv6
		}
		if statusErr != nil || detailsErr != nil || status == "" {
			status = account.InstanceStatus
			queryErr := statusErr
			if detailsErr != nil {
				queryErr = detailsErr
			}
			_ = e.store.AddLog(ctx, "error", fmt.Sprintf("实例详情查询失败 [%s]: %v", masked(account.AccessKeyID), queryErr))
		}
		updatedAt := trafficUpdatedAt
		scheduledStart := slices.Contains(actions, "scheduled_start") || slices.Contains(actions, "cron_start")
		scheduledStop := slices.Contains(actions, "scheduled_stop") || slices.Contains(actions, "cron_stop")
		if statusChangedBySchedule {
			if scheduledStart {
				status = domain.StatusStarting
			} else if scheduledStop {
				status = domain.StatusStopping
			}
		}
		if detailsErr == nil && statusErr == nil && account.InstanceID != "" {
			ipUpdatedAt := time.Now().UTC()
			updated, writeErr := e.store.UpdateRuntimeWithIPsForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, status, details.PublicIP, details.PublicIPv6, details.IPv6Error == nil, ipUpdatedAt, updatedAt, details.OSName)
			if writeErr != nil {
				return "", writeErr
			}
			if !updated {
				return "account scope changed; skipped stale write", nil
			}
			account.PublicIP, account.PublicIPv6, account.PublicIPUpdatedAt = details.PublicIP, details.PublicIPv6, ipUpdatedAt
			if details.OSName != "" {
				account.OSName = details.OSName
			}
		} else {
			updated, writeErr := e.store.UpdateRuntimeForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, status, updatedAt, account.InstanceID != "")
			if writeErr != nil {
				return "", writeErr
			}
			if !updated {
				return "account scope changed; skipped stale write", nil
			}
		}
		// 持久化由 API 推导的运行期字段（额度、静态 IP、入/出向、套餐规格），供 Summary 使用。
		_, _ = e.store.UpdateAccountRuntimeDerived(ctx, account.ID, account.Provider, account.AccessKeyID, account.RegionID, account.InstanceID, autoQuota, staticIP, trafficIn, trafficOut, bundleID)
		if trafficErr == nil {
			// 实例级配额（AWS 光帆）的日桶来自 UTC 日账本，这里只补小时桶；
			// 否则会与账本的 UTC 日键混出同一天两条记录。
			if provider.CapabilitiesForAccount(account).QuotaScope == "instance" {
				_, _ = e.store.AddTrafficHourlyForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, now)
			} else {
				_, _ = e.store.AddTrafficStatsForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, now)
			}
			if len(reading.Daily) > 0 || len(reading.Hourly) > 0 {
				// 实例级厂商（AWS 光帆）：用月度/小时累计序列回写历史图表。
				if wrote, historyErr := e.store.ReplaceHistoryForAccount(ctx, account.ID, account.Provider, account.AccessKeyID, account.RegionID, account.InstanceID, reading.Daily, reading.Hourly); historyErr == nil && wrote && len(reading.Hourly) > 0 {
					_, _ = e.store.MarkHourlyBackfilled(ctx, account.ID, account.Provider, account.AccessKeyID, account.RegionID, account.InstanceID, now)
				}
			}
		}
		if statusChangedBySchedule {
			if slices.Contains(actions, "scheduled_start") && trafficErr == nil {
				_, _ = e.store.RecordTrafficSnapshotForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, scheduleCycleDate(now, account.StartTime, account.StopTime), "start", traffic, now.Format("15:04"))
			}
			if slices.Contains(actions, "scheduled_stop") {
				if trafficErr == nil {
					_, _ = e.store.RecordTrafficSnapshotForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, scheduleCycleDate(now, account.StartTime, account.StopTime), "stop", traffic, now.Format("15:04"))
				}
				if config.EnableDailyReport && (account.DailyReport == nil || *account.DailyReport) {
					reportKey := dailyReportKey(account, scheduleCycleDate(now, account.StartTime, account.StopTime))
					freshReport, _ := e.store.RecordActionEvent(ctx, reportKey, account.ID, "daily_report", "attempting", "")
					if freshReport {
						payload, _ := json.Marshal(map[string]any{"force": false, "account_id": account.ID})
						if _, err = e.Enqueue(ctx, JobDailyReport, account.ID, string(payload), reportKey); err != nil {
							_ = e.store.DeleteActionEvent(ctx, reportKey)
						}
					}
				}
			}
		}
	}

	percentage := usagePercent(traffic, quota)
	overThreshold := percentage >= float64(config.TrafficThreshold)
	sameMonthSample := !trafficUpdatedAt.IsZero() && provider.SameBillingMonth(account.Provider, trafficUpdatedAt, time.Now())
	thresholdKey := fmt.Sprintf("threshold:%d:active", account.ID)
	if !overThreshold {
		_ = e.store.DeleteActionEvent(ctx, thresholdKey)
	}
	if overThreshold && due && sameMonthSample {
		key := thresholdKey
		recorded, recordErr := e.store.RecordActionEvent(ctx, key, account.ID, "threshold", "detected", fmt.Sprintf("%.2f%%", percentage))
		if recordErr != nil {
			return "", recordErr
		}
		if recorded {
			action := clampActionForCapability(account, config.ThresholdAction)
			if action == "stop_and_notify" && status != domain.StatusStopped && status != domain.StatusStopping {
				effectiveShutdownMode := resolveShutdownMode(account, config)
				// 阈值停机前二次确认厂商扩展仍处于启用状态。
				stopClient, stopLookupErr := e.clientFor(ctx, account)
				if stopLookupErr != nil {
					_ = e.store.DeleteActionEvent(ctx, key)
					if errors.Is(stopLookupErr, provider.ErrDisabled) {
						msg := fmt.Sprintf("[%s] 阈值停机前检测到扩展（%s）已停用，已跳过停机", masked(account.AccessKeyID), provider.DisplayName(account.Provider))
						_ = e.store.AddLog(ctx, "warning", msg)
						return msg, nil
					}
					return "", stopLookupErr
				}
				if pr, ok := stopClient.(provider.PowerResultClient); ok {
					details, stopErr := pr.ControlInstanceWithDetails(ctx, account, secret, "stop", effectiveShutdownMode)
					if stopErr != nil {
						_ = e.store.DeleteActionEvent(ctx, key)
						return "", stopErr
					}
					status = domain.StatusStopping
					if details.Status != "" {
						status = details.Status
					}
				} else {
					if err = stopClient.ControlInstance(ctx, account, secret, "stop", effectiveShutdownMode); err != nil {
						_ = e.store.DeleteActionEvent(ctx, key)
						return "", err
					}
					status = domain.StatusStopping
				}
				_, _ = e.store.UpdateRuntimeForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, status, trafficUpdatedAt)
				actions = append(actions, "threshold_stop")
			}
			event := newEvent("threshold", "流量阈值告警", fmt.Sprintf("账号 %s 的流量使用率达到 %.2f%%。", masked(account.AccessKeyID), percentage), account.ID, map[string]string{
				"当前流量": fmt.Sprintf("%.2f GB", traffic), "设定阈值": fmt.Sprintf("%d%%", config.TrafficThreshold), "实例状态": status,
			})
			_ = e.store.AddOutbox(ctx, event, notify.EnabledChannels(config))
			_ = e.store.AddLog(ctx, "warning", event.Summary)
		}
	}

	effectiveKeepAlive := resolveKeepAlive(account, config) && caps.SpotKeepAlive
	if effectiveKeepAlive && !overThreshold && !statusChangedBySchedule && status == domain.StatusStopped && inKeepAliveWindow(account, e.now().In(location)) {
		key := fmt.Sprintf("keepalive:%d:%s", account.ID, now.Format("200601021504"))
		fresh, recordErr := e.store.RecordActionEvent(ctx, key, account.ID, "keepalive", "attempting", "")
		if recordErr != nil {
			return "", recordErr
		}
		if fresh && !inKeepAliveWindow(account, e.now().In(location)) {
			_ = e.store.DeleteActionEvent(ctx, key)
		} else if fresh {
			effectiveShutdownMode := resolveShutdownMode(account, config)
			if client == nil {
				_ = e.store.DeleteActionEvent(ctx, key)
				return "", errors.New("未配置云厂商客户端")
			}
			if err = client.ControlInstance(ctx, account, secret, "start", effectiveShutdownMode); err != nil {
				_ = e.store.DeleteActionEvent(ctx, key)
				return "", err
			}
			status = domain.StatusStarting
			if updated, _ := e.store.UpdateRuntimeForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, status, trafficUpdatedAt); updated {
				_ = e.store.UpdateKeepAliveAt(ctx, account.ID, time.Now().UTC())
			}
			actions = append(actions, "keepalive_start")
			event := newEvent("keepalive", "实例保活启动", "检测到实例在允许运行时段意外停止，已发送启动指令。", account.ID, map[string]string{"账号": masked(account.AccessKeyID), "实例": account.InstanceID})
			_ = e.store.AddOutbox(ctx, event, notify.EnabledChannels(config))
		}
	}

	// 账单与余额：仅能力矩阵 balance_query 为真的厂商（阿里云）才查询。
	if config.EnableBilling && caps.BalanceQuery {
		var balance domain.BillingBalance
		balanceCached, _ := e.store.BillingCache(ctx, account.ID, "balance", "", 6*time.Hour, &balance)
		billCached := true
		if account.InstanceID != "" {
			var bill domain.BillingBill
			billCached, _ = e.store.BillingCache(ctx, account.ID, "instance_bill", now.Format("2006-01"), 6*time.Hour, &bill)
		}
		if force || now.Hour()%6 == 0 || !balanceCached || !billCached {
			if billingErr := e.refreshBilling(ctx, account, secret, now); billingErr != nil {
				_ = e.store.AddLog(ctx, "error", fmt.Sprintf("账单查询失败 [%s]: %v", masked(account.AccessKeyID), billingErr))
			}
		}
	}
	message := fmt.Sprintf("[%s] 流量 %.2fGB / %.2fGB (%.2f%%) · 状态 %s", masked(account.AccessKeyID), traffic, quota, percentage, status)
	if len(actions) > 0 {
		message += " · 动作 " + strings.Join(actions, ",")
	}
	_ = e.store.AddLog(ctx, "heartbeat", message)
	return message, nil
}

func (e *Engine) executeScheduledAction(ctx context.Context, config domain.Config, account domain.Account, secret, action string, now time.Time) (bool, error) {
	if !provider.CapabilitiesForAccount(account).ScheduledPower {
		return false, unsupportedError(account.Provider, "定时开关机")
	}
	client, err := e.clientFor(ctx, account)
	if err != nil {
		return false, err
	}
	key := scheduleActionKey(account, scheduleCycleDate(now, account.StartTime, account.StopTime), action)
	fresh, err := e.store.RecordActionEvent(ctx, key, account.ID, "schedule_"+action, "attempting", "")
	if err != nil || !fresh {
		return false, err
	}
	effectiveShutdownMode := resolveShutdownMode(account, config)
	if err = client.ControlInstance(ctx, account, secret, action, effectiveShutdownMode); err != nil {
		_ = e.store.DeleteActionEvent(ctx, key)
		return false, err
	}
	status := domain.StatusStarting
	if action == "stop" {
		status = domain.StatusStopping
	}
	_, _ = e.store.UpdateRuntimeForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, account.TrafficUsed, status, account.UpdatedAt)
	_ = e.store.AddLog(ctx, "info", fmt.Sprintf("执行定时%s [%s]", map[string]string{"start": "开机", "stop": "关机"}[action], masked(account.AccessKeyID)))
	if config.EnableScheduleMail {
		event := newEvent("schedule", "定时任务已执行", fmt.Sprintf("实例定时%s指令已发送。", map[string]string{"start": "开机", "stop": "关机"}[action]), account.ID, map[string]string{"账号": masked(account.AccessKeyID), "实例": account.InstanceID})
		_ = e.store.AddOutbox(ctx, event, notify.EnabledChannels(config))
	}
	return true, nil
}

func (e *Engine) executeCronScheduledAction(ctx context.Context, config domain.Config, account domain.Account, secret, action, expression string, occurrence time.Time) (bool, error) {
	if !provider.CapabilitiesForAccount(account).ScheduledPower {
		return false, unsupportedError(account.Provider, "定时开关机")
	}
	client, err := e.clientFor(ctx, account)
	if err != nil {
		return false, err
	}
	key := fmt.Sprintf("cron_schedule:%d:%s:%s", account.ID, occurrence.Format("200601021504"), action)
	fresh, err := e.store.RecordActionEvent(ctx, key, account.ID, "cron_schedule_"+action, "attempting", expression)
	if err != nil || !fresh {
		return false, err
	}
	if err = client.ControlInstance(ctx, account, secret, action, resolveShutdownMode(account, config)); err != nil {
		_ = e.store.DeleteActionEvent(ctx, key)
		return false, err
	}
	status := domain.StatusStarting
	if action == "stop" {
		status = domain.StatusStopping
	}
	_, _ = e.store.UpdateRuntimeForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, account.TrafficUsed, status, account.UpdatedAt)
	_ = e.store.AddLog(ctx, "info", fmt.Sprintf("执行 Cron 定时%s [%s] (%s)", map[string]string{"start": "开机", "stop": "关机"}[action], masked(account.AccessKeyID), expression))
	if config.EnableScheduleMail {
		event := newEvent("schedule", "定时任务已执行", fmt.Sprintf("实例 Cron 定时%s指令已发送。", map[string]string{"start": "开机", "stop": "关机"}[action]), account.ID, map[string]string{"账号": masked(account.AccessKeyID), "实例": account.InstanceID, "Cron": expression})
		_ = e.store.AddOutbox(ctx, event, notify.EnabledChannels(config))
	}
	return true, nil
}

func (e *Engine) control(ctx context.Context, accountID int64, action, source string) (string, error) {
	lock := e.accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	account, err := e.store.GetAccount(ctx, accountID)
	if err != nil {
		return "", err
	}
	caps := provider.CapabilitiesForAccount(account)
	if !caps.InstancePower {
		return "", unsupportedError(account.Provider, "开机 / 停机")
	}
	client, err := e.clientFor(ctx, account)
	if err != nil {
		return "", err
	}
	config, err := e.store.GetConfig(ctx)
	if err != nil {
		return "", err
	}
	action = strings.ToLower(action)
	if action != "start" && action != "stop" {
		return "", errors.New("action must be start or stop")
	}
	if transient(account.InstanceStatus) {
		return "", fmt.Errorf("instance is currently %s", account.InstanceStatus)
	}
	if resolveKeepAlive(account, config) && caps.SpotKeepAlive && action == "stop" {
		return "", errors.New("manual shutdown is disabled while keep-alive is enabled")
	}
	secret, err := e.store.AccountSecret(ctx, accountID)
	if err != nil {
		return "", err
	}
	effectiveShutdownMode := resolveShutdownMode(account, config)
	status := domain.StatusStarting
	if action == "stop" {
		status = domain.StatusStopping
	}
	var syncedDetails *domain.InstanceDetails
	if pr, ok := client.(provider.PowerResultClient); ok {
		details, ctrlErr := pr.ControlInstanceWithDetails(ctx, account, secret, action, effectiveShutdownMode)
		if ctrlErr != nil {
			return "", ctrlErr
		}
		if details.Status != "" {
			status = details.Status
		}
		syncedDetails = &details
	} else {
		if err = client.ControlInstance(ctx, account, secret, action, effectiveShutdownMode); err != nil {
			return "", err
		}
	}
	if syncedDetails != nil && account.InstanceID != "" && (status == domain.StatusRunning || status == domain.StatusStopped) {
		ipv6 := syncedDetails.PublicIPv6
		if syncedDetails.IPv6Error != nil {
			ipv6 = account.PublicIPv6
		}
		if updated, writeErr := e.store.UpdateRuntimeWithIPsForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, account.TrafficUsed, status, syncedDetails.PublicIP, ipv6, syncedDetails.IPv6Error == nil, time.Now().UTC(), account.UpdatedAt, syncedDetails.OSName); writeErr != nil {
			return "", writeErr
		} else if !updated {
			return "account configuration changed concurrently; skipped stale write", nil
		}
		autoQuota := account.AutoQuota
		if syncedDetails.QuotaGB != nil && *syncedDetails.QuotaGB > 0 {
			autoQuota = *syncedDetails.QuotaGB
		}
		bundleID := account.BundleID
		if syncedDetails.BundleID != "" {
			bundleID = syncedDetails.BundleID
		}
		_, _ = e.store.UpdateAccountRuntimeDerived(ctx, account.ID, account.Provider, account.AccessKeyID, account.RegionID, account.InstanceID, autoQuota, syncedDetails.StaticIP, account.TrafficIn, account.TrafficOut, bundleID)
	} else if updated, writeErr := e.store.UpdateRuntimeForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, account.TrafficUsed, status, account.UpdatedAt); writeErr != nil {
		return "", writeErr
	} else if !updated {
		return "account configuration changed concurrently; skipped stale write", nil
	}
	message := fmt.Sprintf("%s控制实例 [%s]：%s", source, masked(account.AccessKeyID), action)
	_ = e.store.AddLog(ctx, "audit", message)
	return message, nil
}

// rotateIP 执行一次公网 IP 更换（仅能力矩阵 ip_rotate 为真的厂商）。
//
// 与手工控制同样持账号锁，避免与定时开关机 / 保活互相踩踏。
func (e *Engine) rotateIP(ctx context.Context, accountID int64) (string, error) {
	lock := e.accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	account, err := e.store.GetAccount(ctx, accountID)
	if err != nil {
		return "", err
	}
	caps := provider.CapabilitiesForAccount(account)
	if !caps.IPRotate {
		return "", unsupportedError(account.Provider, "更换公网 IP")
	}
	client, err := e.clientFor(ctx, account)
	if err != nil {
		return "", err
	}
	if account.StaticIP {
		return "", errors.New("实例已绑定静态 IP，无法通过重启更换公网 IP")
	}
	if account.InstanceStatus != domain.StatusRunning {
		return "", errors.New("仅运行中的实例支持更换公网 IP")
	}
	secret, err := e.store.AccountSecret(ctx, accountID)
	if err != nil {
		return "", err
	}
	rotated, err := client.RotateIP(ctx, account, secret)
	if err != nil {
		return "", err
	}
	// 换 IP 后写回新地址；流量读数与状态由下一轮监控刷新。
	if rotated.NewIP != "" {
		updated, err := e.store.UpdatePublicIP(ctx, account.ID, account.Provider, account.AccessKeyID, account.RegionID, account.InstanceID, rotated.NewIP, time.Now().UTC())
		if err != nil {
			return "", err
		}
		if !updated {
			return "account configuration changed concurrently; skipped stale IP write", nil
		}
	}
	message := fmt.Sprintf("更换公网 IP [%s]：%s -> %s", masked(account.AccessKeyID), rotated.OldIP, rotated.NewIP)
	_ = e.store.AddLog(ctx, "audit", message)
	config, configErr := e.store.GetConfig(ctx)
	if configErr == nil {
		event := newEvent("rotate_ip", "公网 IP 已更换", message, account.ID, map[string]string{
			"账号": masked(account.AccessKeyID), "实例": account.InstanceID, "旧 IP": rotated.OldIP, "新 IP": rotated.NewIP,
		})
		_ = e.store.AddOutbox(ctx, event, notify.EnabledChannels(config))
	}
	return message, nil
}

func (e *Engine) accountLock(accountID int64) *sync.Mutex {
	value, _ := e.accountLocks.LoadOrStore(accountID, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func (e *Engine) refreshBilling(ctx context.Context, account domain.Account, secret string, now time.Time) error {
	// 能力闸门：不支持余额查询的厂商（如 AWS 光帆）不得发请求。
	if !provider.CapabilitiesForAccount(account).BalanceQuery {
		return unsupportedError(account.Provider, "账户余额查询")
	}
	client, err := e.clientFor(ctx, account)
	if err != nil {
		return err
	}
	cycle := now.Format("2006-01")
	setBillingError := func(err error) {
		_ = e.store.SetBillingCache(ctx, account.ID, "error", "", map[string]string{"message": err.Error()})
	}
	var balance domain.BillingBalance
	cached, _ := e.store.BillingCache(ctx, account.ID, "balance", "", 6*time.Hour, &balance)
	if !cached {
		value, err := client.GetAccountBalance(ctx, account, secret)
		if err != nil {
			setBillingError(err)
			return err
		}
		balance = value
		_ = e.store.SetBillingCache(ctx, account.ID, "balance", "", balance)
	}
	if account.InstanceID != "" {
		var bill domain.BillingBill
		cached, _ = e.store.BillingCache(ctx, account.ID, "instance_bill", cycle, 6*time.Hour, &bill)
		if !cached {
			value, err := client.GetInstanceBill(ctx, account, secret, cycle)
			if err != nil {
				setBillingError(err)
				return err
			}
			_ = e.store.SetBillingCache(ctx, account.ID, "instance_bill", cycle, value)
		}
	}
	_ = e.store.SetBillingCache(ctx, account.ID, "error", "", map[string]string{"message": ""})
	return nil
}

func (e *Engine) notificationWorker(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for {
				item, err := e.store.ClaimOutbox(ctx)
				if errors.Is(err, sql.ErrNoRows) {
					break
				}
				if err != nil {
					e.logger.Error("claim notification", "error", err)
					break
				}
				var event domain.NotificationEvent
				if err = json.Unmarshal([]byte(item.Payload), &event); err == nil {
					var config domain.Config
					config, err = e.store.GetConfig(ctx)
					if err == nil {
						sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
						err = e.notify.Send(sendCtx, item.Channel, event, config)
						cancel()
					}
				}
				if err != nil {
					_ = e.store.FailOutbox(ctx, item, err)
					continue
				}
				_ = e.store.CompleteOutbox(ctx, item.ID)
			}
		}
	}
}

func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func dueWithin(now time.Time, hhmm string, window time.Duration) bool {
	parsed, err := parseClockTime(hhmm)
	if err != nil {
		return false
	}
	target := time.Date(now.Year(), now.Month(), now.Day(), parsed.Hour(), parsed.Minute(), 0, 0, now.Location())
	delta := now.Sub(target)
	return delta >= 0 && delta <= window
}

func parseClockTime(value string) (time.Time, error) {
	value = strings.TrimSpace(strings.ReplaceAll(value, "：", ":"))
	if value == "24:00" {
		return time.Date(0, time.January, 1, 0, 0, 0, 0, time.UTC), nil
	}
	return time.Parse("15:04", value)
}

func overnightSchedule(start, stop string) bool {
	startTime, startErr := parseClockTime(start)
	stopTime, stopErr := parseClockTime(stop)
	if startErr != nil || stopErr != nil {
		return false
	}
	return startTime.Hour()*60+startTime.Minute() >= stopTime.Hour()*60+stopTime.Minute()
}

// scheduleCycleDate identifies the date on which a schedule window started.
// For an overnight window, all times before today's start belong to yesterday's cycle.
func scheduleCycleDate(now time.Time, start, stop string) string {
	if overnightSchedule(start, stop) {
		startTime, err := parseClockTime(start)
		if err == nil && now.Hour()*60+now.Minute() < startTime.Hour()*60+startTime.Minute() {
			return now.AddDate(0, 0, -1).Format("2006-01-02")
		}
	}
	return now.Format("2006-01-02")
}

func compactDate(value string) string { return strings.ReplaceAll(value, "-", "") }

func scheduleTimeKey(value string) string {
	value = strings.TrimSpace(strings.ReplaceAll(value, "：", ":"))
	if value == "24:00" {
		return "00:00"
	}
	if parsed, err := time.Parse("15:04", value); err == nil {
		return parsed.Format("15:04")
	}
	return value
}

func scheduleActionKey(account domain.Account, cycleDate, action string) string {
	configuredTime := account.StartTime
	if action == "stop" {
		configuredTime = account.StopTime
	}
	return fmt.Sprintf("schedule:%d:%s:%s:%s", account.ID, compactDate(cycleDate), action, scheduleTimeKey(configuredTime))
}

func dailyReportKey(account domain.Account, cycleDate string) string {
	configuredTime := account.DailyReportTime
	if usesSimpleSchedule(account) {
		configuredTime = account.StopTime
		if configuredTime == "" {
			configuredTime = "23:30"
		}
	} else if configuredTime == "" {
		configuredTime = "00:00"
	}
	return fmt.Sprintf("daily_report:%d:%s:%s", account.ID, compactDate(cycleDate), scheduleTimeKey(configuredTime))
}

func inKeepAliveWindow(account domain.Account, now time.Time) bool {
	if !account.ScheduleEnabled {
		return true
	}
	if usesSimpleSchedule(account) {
		return inTimeRange(now.Format("15:04"), account.StartTime, account.StopTime)
	}
	return scheduler.InRunningWindow(account.StartCron, account.StopCron, now)
}

func usesSimpleSchedule(account domain.Account) bool {
	if !account.ScheduleEnabled {
		return false
	}
	if account.ScheduleMode == "simple" {
		return true
	}
	return account.ScheduleMode != "advanced" && account.StartCron == "" && account.StopCron == ""
}

func scheduledStopSnapshotReady(snap store.TrafficSnapshot, configuredStop string) bool {
	if snap.StopTraffic < 0 {
		return false
	}
	actual, actualErr := parseClockTime(snap.StopTime)
	target, targetErr := parseClockTime(configuredStop)
	if actualErr != nil || targetErr != nil {
		return false
	}
	actualMinute := actual.Hour()*60 + actual.Minute()
	targetMinute := target.Hour()*60 + target.Minute()
	delta := (actualMinute - targetMinute + 24*60) % (24 * 60)
	return delta <= 10
}

func inTimeRange(current, start, end string) bool {
	if start == "" || end == "" {
		return false
	}
	if start < end {
		return current >= start && current < end
	}
	return current >= start || current < end
}

func transient(status string) bool {
	return status == domain.StatusStarting || status == domain.StatusStopping || status == "Pending" || status == domain.StatusUnknown
}

func usagePercent(traffic, maxTraffic float64) float64 {
	traffic = finiteTrafficValue(traffic)
	maxTraffic = finiteTrafficValue(maxTraffic)
	if maxTraffic <= 0 {
		return 0
	}
	pct := (traffic / maxTraffic) * 100
	if math.IsInf(pct, 1) {
		return math.MaxFloat64
	}
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		return 0
	}
	return roundTwoDecimals(pct)
}

func masked(accessKeyID string) string {
	if len(accessKeyID) <= 7 {
		return accessKeyID + "***"
	}
	return accessKeyID[:7] + "***"
}

func newEvent(eventType, title, summary string, accountID int64, fields map[string]string) domain.NotificationEvent {
	id, _ := security.NewToken(18)
	return domain.NotificationEvent{ID: id, Type: eventType, Title: title, Summary: summary, AccountID: accountID, Fields: fields, CreatedAt: time.Now().UTC()}
}

func (e *Engine) Summary(ctx context.Context) ([]domain.AccountSummary, time.Time, error) {
	config, err := e.store.GetConfig(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	lastRun, err := e.store.LastMonitorRun(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	result := make([]domain.AccountSummary, 0, len(config.Accounts))
	for _, account := range config.Accounts {
		enabled, enErr := e.IsProviderEnabled(ctx, account.Provider)
		if enErr != nil {
			return nil, time.Time{}, enErr
		}
		extDisabled := !enabled
		mode := account.ScheduleMode
		if mode == "" {
			mode = "simple"
			if account.StartCron != "" || account.StopCron != "" {
				mode = "advanced"
			}
		}
		quota := effectiveQuota(account)
		percentage := usagePercent(account.TrafficUsed, quota)
		item := domain.AccountSummary{
			ID: account.ID, Provider: provider.NormalizeProvider(account.Provider), Capabilities: provider.CapabilitiesForAccount(account),
			Account: masked(account.AccessKeyID), TrafficScope: provider.TrafficScopeKey(account), Remark: account.Remark, Region: account.RegionID, RegionName: provider.RegionName(account.Provider, account.RegionID),
			FlowTotal: finiteTrafficValue(quota), FlowUsed: roundTwoDecimals(account.TrafficUsed),
			TrafficIn: roundTwoDecimals(account.TrafficIn), TrafficOut: roundTwoDecimals(account.TrafficOut), StaticIP: account.StaticIP,
			Percentage: percentage, Threshold: config.TrafficThreshold,
			OverThreshold: percentage >= float64(config.TrafficThreshold), InstanceStatus: account.InstanceStatus, PublicIP: account.PublicIP, PublicIPv6: account.PublicIPv6, OSName: account.OSName, OSDetected: account.OSDetected, LastUpdated: account.UpdatedAt,
			Stale:             extDisabled || account.UpdatedAt.IsZero() || time.Since(account.UpdatedAt) > time.Duration(max(config.APIInterval*2, 180))*time.Second,
			ExtensionDisabled: extDisabled,
			KeepAlive:         account.KeepAlive, ShutdownMode: account.ShutdownMode, ScheduleEnabled: account.ScheduleEnabled, ScheduleMode: mode, StartTime: account.StartTime, StopTime: account.StopTime, DailyReport: account.DailyReport, DailyReportTime: account.DailyReportTime,
		}
		if !account.PublicIPUpdatedAt.IsZero() {
			ipUpdatedAt := account.PublicIPUpdatedAt
			item.IPUpdatedAt = &ipUpdatedAt
		}
		// 账单与余额：仅启用且 balance_query 为真的厂商展示（阿里云）。
		if !extDisabled && config.EnableBilling && item.Capabilities.BalanceQuery {
			var billingError struct {
				Message string `json:"message"`
			}
			if ok, _ := e.store.BillingCache(ctx, account.ID, "error", "", 7*24*time.Hour, &billingError); ok {
				item.BillingError = strings.TrimSpace(billingError.Message)
			}
			var balance domain.BillingBalance
			if ok, _ := e.store.BillingCache(ctx, account.ID, "balance", "", 7*24*time.Hour, &balance); ok {
				item.Balance, item.Currency = &balance.Amount, balance.Currency
			}
			var bill domain.BillingBill
			if ok, _ := e.store.BillingCache(ctx, account.ID, "instance_bill", time.Now().Format("2006-01"), 7*24*time.Hour, &bill); ok {
				item.MonthlyCost = &bill.TotalCost
			}
		}
		result = append(result, item)
	}
	annotateMonitoredPools(config.Accounts, result)
	return result, lastRun, nil
}

func normalizePoolBundle(bundleID string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(bundleID)), "_ipv6_", "_")
}

func formatPoolTraffic(gb float64) string {
	gb = finiteTrafficValue(gb)
	if gb < 0 {
		gb = 0
	}
	if gb >= 1024 {
		return fmt.Sprintf("%.2f TB", gb/1024)
	}
	return fmt.Sprintf("%.2f GB", gb)
}

// annotateMonitoredPools 为已接入的同区同套餐 AWS 光帆实例填充合计展示标签。
// 分组键仅在内存中使用真实 (AccessKeyID, RegionID, 归一化 BundleID)，真实 AK 不得出现在输出中。
func annotateMonitoredPools(accounts []domain.Account, summaries []domain.AccountSummary) {
	if len(accounts) != len(summaries) {
		return
	}
	type poolKey struct {
		accessKeyID string
		regionID    string
		bundle      string
	}
	type poolMember struct {
		flowUsed  float64
		flowTotal float64
		updatedAt time.Time
	}
	type poolGroup struct {
		indices    []int
		byInstance map[string]poolMember
	}
	groups := make(map[poolKey]*poolGroup)
	for i, account := range accounts {
		summary := summaries[i]
		if provider.NormalizeProvider(account.Provider) != domain.ProviderAWSLightsail {
			continue
		}
		if summary.ExtensionDisabled || summary.Stale {
			continue
		}
		bundle := normalizePoolBundle(account.BundleID)
		ak := strings.TrimSpace(account.AccessKeyID)
		region := strings.ToLower(strings.TrimSpace(account.RegionID))
		instanceID := strings.TrimSpace(account.InstanceID)
		if bundle == "" || ak == "" || region == "" || instanceID == "" {
			continue
		}
		key := poolKey{accessKeyID: ak, regionID: region, bundle: bundle}
		group := groups[key]
		if group == nil {
			group = &poolGroup{byInstance: make(map[string]poolMember)}
			groups[key] = group
		}
		group.indices = append(group.indices, i)
		candidate := poolMember{
			flowUsed:  finiteTrafficValue(summary.FlowUsed),
			flowTotal: finiteTrafficValue(summary.FlowTotal),
			updatedAt: summary.LastUpdated,
		}
		prev, exists := group.byInstance[instanceID]
		if !exists || candidate.updatedAt.After(prev.updatedAt) || (candidate.updatedAt.Equal(prev.updatedAt) && candidate.flowUsed > prev.flowUsed) {
			group.byInstance[instanceID] = candidate
		}
	}
	for _, group := range groups {
		if len(group.byInstance) < 2 {
			continue
		}
		var totalUsed, totalQuota float64
		for _, member := range group.byInstance {
			totalUsed = safeAddTraffic(totalUsed, member.flowUsed)
			totalQuota = safeAddTraffic(totalQuota, member.flowTotal)
		}
		label := fmt.Sprintf("同区同套餐 · 已接入 %d 台合计 %s / %s", len(group.byInstance), formatPoolTraffic(totalUsed), formatPoolTraffic(totalQuota))
		for _, idx := range group.indices {
			summaries[idx].MonitoredPool = label
		}
	}
}

func finiteTrafficValue(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func roundTwoDecimals(v float64) float64 {
	v = finiteTrafficValue(v)
	rounded := math.Round(v*100) / 100
	if math.IsNaN(rounded) || math.IsInf(rounded, 0) {
		return v
	}
	return rounded
}

func roundThreeDecimals(v float64) float64 {
	v = finiteTrafficValue(v)
	rounded := math.Round(v*1000) / 1000
	if math.IsNaN(rounded) || math.IsInf(rounded, 0) {
		return v
	}
	return rounded
}

func safeAddTraffic(a, b float64) float64 {
	sum := finiteTrafficValue(a) + finiteTrafficValue(b)
	if math.IsInf(sum, 1) {
		return math.MaxFloat64
	}
	if math.IsInf(sum, -1) || math.IsNaN(sum) {
		return 0
	}
	return sum
}

// AggregateTraffic sums used and total CDT traffic deduplicated by shared account+region class scope.
func AggregateTraffic(accounts []domain.AccountSummary) (totalUsed, totalQuota float64) {
	return AggregateTrafficAt(accounts, time.Time{})
}

// AggregateTrafficAt behaves like AggregateTraffic, but when maxValidTime is non-zero it
// demotes future-dated timestamps (e.g., from host clock rollback) below valid non-future samples.
func AggregateTrafficAt(accounts []domain.AccountSummary, maxValidTime time.Time) (totalUsed, totalQuota float64) {
	type poolAgg struct {
		used      float64
		quota     float64
		updatedAt time.Time
		timeRank  int // 0=unset/zero, 1=future-skewed, 2=valid non-future
	}
	classifyTime := func(ts time.Time) int {
		if ts.IsZero() || ts.Unix() <= 0 {
			return 0
		}
		if !maxValidTime.IsZero() && ts.After(maxValidTime) {
			return 1
		}
		return 2
	}
	byScope := make(map[string]poolAgg, len(accounts))
	order := make([]string, 0, len(accounts))
	for _, a := range accounts {
		if a.ExtensionDisabled {
			continue
		}
		flowUsed := finiteTrafficValue(a.FlowUsed)
		flowTotal := finiteTrafficValue(a.FlowTotal)
		scope := strings.TrimSpace(a.TrafficScope)
		if scope == "" {
			scope = fmt.Sprintf("account:%d", a.ID)
		}
		rank := classifyTime(a.LastUpdated)
		prev, seen := byScope[scope]
		if !seen {
			order = append(order, scope)
			byScope[scope] = poolAgg{
				used:      flowUsed,
				quota:     flowTotal,
				updatedAt: a.LastUpdated,
				timeRank:  rank,
			}
			continue
		}
		if flowTotal > prev.quota {
			prev.quota = flowTotal
		}
		switch {
		case rank > prev.timeRank:
			prev.used = flowUsed
			prev.updatedAt = a.LastUpdated
			prev.timeRank = rank
		case rank == prev.timeRank && rank > 0:
			if a.LastUpdated.After(prev.updatedAt) {
				prev.used = flowUsed
				prev.updatedAt = a.LastUpdated
			} else if a.LastUpdated.Equal(prev.updatedAt) && flowUsed > prev.used {
				prev.used = flowUsed
			}
		case rank == 0 && prev.timeRank == 0 && flowUsed > prev.used:
			prev.used = flowUsed
		}
		byScope[scope] = prev
	}
	for _, scope := range order {
		agg := byScope[scope]
		totalUsed = safeAddTraffic(totalUsed, agg.used)
		totalQuota = safeAddTraffic(totalQuota, agg.quota)
	}
	return roundTwoDecimals(totalUsed), roundTwoDecimals(totalQuota)
}

func ParseControlPayload(action, source string) string {
	payload, _ := json.Marshal(map[string]string{"action": strings.ToLower(action), "source": source})
	return string(payload)
}

func ParseNotifyPayload(channel string) string {
	payload, _ := json.Marshal(map[string]string{"channel": channel})
	return string(payload)
}

func JobUniqueKey(jobType string, accountID int64, suffix string) string {
	return jobType + ":" + strconv.FormatInt(accountID, 10) + ":" + suffix
}

func (e *Engine) checkDailyReport(ctx context.Context, now time.Time) {
	config, err := e.store.GetConfig(ctx)
	if err != nil || !config.EnableDailyReport {
		return
	}
	location, err := time.LoadLocation(config.Timezone)
	if err != nil {
		location = time.FixedZone("CST", 8*3600)
	}
	localNow := now.In(location)
	unscheduledGroups := make(map[string][]domain.Account)

	for _, acc := range config.Accounts {
		enabled, enErr := e.IsProviderEnabled(ctx, acc.Provider)
		if enErr != nil {
			e.logger.Warn("daily report skipped provider check failed", "provider", acc.Provider, "error", enErr)
			continue
		}
		if !enabled {
			continue
		}
		if acc.DailyReport != nil && !*acc.DailyReport {
			continue
		}
		if !usesSimpleSchedule(acc) {
			targetTime := acc.DailyReportTime
			if targetTime == "" {
				targetTime = "00:00"
			}
			targetTime = scheduleTimeKey(targetTime)
			unscheduledGroups[targetTime] = append(unscheduledGroups[targetTime], acc)
			continue
		}
		targetTime := acc.StopTime
		if targetTime == "" {
			targetTime = "23:30"
		}
		if !dueWithin(localNow, targetTime, 10*time.Minute) {
			continue
		}
		cycleDate := scheduleCycleDate(localNow, acc.StartTime, acc.StopTime)
		// The stop monitor writes this snapshot after its final traffic
		// query. It normally queues the report too; this recovers a crash
		// between the snapshot write and the enqueue.
		snap, err := e.store.GetTrafficSnapshot(ctx, acc.ID, cycleDate)
		if err != nil || !scheduledStopSnapshotReady(snap, targetTime) {
			continue
		}
		key := dailyReportKey(acc, compactDate(cycleDate))
		fresh, err := e.store.RecordActionEvent(ctx, key, acc.ID, "daily_report", "attempting", "")
		if err != nil || !fresh {
			continue
		}
		payload, _ := json.Marshal(map[string]any{"force": false, "account_id": acc.ID})
		if _, err = e.Enqueue(ctx, JobDailyReport, acc.ID, string(payload), key); err != nil {
			_ = e.store.DeleteActionEvent(ctx, key)
		}
	}

	groupTimes := make([]string, 0, len(unscheduledGroups))
	for targetTime := range unscheduledGroups {
		groupTimes = append(groupTimes, targetTime)
	}
	slices.Sort(groupTimes)
	for _, targetTime := range groupTimes {
		if !dueWithin(localNow, targetTime, 10*time.Minute) {
			continue
		}
		dateKey := localNow.Format("20060102")
		var freshAccounts []domain.Account
		var claimErr error
		for _, acc := range unscheduledGroups[targetTime] {
			key := dailyReportKey(acc, dateKey)
			fresh, err := e.store.RecordActionEvent(ctx, key, acc.ID, "daily_report", "attempting", "")
			if err != nil {
				claimErr = err
				break
			}
			if fresh {
				freshAccounts = append(freshAccounts, acc)
			}
		}
		if claimErr != nil {
			for _, acc := range freshAccounts {
				_ = e.store.DeleteActionEvent(ctx, dailyReportKey(acc, dateKey))
			}
			continue
		}
		if len(freshAccounts) == 0 {
			continue
		}
		if len(freshAccounts) == 1 {
			acc := freshAccounts[0]
			key := dailyReportKey(acc, dateKey)
			payload, _ := json.Marshal(map[string]any{"force": false, "account_id": acc.ID})
			if _, err := e.Enqueue(ctx, JobDailyReport, acc.ID, string(payload), key); err != nil {
				_ = e.store.DeleteActionEvent(ctx, key)
			}
			continue
		}

		key := fmt.Sprintf("daily_report:group:%s:%s", dateKey, targetTime)
		accountIDs := make([]int64, 0, len(freshAccounts))
		for _, acc := range freshAccounts {
			accountIDs = append(accountIDs, acc.ID)
			key += ":" + strconv.FormatInt(acc.ID, 10)
		}
		payload, _ := json.Marshal(map[string]any{"force": false, "account_ids": accountIDs, "report_date": localNow.Format("2006-01-02")})
		if _, err := e.Enqueue(ctx, JobDailyReport, 0, string(payload), key); err != nil {
			for _, acc := range freshAccounts {
				_ = e.store.DeleteActionEvent(ctx, dailyReportKey(acc, dateKey))
			}
		}
	}
}

func (e *Engine) EnqueueDailyReportForAccount(ctx context.Context, force bool, accountID int64) (domain.Job, error) {
	uniqueKey := ""
	if !force {
		minute := time.Now().UTC().Format("200601021504")
		uniqueKey = fmt.Sprintf("daily_report:%d:%s", accountID, minute)
	}
	payload, _ := json.Marshal(map[string]any{"force": force, "account_id": accountID})
	return e.Enqueue(ctx, JobDailyReport, accountID, string(payload), uniqueKey)
}

func (e *Engine) EnqueueDailyReport(ctx context.Context, force bool) (domain.Job, error) {
	return e.EnqueueDailyReportForAccount(ctx, force, 0)
}

func (e *Engine) findStartTrafficFor24Hours(ctx context.Context, accountID int64, now time.Time) float64 {
	return e.findStartTrafficFor24HoursBaseline(ctx, accountID, now).Traffic
}

func (e *Engine) findStartTrafficFor24HoursBaseline(ctx context.Context, accountID int64, now time.Time) store.TrafficBaseline {
	if base := e.store.Traffic24HoursAgoBaseline(ctx, accountID, now); base.Tier > 0 {
		return base
	}
	if base := e.store.EarliestTrafficSinceBaseline(ctx, accountID, now.Add(-24*time.Hour).Unix()); base.Tier > 0 {
		return base
	}
	return store.TrafficBaseline{}
}

func (e *Engine) findStartTrafficForSchedule(ctx context.Context, accountID int64, now time.Time, startTime, stopTime string) float64 {
	return e.findStartTrafficForScheduleBaseline(ctx, accountID, now, startTime, stopTime).Traffic
}

func (e *Engine) findStartTrafficForScheduleBaseline(ctx context.Context, accountID int64, now time.Time, startTime, stopTime string) store.TrafficBaseline {
	parsed, err := parseClockTime(startTime)
	if err != nil {
		return e.findStartTrafficFor24HoursBaseline(ctx, accountID, now)
	}
	date := now
	if overnightSchedule(startTime, stopTime) && now.Hour()*60+now.Minute() < parsed.Hour()*60+parsed.Minute() {
		date = now.AddDate(0, 0, -1)
	}
	target := time.Date(date.Year(), date.Month(), date.Day(), parsed.Hour(), parsed.Minute(), 0, 0, now.Location())
	if base := e.store.TrafficAroundTimeBaseline(ctx, accountID, target); base.Tier > 0 {
		return base
	}
	return e.findStartTrafficFor24HoursBaseline(ctx, accountID, now)
}

func formatTrafficGB(gb float64) string {
	if gb < 0 {
		return "0.00 GB"
	}
	if gb < 1.0 && gb > 0 {
		rounded3 := math.Round(gb*1000) / 1000
		if math.Abs(rounded3-math.Round(gb*100)/100) > 1e-4 {
			return fmt.Sprintf("%.3f GB", rounded3)
		}
	}
	return fmt.Sprintf("%.2f GB", gb)
}

func (e *Engine) calculateInstanceConsumption(ctx context.Context, acc domain.Account, now time.Time, dateStr string, force bool) (float64, string) {
	detail := e.calculateInstanceConsumptionDetail(ctx, acc, now, dateStr, force)
	return detail.consumed, detail.periodDesc
}

type consumptionDetail struct {
	consumed       float64
	periodDesc     string
	baselineTier   int
	baselineOffset int64
}

func (e *Engine) calculateInstanceConsumptionDetail(ctx context.Context, acc domain.Account, now time.Time, dateStr string, force bool) consumptionDetail {
	if usesSimpleSchedule(acc) && !force {
		dateStr = scheduleCycleDate(now, acc.StartTime, acc.StopTime)
	}
	snap := store.TrafficSnapshot{StartTraffic: -1, StopTraffic: -1}
	if stored, err := e.store.GetTrafficSnapshot(ctx, acc.ID, dateStr); err == nil {
		snap = stored
	} else if !errors.Is(err, sql.ErrNoRows) {
		_ = e.store.AddLog(ctx, "error", fmt.Sprintf("日报快照读取失败 [%s]: %v", masked(acc.AccessKeyID), err))
	}
	consumed := 0.0
	periodDesc := ""
	var base store.TrafficBaseline
	if force {
		periodDesc = "测试推送（前24小时）"
		base = e.findStartTrafficFor24HoursBaseline(ctx, acc.ID, now)
		consumed = acc.TrafficUsed - base.Traffic
	} else if usesSimpleSchedule(acc) {
		periodDesc = fmt.Sprintf("定时时段 (%s ~ %s)", acc.StartTime, acc.StopTime)
		if snap.StartTraffic >= 0 {
			base = store.TrafficBaseline{Traffic: snap.StartTraffic, Tier: 4}
		} else {
			base = e.findStartTrafficForScheduleBaseline(ctx, acc.ID, now, acc.StartTime, acc.StopTime)
		}
		if snap.StopTraffic >= 0 {
			consumed = snap.StopTraffic - base.Traffic
			if snap.StartTraffic >= 0 {
				base.Tier = 5
			}
		} else {
			consumed = acc.TrafficUsed - base.Traffic
		}
	} else {
		periodDesc = "前24小时运行"
		base = e.findStartTrafficFor24HoursBaseline(ctx, acc.ID, now)
		consumed = acc.TrafficUsed - base.Traffic
	}
	if acc.TrafficUsed < 0 {
		consumed = 0
	}
	if consumed < 0 {
		if now.Day() == 1 || now.Day() == 2 {
			consumed = acc.TrafficUsed
		} else {
			consumed = 0
		}
	}
	consumed = roundThreeDecimals(consumed)
	return consumptionDetail{
		consumed:       consumed,
		periodDesc:     periodDesc,
		baselineTier:   base.Tier,
		baselineOffset: base.OffsetSec,
	}
}

// validateDailyLedger 防退化：已落账的日期不得在新一轮读数里消失（包括整月 metricData 异常返回空）。
// AWS 的日粒度指标偶尔会丢掉某一天；调用方按返回的日期重算累计值，丢一天会让本月总量变小。
func (e *Engine) validateDailyLedger(ctx context.Context, account domain.Account, reading domain.UsageReading) error {
	if provider.CapabilitiesForAccount(account).QuotaScope != "instance" && len(reading.Daily) == 0 {
		return nil
	}
	monthStart := provider.BillingMonthStart(account.Provider, reading.At)
	known, knownErr := e.store.DailyDayKeys(ctx, account.ID, monthStart, monthStart.AddDate(0, 1, 0))
	if knownErr != nil || len(known) == 0 {
		return nil
	}
	incoming := make(map[int64]bool, len(reading.Daily))
	for _, point := range reading.Daily {
		incoming[point.At.UTC().Truncate(24*time.Hour).Unix()] = true
	}
	for day := range known {
		if !incoming[day] {
			return fmt.Errorf("%s 已上报的日流量指标缺失，保留上次数据", time.Unix(day, 0).UTC().Format("2006-01-02"))
		}
	}
	return nil
}

// Refresh the persisted traffic value before building a report. Standalone
// reports may be queued before the regular monitor cycle, so the stored value
// may still be an older sample.
func (e *Engine) refreshTrafficForReport(ctx context.Context, account domain.Account, now time.Time, maxAge time.Duration) (domain.Account, error) {
	enabled, enErr := e.IsProviderEnabled(ctx, account.Provider)
	if enErr != nil {
		return account, enErr
	}
	if !enabled {
		return account, fmt.Errorf("%w: %s 扩展已停用", provider.ErrDisabled, provider.DisplayName(account.Provider))
	}
	if e.providers == nil {
		return account, nil
	}
	client, err := e.clientFor(ctx, account)
	if err != nil {
		return account, err
	}
	if maxAge < 0 {
		maxAge = 10 * time.Minute
	}
	wallNow := time.Now()
	if account.TrafficUsed > 0 && !account.UpdatedAt.IsZero() && provider.SameBillingMonth(account.Provider, account.UpdatedAt, wallNow) {
		age := time.Since(account.UpdatedAt)
		if age >= 0 && age < maxAge {
			return account, nil
		}
	}
	lock := e.accountLock(account.ID)
	lock.Lock()
	defer lock.Unlock()
	// A monitor job may have refreshed the account while this report waited
	// for its per-account lock.
	latest, err := e.store.GetAccount(ctx, account.ID)
	if err == nil {
		enabled, enErr = e.IsProviderEnabled(ctx, latest.Provider)
		if enErr != nil {
			return latest, enErr
		}
		if !enabled {
			return latest, fmt.Errorf("%w: %s 扩展已停用", provider.ErrDisabled, provider.DisplayName(latest.Provider))
		}
	}
	wallNow = time.Now()
	if err == nil && latest.TrafficUsed > 0 && !latest.UpdatedAt.IsZero() && provider.SameBillingMonth(latest.Provider, latest.UpdatedAt, wallNow) {
		age := time.Since(latest.UpdatedAt)
		if age >= 0 && age < maxAge {
			return latest, nil
		}
	}

	clearStaleMonth := func(a domain.Account) domain.Account {
		if !a.UpdatedAt.IsZero() && !provider.SameBillingMonth(a.Provider, a.UpdatedAt, time.Now()) {
			a.TrafficUsed = 0
			a.UpdatedAt = time.Time{}
		}
		return a
	}
	secret, err := e.store.AccountSecret(ctx, account.ID)
	if err != nil {
		return clearStaleMonth(account), err
	}
	reqStartedAt := time.Now().UTC()
	reading, err := client.GetUsage(ctx, account, secret, provider.UsageOptions{})
	var traffic float64
	if err == nil {
		traffic = reading.UsedGB
		if reading.At.IsZero() {
			reading.At = reqStartedAt
		} else {
			reqStartedAt = reading.At
		}
		if !provider.SameBillingMonth(account.Provider, reqStartedAt, time.Now()) {
			err = errors.New("流量样本来自上一个账期月")
		} else if ledgerErr := e.validateDailyLedger(ctx, account, reading); ledgerErr != nil {
			err = ledgerErr
		}
	}
	if err != nil {
		_ = e.store.AddLog(ctx, "error", fmt.Sprintf("日报流量查询失败 [%s]: %v", masked(account.AccessKeyID), err))
		return clearStaleMonth(account), err
	}
	updated, err := e.store.UpdateTrafficForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, reqStartedAt)
	if err != nil {
		return clearStaleMonth(account), err
	}
	if !updated {
		if current, getErr := e.store.GetAccount(ctx, account.ID); getErr == nil {
			return clearStaleMonth(current), nil
		}
		return clearStaleMonth(account), nil
	}
	if provider.CapabilitiesForAccount(account).QuotaScope == "instance" {
		_, _ = e.store.AddTrafficHourlyForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, now)
	} else {
		_, _ = e.store.AddTrafficStatsForAccount(ctx, account.ID, account.AccessKeyID, account.RegionID, account.InstanceID, traffic, now)
	}
	account.TrafficUsed = traffic
	account.UpdatedAt = reqStartedAt
	return account, nil
}

func (e *Engine) refreshTrafficForDailyReport(ctx context.Context, account domain.Account, now time.Time, maxAge time.Duration, force bool) (domain.Account, error) {
	if usesSimpleSchedule(account) && !force {
		cycleDate := scheduleCycleDate(now, account.StartTime, account.StopTime)
		snap, err := e.store.GetTrafficSnapshot(ctx, account.ID, cycleDate)
		if err != nil || snap.StopTraffic < 0 {
			// A missing stop sample may mean the shutdown query failed. Retry the
			// provider even when an earlier account sample is still cache-fresh.
			maxAge = 0
		}
	}
	return e.refreshTrafficForReport(ctx, account, now, maxAge)
}

type instanceReportItem struct {
	account        domain.Account
	consumed       float64
	periodDesc     string
	baselineTier   int
	baselineOffset int64
	monthlyCost    *float64
	balance        *float64
	currency       string
}

type reportWindowAgg struct {
	consumed       float64
	baselineTier   int
	baselineOffset int64
	updatedAt      time.Time
	timeRank       int
	isFresh        bool
}

func classifyReportTime(ts, maxValidTime time.Time) int {
	if ts.IsZero() || ts.Unix() <= 0 {
		return 0
	}
	if !maxValidTime.IsZero() && ts.After(maxValidTime) {
		return 1
	}
	return 2
}

// betterPoolReportSample uses a strict lexicographical order on (timeRank, isFresh,
// baselineTier, -baselineOffset, updatedAt, consumed) so winner selection is associative
// and independent of account iteration order.
func betterPoolReportSample(cand, prev reportWindowAgg) bool {
	if cand.timeRank != prev.timeRank {
		return cand.timeRank > prev.timeRank
	}
	if cand.isFresh != prev.isFresh {
		return cand.isFresh
	}
	if cand.baselineTier != prev.baselineTier {
		return cand.baselineTier > prev.baselineTier
	}
	if cand.baselineTier > 0 && cand.baselineOffset != prev.baselineOffset {
		return cand.baselineOffset < prev.baselineOffset
	}
	if cand.timeRank > 0 && !cand.updatedAt.Equal(prev.updatedAt) {
		return cand.updatedAt.After(prev.updatedAt)
	}
	return cand.consumed > prev.consumed
}

func (e *Engine) generateAndSendDailyReport(ctx context.Context, force bool, targetAccountID ...int64) (string, error) {
	var targetID int64
	if len(targetAccountID) > 0 {
		targetID = targetAccountID[0]
	}
	return e.generateAndSendDailyReportSelected(ctx, force, targetID, nil, "", "")
}

func (e *Engine) generateAndSendDailyReportForAccounts(ctx context.Context, accountIDs []int64, reportDate, jobID string) (string, error) {
	if len(accountIDs) == 0 {
		return "", errors.New("daily report group has no accounts")
	}
	return e.generateAndSendDailyReportSelected(ctx, false, 0, accountIDs, reportDate, jobID)
}

func (e *Engine) generateAndSendDailyReportSelected(ctx context.Context, force bool, targetID int64, accountIDs []int64, reportDate, jobID string, notificationPreview ...*domain.NotificationConfig) (string, error) {
	config, err := e.store.GetConfig(ctx)
	if err != nil {
		return "", err
	}
	preview := len(notificationPreview) > 0 && notificationPreview[0] != nil
	if preview {
		for _, channel := range []string{"email", "telegram", "webhook", "wxpusher"} {
			config = applyNotificationPreview(config, channel, *notificationPreview[0])
		}
	}
	if !force && !config.EnableDailyReport {
		return "daily report disabled", nil
	}
	location, err := time.LoadLocation(config.Timezone)
	if err != nil {
		location = time.FixedZone("CST", 8*3600)
	}
	now := time.Now().In(location)
	dateStr := now.Format("2006-01-02")
	if parsed, parseErr := time.Parse("2006-01-02", reportDate); parseErr == nil && parsed.Format("2006-01-02") == reportDate {
		dateStr = reportDate
	}

	var selected map[int64]bool
	if accountIDs != nil {
		selected = make(map[int64]bool, len(accountIDs))
		for _, id := range accountIDs {
			selected[id] = true
		}
		remaining := 0
		for _, acc := range config.Accounts {
			if selected[acc.ID] && !usesSimpleSchedule(acc) && (acc.DailyReport == nil || *acc.DailyReport) {
				enabled, enErr := e.IsProviderEnabled(ctx, acc.Provider)
				if enErr != nil {
					return "", enErr
				}
				if !enabled {
					continue
				}
				targetID = acc.ID
				remaining++
			}
		}
		if remaining != 1 {
			targetID = 0
		}
	}

	if targetID > 0 {
		var targetAcc *domain.Account
		for i := range config.Accounts {
			if config.Accounts[i].ID == targetID {
				targetAcc = &config.Accounts[i]
				break
			}
		}
		if targetAcc == nil {
			return "account not found", nil
		}
		enabled, enErr := e.IsProviderEnabled(ctx, targetAcc.Provider)
		if enErr != nil {
			return "", enErr
		}
		if !enabled {
			return "", fmt.Errorf("%w: %s 扩展已停用，无法生成该实例日报", provider.ErrDisabled, provider.DisplayName(targetAcc.Provider))
		}
		if !force && targetAcc.DailyReport != nil && !*targetAcc.DailyReport {
			return "daily report disabled for this account", nil
		}
		refreshed, refreshErr := e.refreshTrafficForDailyReport(ctx, *targetAcc, now, time.Duration(config.APIInterval)*time.Second, force)
		if refreshErr != nil && (errors.Is(refreshErr, provider.ErrDisabled) || (usesSimpleSchedule(*targetAcc) && !force)) {
			return "", fmt.Errorf("refresh scheduled report traffic: %w", refreshErr)
		}
		*targetAcc = refreshed

		consumed, periodDesc := e.calculateInstanceConsumption(ctx, *targetAcc, now, dateStr, force)
		instName := targetAcc.Remark
		if instName == "" {
			instName = targetAcc.InstanceID
		}
		if instName == "" {
			instName = masked(targetAcc.AccessKeyID)
		}

		currency := "¥"
		if targetAcc.SiteType == "international" {
			currency = "$"
		}
		var monthlyCost *float64
		var balance *float64
		showBilling := config.EnableBilling && provider.CapabilitiesForAccount(*targetAcc).BalanceQuery
		if showBilling {
			var bal domain.BillingBalance
			if ok, _ := e.store.BillingCache(ctx, targetAcc.ID, "balance", "", 7*24*time.Hour, &bal); ok {
				val := bal.Amount
				balance = &val
				if bal.Currency == "USD" {
					currency = "$"
				}
			}
			var bill domain.BillingBill
			if ok, _ := e.store.BillingCache(ctx, targetAcc.ID, "instance_bill", now.Format("2006-01"), 7*24*time.Hour, &bill); ok {
				val := bill.TotalCost
				monthlyCost = &val
			}
		}

		quota := effectiveQuota(*targetAcc)
		var sb strings.Builder
		sb.WriteString("【CDT Monitor · 实例流量与账单日报】\n")
		sb.WriteString(fmt.Sprintf("📅 统计日期：%s (%s)\n", dateStr, config.Timezone))
		sb.WriteString(fmt.Sprintf("🖥️ 实例名称：%s (%s / %s)\n", instName, provider.RegionName(targetAcc.Provider, targetAcc.RegionID), masked(targetAcc.AccessKeyID)))
		sb.WriteString(fmt.Sprintf("⏱️ 运行模式：%s\n", periodDesc))
		sb.WriteString(fmt.Sprintf("📊 消耗流量：%s\n", formatTrafficGB(consumed)))
		sb.WriteString(fmt.Sprintf("📈 当月累计：%s / %.0f GB (%.2f%%)\n", formatTrafficGB(targetAcc.TrafficUsed), quota, usagePercent(targetAcc.TrafficUsed, quota)))
		if showBilling {
			costText := "待同步"
			if monthlyCost != nil {
				costText = fmt.Sprintf("%s%.2f", currency, *monthlyCost)
			}
			balText := "待同步"
			if balance != nil {
				balText = fmt.Sprintf("%s%.2f", currency, *balance)
			}
			sb.WriteString(fmt.Sprintf("💰 当月产生费用：%s\n", costText))
			sb.WriteString(fmt.Sprintf("💳 账户可用余额：%s\n", balText))
		}

		fields := map[string]string{
			"统计日期": dateStr,
			"实例名称": instName,
			"运行模式": periodDesc,
			"消耗流量": formatTrafficGB(consumed),
			"当月累计": fmt.Sprintf("%s / %.0f GB", formatTrafficGB(targetAcc.TrafficUsed), quota),
		}
		if showBilling {
			if monthlyCost != nil {
				fields["本月费用"] = fmt.Sprintf("%s%.2f", currency, *monthlyCost)
			}
			if balance != nil {
				fields["账户余额"] = fmt.Sprintf("%s%.2f", currency, *balance)
			}
		}

		title := fmt.Sprintf("CDT Monitor · 实例 [%s] 流量与账单日报 (%s)", instName, dateStr)
		event := newEvent("daily_report", title, sb.String(), targetAcc.ID, fields)
		if jobID != "" {
			event.ID = "daily_report_group:" + jobID
		}
		channels := notify.EnabledChannels(config)
		if len(channels) == 0 {
			msg := fmt.Sprintf("实例 [%s] 日报已生成，但未启用任何通知渠道 (消耗: %s)", instName, formatTrafficGB(consumed))
			_ = e.store.AddLog(ctx, "info", msg)
			return msg, nil
		}
		if err = e.deliverDailyReport(ctx, config, event, channels, preview); err != nil {
			return "", err
		}
		msg := fmt.Sprintf("实例 [%s] 流量与账单日报已发送 (消耗: %s)", instName, formatTrafficGB(consumed))
		_ = e.store.AddLog(ctx, "info", msg)
		return msg, nil
	}

	var items []instanceReportItem
	var excludedCount int
	var disabledCount int
	for _, acc := range config.Accounts {
		if selected != nil && (!selected[acc.ID] || usesSimpleSchedule(acc)) {
			continue
		}
		enabled, enErr := e.IsProviderEnabled(ctx, acc.Provider)
		if enErr != nil {
			return "", enErr
		}
		if !enabled {
			disabledCount++
			continue
		}
		if acc.DailyReport != nil && !*acc.DailyReport {
			excludedCount++
			continue
		}
		refreshed, refreshErr := e.refreshTrafficForDailyReport(ctx, acc, now, time.Duration(config.APIInterval)*time.Second, force)
		if errors.Is(refreshErr, provider.ErrDisabled) {
			disabledCount++
			continue
		}
		if refreshErr != nil && usesSimpleSchedule(acc) && !force {
			return "", fmt.Errorf("refresh scheduled report traffic: %w", refreshErr)
		}
		acc = refreshed
		detail := e.calculateInstanceConsumptionDetail(ctx, acc, now, dateStr, force)

		item := instanceReportItem{
			account:        acc,
			consumed:       detail.consumed,
			periodDesc:     detail.periodDesc,
			baselineTier:   detail.baselineTier,
			baselineOffset: detail.baselineOffset,
			currency:       "¥",
		}
		if acc.SiteType == "international" {
			item.currency = "$"
		}
		if config.EnableBilling && provider.CapabilitiesForAccount(acc).BalanceQuery {
			var bal domain.BillingBalance
			if ok, _ := e.store.BillingCache(ctx, acc.ID, "balance", "", 7*24*time.Hour, &bal); ok {
				val := bal.Amount
				item.balance = &val
				if bal.Currency == "USD" {
					item.currency = "$"
				}
			}
			var bill domain.BillingBill
			if ok, _ := e.store.BillingCache(ctx, acc.ID, "instance_bill", now.Format("2006-01"), 7*24*time.Hour, &bill); ok {
				val := bill.TotalCost
				item.monthlyCost = &val
			}
		}
		items = append(items, item)
	}

	if len(items) == 0 {
		if disabledCount > 0 && excludedCount == 0 {
			msg := "目标实例所属扩展已停用，未发送日报"
			_ = e.store.AddLog(ctx, "info", msg)
			return msg, nil
		}
		if selected != nil {
			msg := "该时段没有可生成日报的实例，未发送日报"
			_ = e.store.AddLog(ctx, "info", msg)
			return msg, nil
		}
		if excludedCount > 0 {
			msg := "所有实例已关闭日报推送，未发送日报"
			_ = e.store.AddLog(ctx, "info", msg)
			return msg, nil
		}
		msg := "当前未配置任何实例，未发送日报"
		_ = e.store.AddLog(ctx, "info", msg)
		return msg, nil
	}

	totalConsumed := 0.0
	maxValidTime := time.Now().UTC().Add(time.Minute)
	windowLatest := make(map[string]time.Time, len(items))
	for _, it := range items {
		scope := provider.TrafficScopeKey(it.account)
		if scope == "" {
			scope = fmt.Sprintf("account:%d", it.account.ID)
		}
		windowKey := scope + "\x00" + it.periodDesc
		if classifyReportTime(it.account.UpdatedAt, maxValidTime) == 2 {
			if prevTS, seen := windowLatest[windowKey]; !seen || it.account.UpdatedAt.After(prevTS) {
				windowLatest[windowKey] = it.account.UpdatedAt
			}
		}
	}
	consumedByScopeWindow := make(map[string]reportWindowAgg, len(items))
	consumedOrder := make([]string, 0, len(items))
	monthSummaries := make([]domain.AccountSummary, 0, len(items))
	totalCostCNY := 0.0
	totalCostUSD := 0.0
	totalBalanceCNY := 0.0
	totalBalanceUSD := 0.0
	hasCost := false
	hasBalance := false

	for _, it := range items {
		scope := provider.TrafficScopeKey(it.account)
		if scope == "" {
			scope = fmt.Sprintf("account:%d", it.account.ID)
		}
		monthSummaries = append(monthSummaries, domain.AccountSummary{
			ID:           it.account.ID,
			TrafficScope: scope,
			Provider:     provider.NormalizeProvider(it.account.Provider),
			FlowUsed:     it.account.TrafficUsed,
			FlowTotal:    effectiveQuota(it.account),
			LastUpdated:  it.account.UpdatedAt,
		})
		windowKey := scope + "\x00" + it.periodDesc
		rank := classifyReportTime(it.account.UpdatedAt, maxValidTime)
		latestTS, hasLatest := windowLatest[windowKey]
		isFresh := rank == 2 && (!hasLatest || !it.account.UpdatedAt.Before(latestTS.Add(-2*time.Minute)))
		cand := reportWindowAgg{
			consumed:       finiteTrafficValue(it.consumed),
			baselineTier:   it.baselineTier,
			baselineOffset: it.baselineOffset,
			updatedAt:      it.account.UpdatedAt,
			timeRank:       rank,
			isFresh:        isFresh,
		}
		if prev, seen := consumedByScopeWindow[windowKey]; !seen {
			consumedOrder = append(consumedOrder, windowKey)
			consumedByScopeWindow[windowKey] = cand
		} else if betterPoolReportSample(cand, prev) {
			consumedByScopeWindow[windowKey] = cand
		}
		if it.monthlyCost != nil {
			hasCost = true
			if it.currency == "$" {
				totalCostUSD += *it.monthlyCost
			} else {
				totalCostCNY += *it.monthlyCost
			}
		}
		if it.balance != nil {
			hasBalance = true
			if it.currency == "$" {
				totalBalanceUSD += *it.balance
			} else {
				totalBalanceCNY += *it.balance
			}
		}
	}
	for _, key := range consumedOrder {
		totalConsumed = safeAddTraffic(totalConsumed, consumedByScopeWindow[key].consumed)
	}
	totalConsumed = roundTwoDecimals(totalConsumed)
	totalMonthTraffic, totalMaxTraffic := AggregateTrafficAt(monthSummaries, maxValidTime)

	var sb strings.Builder
	sb.WriteString("【CDT Monitor 每日消费与流量日报】\n")
	sb.WriteString(fmt.Sprintf("📅 统计日期：%s (%s)\n", dateStr, config.Timezone))
	sb.WriteString(fmt.Sprintf("🖥️ 纳入实例：%d 台", len(items)))
	if excludedCount > 0 {
		sb.WriteString(fmt.Sprintf("（已排除 %d 台未开启日报实例）", excludedCount))
	}
	sb.WriteString("\n\n📊 汇总统计：\n")
	sb.WriteString(fmt.Sprintf("• 今日/时段消耗流量总和：%s\n", formatTrafficGB(totalConsumed)))
	sb.WriteString(fmt.Sprintf("• 当月累计使用流量总和：%s / %.0f GB", formatTrafficGB(totalMonthTraffic), totalMaxTraffic))
	if totalMaxTraffic > 0 {
		sb.WriteString(fmt.Sprintf(" (%.2f%%)", (totalMonthTraffic/totalMaxTraffic)*100))
	}
	sb.WriteString("\n")
	if config.EnableBilling {
		if hasCost {
			costStr := ""
			if totalCostCNY > 0 && totalCostUSD > 0 {
				costStr = fmt.Sprintf("¥%.2f + $%.2f", totalCostCNY, totalCostUSD)
			} else if totalCostUSD > 0 {
				costStr = fmt.Sprintf("$%.2f", totalCostUSD)
			} else {
				costStr = fmt.Sprintf("¥%.2f", totalCostCNY)
			}
			sb.WriteString(fmt.Sprintf("• 当月产生总费用：%s\n", costStr))
		}
		if hasBalance {
			balStr := ""
			if totalBalanceCNY > 0 && totalBalanceUSD > 0 {
				balStr = fmt.Sprintf("¥%.2f + $%.2f", totalBalanceCNY, totalBalanceUSD)
			} else if totalBalanceUSD > 0 {
				balStr = fmt.Sprintf("$%.2f", totalBalanceUSD)
			} else {
				balStr = fmt.Sprintf("¥%.2f", totalBalanceCNY)
			}
			sb.WriteString(fmt.Sprintf("• 账户可用总余额：%s\n", balStr))
		}
	}

	sb.WriteString("\n📋 各实例详情：\n")
	for idx, it := range items {
		instName := it.account.Remark
		if instName == "" {
			instName = it.account.InstanceID
		}
		if instName == "" {
			instName = masked(it.account.AccessKeyID)
		}
		sb.WriteString(fmt.Sprintf("%d. %s (%s / %s)\n", idx+1, instName, provider.RegionName(it.account.Provider, it.account.RegionID), masked(it.account.AccessKeyID)))
		sb.WriteString(fmt.Sprintf("   • 运行模式：%s\n", it.periodDesc))
		sb.WriteString(fmt.Sprintf("   • 消耗流量：%s\n", formatTrafficGB(it.consumed)))
		quota := effectiveQuota(it.account)
		sb.WriteString(fmt.Sprintf("   • 当月累计：%s / %.0f GB (%.2f%%)\n", formatTrafficGB(it.account.TrafficUsed), quota, usagePercent(it.account.TrafficUsed, quota)))
		if config.EnableBilling && provider.CapabilitiesForAccount(it.account).BalanceQuery {
			costText := "待同步"
			if it.monthlyCost != nil {
				costText = fmt.Sprintf("%s%.2f", it.currency, *it.monthlyCost)
			}
			balText := "待同步"
			if it.balance != nil {
				balText = fmt.Sprintf("%s%.2f", it.currency, *it.balance)
			}
			sb.WriteString(fmt.Sprintf("   • 本月费用：%s | 账户余额：%s\n", costText, balText))
		}
	}
	fields := map[string]string{
		"统计日期":   dateStr,
		"纳入实例":   fmt.Sprintf("%d 台", len(items)),
		"流量消耗总和": formatTrafficGB(totalConsumed),
		"当月累计流量": fmt.Sprintf("%s / %.0f GB", formatTrafficGB(totalMonthTraffic), totalMaxTraffic),
	}
	if excludedCount > 0 {
		fields["排除实例"] = fmt.Sprintf("%d 台", excludedCount)
	}
	if config.EnableBilling {
		if hasCost {
			if totalCostUSD > 0 && totalCostCNY > 0 {
				fields["本月费用总和"] = fmt.Sprintf("¥%.2f + $%.2f", totalCostCNY, totalCostUSD)
			} else if totalCostUSD > 0 {
				fields["本月费用总和"] = fmt.Sprintf("$%.2f", totalCostUSD)
			} else {
				fields["本月费用总和"] = fmt.Sprintf("¥%.2f", totalCostCNY)
			}
		}
		if hasBalance {
			if totalBalanceUSD > 0 && totalBalanceCNY > 0 {
				fields["账户余额总和"] = fmt.Sprintf("¥%.2f + $%.2f", totalBalanceCNY, totalBalanceUSD)
			} else if totalBalanceUSD > 0 {
				fields["账户余额总和"] = fmt.Sprintf("$%.2f", totalBalanceUSD)
			} else {
				fields["账户余额总和"] = fmt.Sprintf("¥%.2f", totalBalanceCNY)
			}
		}
	}
	for idx, it := range items {
		instName := it.account.Remark
		if instName == "" {
			instName = it.account.InstanceID
		}
		if instName == "" {
			instName = masked(it.account.AccessKeyID)
		}
		billDetail := ""
		if config.EnableBilling && provider.CapabilitiesForAccount(it.account).BalanceQuery && it.monthlyCost != nil {
			billDetail = fmt.Sprintf(" | 费用: %s%.2f", it.currency, *it.monthlyCost)
		}
		quota := effectiveQuota(it.account)
		fields[fmt.Sprintf("实例%d [%s]", idx+1, instName)] = fmt.Sprintf("消耗: %s (%s) | 累计: %s/%.0f GB%s",
			formatTrafficGB(it.consumed), it.periodDesc, formatTrafficGB(it.account.TrafficUsed), quota, billDetail)
	}

	title := fmt.Sprintf("CDT Monitor · 每日流量与账单日报 (%s)", dateStr)
	event := newEvent("daily_report", title, sb.String(), 0, fields)
	if jobID != "" {
		event.ID = "daily_report_group:" + jobID
	}
	channels := notify.EnabledChannels(config)
	if len(channels) == 0 {
		msg := fmt.Sprintf("日报已生成，但未启用任何通知通道 (消耗总和: %s)", formatTrafficGB(totalConsumed))
		_ = e.store.AddLog(ctx, "info", msg)
		return msg, nil
	}
	if err = e.deliverDailyReport(ctx, config, event, channels, preview); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("每日流量与账单日报已发送 (纳入 %d 台实例，消耗总和: %s)", len(items), formatTrafficGB(totalConsumed))
	_ = e.store.AddLog(ctx, "info", msg)
	return msg, nil
}

func (e *Engine) deliverDailyReport(ctx context.Context, config domain.Config, event domain.NotificationEvent, channels []string, preview bool) error {
	if !preview {
		return e.store.AddOutbox(ctx, event, channels)
	}
	for _, channel := range channels {
		if err := e.notify.Send(ctx, channel, event, config); err != nil {
			return fmt.Errorf("daily report test on %s: %w", channel, err)
		}
	}
	return nil
}
