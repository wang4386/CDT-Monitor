package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/security"
)

func (s *Store) AddLog(ctx context.Context, logType, message string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO logs(type,message,created_at) VALUES(?,?,unixepoch())`, logType, message)
	return err
}

func (s *Store) ListLogs(ctx context.Context, tab string, limit int) ([]domain.LogEntry, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	types := []string{"info", "warning", "error", "audit"}
	if tab == "heartbeat" {
		types = []string{"heartbeat"}
	}
	placeholders := "?"
	args := []any{types[0]}
	for _, value := range types[1:] {
		placeholders += ",?"
		args = append(args, value)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT id,type,message,created_at FROM logs WHERE type IN (`+placeholders+`) ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]domain.LogEntry, 0)
	for rows.Next() {
		var entry domain.LogEntry
		var created int64
		if err = rows.Scan(&entry.ID, &entry.Type, &entry.Message, &created); err != nil {
			return nil, err
		}
		entry.CreatedAt = time.Unix(created, 0).UTC()
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *Store) ClearLogs(ctx context.Context, tab string) error {
	if tab == "heartbeat" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM logs WHERE type='heartbeat'`)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM logs WHERE type!='heartbeat'`)
	return err
}

func (s *Store) Prune(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
DELETE FROM logs WHERE (type='heartbeat' AND created_at<unixepoch()-259200) OR (type!='heartbeat' AND created_at<unixepoch()-2592000);
DELETE FROM traffic_hourly WHERE recorded_at<unixepoch()-172800;
DELETE FROM traffic_daily WHERE recorded_at<unixepoch()-5184000;
DELETE FROM billing_cache WHERE updated_at<unixepoch()-7776000;
DELETE FROM sessions WHERE expires_at<unixepoch();
DELETE FROM login_attempts WHERE attempt_time<unixepoch()-86400;
DELETE FROM jobs WHERE status IN ('completed','failed') AND updated_at<unixepoch()-604800;
DELETE FROM notification_outbox WHERE status IN ('sent','failed') AND updated_at<unixepoch()-2592000;
DELETE FROM daily_traffic_snapshots WHERE updated_at<unixepoch()-2592000;
`)
	return err
}

type TrafficSnapshot struct {
	AccountID    int64
	DateStr      string
	StartTraffic float64
	StopTraffic  float64
	StartTime    string
	StopTime     string
}

func (s *Store) RecordTrafficSnapshot(ctx context.Context, accountID int64, dateStr, action string, traffic float64, timeStr string) error {
	now := time.Now().Unix()
	if action == "start" {
		_, err := s.db.ExecContext(ctx, `INSERT INTO daily_traffic_snapshots(account_id, date_str, start_traffic, start_time, updated_at) VALUES(?,?,?,?,?) ON CONFLICT(account_id, date_str) DO UPDATE SET start_traffic=excluded.start_traffic, start_time=excluded.start_time, updated_at=excluded.updated_at`,
			accountID, dateStr, traffic, timeStr, now)
		return err
	}
	if action == "stop" {
		_, err := s.db.ExecContext(ctx, `INSERT INTO daily_traffic_snapshots(account_id, date_str, stop_traffic, stop_time, updated_at) VALUES(?,?,?,?,?) ON CONFLICT(account_id, date_str) DO UPDATE SET stop_traffic=excluded.stop_traffic, stop_time=excluded.stop_time, updated_at=excluded.updated_at`,
			accountID, dateStr, traffic, timeStr, now)
		return err
	}
	return nil
}

func (s *Store) RecordTrafficSnapshotForAccount(ctx context.Context, accountID int64, accessKeyID, regionID, instanceID, dateStr, action string, traffic float64, timeStr string) (bool, error) {
	if action != "start" && action != "stop" {
		return false, nil
	}
	now := time.Now().Unix()
	var written bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var marker int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=? AND deleted_at=0 AND access_key_id=? AND region_id=? AND instance_id=?`, accountID, accessKeyID, regionID, instanceID).Scan(&marker); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if action == "start" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO daily_traffic_snapshots(account_id, date_str, start_traffic, start_time, updated_at) VALUES(?,?,?,?,?) ON CONFLICT(account_id, date_str) DO UPDATE SET start_traffic=excluded.start_traffic, start_time=excluded.start_time, updated_at=excluded.updated_at`,
				accountID, dateStr, traffic, timeStr, now); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `INSERT INTO daily_traffic_snapshots(account_id, date_str, stop_traffic, stop_time, updated_at) VALUES(?,?,?,?,?) ON CONFLICT(account_id, date_str) DO UPDATE SET stop_traffic=excluded.stop_traffic, stop_time=excluded.stop_time, updated_at=excluded.updated_at`,
				accountID, dateStr, traffic, timeStr, now); err != nil {
				return err
			}
		}
		written = true
		return nil
	})
	return written, err
}

func (s *Store) GetTrafficSnapshot(ctx context.Context, accountID int64, dateStr string) (TrafficSnapshot, error) {
	var snap TrafficSnapshot
	err := s.db.QueryRowContext(ctx, `SELECT account_id, date_str, start_traffic, stop_traffic, start_time, stop_time FROM daily_traffic_snapshots WHERE account_id=? AND date_str=?`, accountID, dateStr).
		Scan(&snap.AccountID, &snap.DateStr, &snap.StartTraffic, &snap.StopTraffic, &snap.StartTime, &snap.StopTime)
	return snap, err
}

type TrafficBaseline struct {
	Traffic   float64
	Tier      int
	OffsetSec int64
}

func (s *Store) EarliestTrafficSince(ctx context.Context, accountID int64, since int64) (float64, bool) {
	b := s.EarliestTrafficSinceBaseline(ctx, accountID, since)
	return b.Traffic, b.Tier > 0
}

func (s *Store) EarliestTrafficSinceBaseline(ctx context.Context, accountID int64, since int64) TrafficBaseline {
	var traffic float64
	var recordedAt int64
	err := s.db.QueryRowContext(ctx, `SELECT traffic, recorded_at FROM traffic_hourly WHERE account_id=? AND recorded_at>=? ORDER BY recorded_at ASC LIMIT 1`, accountID, since).Scan(&traffic, &recordedAt)
	if err == nil {
		offset := recordedAt - since
		if offset < 0 {
			offset = -offset
		}
		return TrafficBaseline{Traffic: traffic, Tier: 1, OffsetSec: offset}
	}
	err = s.db.QueryRowContext(ctx, `SELECT traffic, recorded_at FROM traffic_daily WHERE account_id=? AND recorded_at<=? ORDER BY recorded_at DESC LIMIT 1`, accountID, since).Scan(&traffic, &recordedAt)
	if err == nil {
		offset := since - recordedAt
		if offset < 0 {
			offset = -offset
		}
		return TrafficBaseline{Traffic: traffic, Tier: 1, OffsetSec: offset}
	}
	return TrafficBaseline{}
}

func (s *Store) Traffic24HoursAgo(ctx context.Context, accountID int64, now time.Time) (float64, bool) {
	b := s.Traffic24HoursAgoBaseline(ctx, accountID, now)
	return b.Traffic, b.Tier > 0
}

func (s *Store) Traffic24HoursAgoBaseline(ctx context.Context, accountID int64, now time.Time) TrafficBaseline {
	target := now.Add(-24 * time.Hour).Unix()
	var traffic float64
	var recordedAt int64
	err := s.db.QueryRowContext(ctx, `SELECT traffic, recorded_at FROM traffic_hourly WHERE account_id=? AND recorded_at BETWEEN ? AND ? ORDER BY ABS(recorded_at-?) ASC LIMIT 1`, accountID, target-3600, target+3600, target).Scan(&traffic, &recordedAt)
	if err == nil {
		offset := recordedAt - target
		if offset < 0 {
			offset = -offset
		}
		return TrafficBaseline{Traffic: traffic, Tier: 3, OffsetSec: offset}
	}
	err = s.db.QueryRowContext(ctx, `SELECT traffic, recorded_at FROM traffic_daily WHERE account_id=? AND recorded_at<=? ORDER BY recorded_at DESC LIMIT 1`, accountID, target).Scan(&traffic, &recordedAt)
	if err == nil {
		offset := target - recordedAt
		if offset < 0 {
			offset = -offset
		}
		return TrafficBaseline{Traffic: traffic, Tier: 2, OffsetSec: offset}
	}
	var earliestTraffic float64
	var earliestTime int64
	err = s.db.QueryRowContext(ctx, `SELECT traffic, recorded_at FROM traffic_hourly WHERE account_id=? ORDER BY recorded_at ASC LIMIT 1`, accountID).Scan(&earliestTraffic, &earliestTime)
	if err == nil && now.Unix()-earliestTime >= 900 {
		offset := earliestTime - target
		if offset < 0 {
			offset = -offset
		}
		return TrafficBaseline{Traffic: earliestTraffic, Tier: 1, OffsetSec: offset}
	}
	return TrafficBaseline{}
}

func (s *Store) TrafficAroundTime(ctx context.Context, accountID int64, targetTime time.Time) (float64, bool) {
	b := s.TrafficAroundTimeBaseline(ctx, accountID, targetTime)
	return b.Traffic, b.Tier > 0
}

func (s *Store) TrafficAroundTimeBaseline(ctx context.Context, accountID int64, targetTime time.Time) TrafficBaseline {
	target := targetTime.Unix()
	var traffic float64
	var recordedAt int64
	err := s.db.QueryRowContext(ctx, `SELECT traffic, recorded_at FROM traffic_hourly WHERE account_id=? AND recorded_at BETWEEN ? AND ? ORDER BY ABS(recorded_at-?) ASC, recorded_at ASC LIMIT 1`,
		accountID, target-2700, target+2700, target).Scan(&traffic, &recordedAt)
	if err != nil {
		return TrafficBaseline{}
	}
	offset := recordedAt - target
	if offset < 0 {
		offset = -offset
	}
	return TrafficBaseline{Traffic: traffic, Tier: 3, OffsetSec: offset}
}

func (s *Store) AddTrafficStats(ctx context.Context, accountID int64, traffic float64, now time.Time) error {
	hour := now.Truncate(time.Hour).Unix()
	year, month, day := now.Date()
	daily := time.Date(year, month, day, 0, 0, 0, 0, now.Location()).Unix()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO traffic_hourly(account_id,traffic,recorded_at) VALUES(?,?,?) ON CONFLICT(account_id,recorded_at) DO UPDATE SET traffic=excluded.traffic`, accountID, traffic, hour); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO traffic_daily(account_id,traffic,recorded_at) VALUES(?,?,?) ON CONFLICT(account_id,recorded_at) DO UPDATE SET traffic=excluded.traffic`, accountID, traffic, daily)
		return err
	})
}

func (s *Store) AddTrafficStatsForAccount(ctx context.Context, accountID int64, accessKeyID, regionID, instanceID string, traffic float64, now time.Time) (bool, error) {
	hour := now.Truncate(time.Hour).Unix()
	year, month, day := now.Date()
	daily := time.Date(year, month, day, 0, 0, 0, 0, now.Location()).Unix()
	var written bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var marker int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=? AND deleted_at=0 AND access_key_id=? AND region_id=? AND instance_id=?`, accountID, accessKeyID, regionID, instanceID).Scan(&marker); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO traffic_hourly(account_id,traffic,recorded_at) VALUES(?,?,?) ON CONFLICT(account_id,recorded_at) DO UPDATE SET traffic=excluded.traffic`, accountID, traffic, hour); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO traffic_daily(account_id,traffic,recorded_at) VALUES(?,?,?) ON CONFLICT(account_id,recorded_at) DO UPDATE SET traffic=excluded.traffic`, accountID, traffic, daily); err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

// AddTrafficHourlyForAccount 仅写小时桶（不写日桶）。
//
// 实例级配额厂商（AWS 光帆）的日桶来自按 UTC 切分的日账本（累计值），
// 如果这里再按「配置时区」写一个日桶点，同一天会出现两条 recorded_at
// 不同的记录，图表重复且防退化校验会误判缺天。因此这类账号只走小时桶。
func (s *Store) AddTrafficHourlyForAccount(ctx context.Context, accountID int64, accessKeyID, regionID, instanceID string, traffic float64, now time.Time) (bool, error) {
	hour := now.Truncate(time.Hour).Unix()
	var written bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var marker int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=? AND deleted_at=0 AND access_key_id=? AND region_id=? AND instance_id=?`, accountID, accessKeyID, regionID, instanceID).Scan(&marker); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO traffic_hourly(account_id,traffic,recorded_at) VALUES(?,?,?) ON CONFLICT(account_id,recorded_at) DO UPDATE SET traffic=excluded.traffic`, accountID, traffic, hour); err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

// UpdateAccountRuntimeDerived 仅在账号身份未变时持久化由 Provider API 推导的运行期字段：
// auto_quota（套餐额度 GB，用于 max_traffic 为空时兜底）、static_ip、
// traffic_in / traffic_out（仅 usage_split_in_out 为真的厂商写入）、bundle_id。
func (s *Store) UpdateAccountRuntimeDerived(ctx context.Context, accountID int64, providerID, accessKeyID, regionID, instanceID string, autoQuota float64, staticIP bool, trafficIn, trafficOut float64, bundleID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE accounts SET auto_quota=?, static_ip=?, traffic_in=?, traffic_out=?, bundle_id=? WHERE id=? AND deleted_at=0 AND (CASE WHEN TRIM(provider)='' THEN 'aliyun_cdt' ELSE TRIM(provider) END)=? AND access_key_id=? AND region_id=? AND instance_id=?`,
		autoQuota, boolInt(staticIP), trafficIn, trafficOut, strings.TrimSpace(bundleID), accountID, provider.NormalizeProvider(providerID), accessKeyID, regionID, instanceID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return err == nil && affected > 0, err
}

// ReplaceHistoryForAccount 在账号身份未变时用 Provider 返回的账期累计序列回写历史图表。
//
// 仅实例级配额厂商（AWS 光帆）调用：它的用量按天账本给出累计值，
// 与阿里云「单点采样」不同，写历史时直接按 (account_id, recorded_at)
// 覆盖当月数据点。只写调用方传入的点，不清理上个月的历史。
func (s *Store) ReplaceHistoryForAccount(ctx context.Context, accountID int64, providerID, accessKeyID, regionID, instanceID string, daily, hourly []domain.TrafficPoint) (bool, error) {
	if len(daily) == 0 && len(hourly) == 0 {
		return false, nil
	}
	var written bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var marker int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=? AND deleted_at=0 AND (CASE WHEN TRIM(provider)='' THEN 'aliyun_cdt' ELSE TRIM(provider) END)=? AND access_key_id=? AND region_id=? AND instance_id=?`,
			accountID, provider.NormalizeProvider(providerID), accessKeyID, regionID, instanceID).Scan(&marker); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		writePoints := func(table string, points []domain.TrafficPoint) error {
			if len(points) == 0 {
				return nil
			}
			for _, point := range points {
				recordedAt := point.At.Unix()
				if recordedAt <= 0 {
					continue
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+`(account_id,traffic,recorded_at) VALUES(?,?,?) ON CONFLICT(account_id,recorded_at) DO UPDATE SET traffic=excluded.traffic`, accountID, point.Traffic, recordedAt); err != nil {
					return err
				}
			}
			return nil
		}
		if err := writePoints("traffic_daily", daily); err != nil {
			return err
		}
		if err := writePoints("traffic_hourly", hourly); err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

// DailyDayKeys 返回某时间区间内已落账的日桶键（UTC 秒，升序）。
//
// 供「日账本防退化」使用：AWS 日粒度指标偶尔会丢掉某一天，
// 而调用方是按返回的日期重新算累计值的 —— 丢一天会让累计总量悄悄变小，
// 进而把超限误判成安全。已落账的日期不得在新一轮里消失。
func (s *Store) DailyDayKeys(ctx context.Context, accountID int64, from, to time.Time) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT recorded_at FROM traffic_daily WHERE account_id=? AND recorded_at>=? AND recorded_at<?`, accountID, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	days := make(map[int64]bool)
	for rows.Next() {
		var at int64
		if err = rows.Scan(&at); err != nil {
			return nil, err
		}
		days[at] = true
	}
	return days, rows.Err()
}

// ShouldBackfillHourly 判断是否该拉近 24 小时小时桶。
//
// 首次接入或距上次回填超过 1 小时才重新拉取小时指标并覆盖历史整点，
// 避免每轮巡检重复发起小时查询。
func (s *Store) ShouldBackfillHourly(ctx context.Context, accountID int64, now time.Time) (bool, error) {
	var last int64
	err := s.db.QueryRowContext(ctx, `SELECT last_hourly_at FROM accounts WHERE id=? AND deleted_at=0`, accountID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if last <= 0 {
		return true, nil
	}
	currentHour := now.UTC().Truncate(time.Hour).Unix()
	return currentHour-last > 3600, nil
}

// MarkHourlyBackfilled 仅在账号身份未变时记录小时桶的成功回填时刻（UTC 当前整点）。
func (s *Store) MarkHourlyBackfilled(ctx context.Context, accountID int64, providerID, accessKeyID, regionID, instanceID string, now time.Time) (bool, error) {
	currentHour := now.UTC().Truncate(time.Hour).Unix()
	res, err := s.db.ExecContext(ctx, `UPDATE accounts SET last_hourly_at=? WHERE id=? AND deleted_at=0 AND (CASE WHEN TRIM(provider)='' THEN 'aliyun_cdt' ELSE TRIM(provider) END)=? AND access_key_id=? AND region_id=? AND instance_id=?`,
		currentHour, accountID, provider.NormalizeProvider(providerID), accessKeyID, regionID, instanceID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return err == nil && affected > 0, err
}

func (s *Store) History(ctx context.Context, accountID int64) (domain.History, error) {
	history := domain.History{Hourly: []domain.TrafficPoint{}, Daily: []domain.TrafficPoint{}}
	for query, target := range map[string]*[]domain.TrafficPoint{
		`SELECT traffic,recorded_at FROM traffic_hourly WHERE account_id=? ORDER BY recorded_at DESC LIMIT 25`: &history.Hourly,
		`SELECT traffic,recorded_at FROM traffic_daily WHERE account_id=? ORDER BY recorded_at DESC LIMIT 31`:  &history.Daily,
	} {
		rows, err := s.db.QueryContext(ctx, query, accountID)
		if err != nil {
			return history, err
		}
		var reverse []domain.TrafficPoint
		for rows.Next() {
			var point domain.TrafficPoint
			var at int64
			if err = rows.Scan(&point.Traffic, &at); err != nil {
				rows.Close()
				return history, err
			}
			point.At = time.Unix(at, 0).UTC()
			reverse = append(reverse, point)
		}
		rows.Close()
		for index := len(reverse) - 1; index >= 0; index-- {
			*target = append(*target, reverse[index])
		}
	}
	return history, nil
}

func (s *Store) LastMonitorRun(ctx context.Context) (time.Time, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='last_monitor_run'`).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	unix, _ := strconv.ParseInt(value, 10, 64)
	return time.Unix(unix, 0).UTC(), nil
}

func (s *Store) SetLastMonitorRun(ctx context.Context, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES('last_monitor_run',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, strconv.FormatInt(at.Unix(), 10))
	return err
}

func (s *Store) EnqueueJob(ctx context.Context, jobType string, accountID int64, payload, uniqueKey string, maxAttempts int) (domain.Job, error) {
	id, err := security.NewToken(18)
	if err != nil {
		return domain.Job{}, err
	}
	job := domain.Job{ID: id, Type: jobType, AccountID: accountID, Payload: payload, Status: "queued", MaxAttempts: maxAttempts, AvailableAt: time.Now().UTC(), CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	_, err = s.db.ExecContext(ctx, `INSERT INTO jobs(id,type,account_id,payload,unique_key,status,max_attempts,available_at,created_at,updated_at) VALUES(?,?,?,?,?,'queued',?,?,?,?)`,
		job.ID, job.Type, job.AccountID, job.Payload, nullableString(uniqueKey), job.MaxAttempts, job.AvailableAt.Unix(), job.CreatedAt.Unix(), job.UpdatedAt.Unix())
	if err != nil && uniqueKey != "" {
		var existingID string
		lookupErr := s.db.QueryRowContext(ctx, `SELECT id FROM jobs WHERE unique_key=?`, uniqueKey).Scan(&existingID)
		if lookupErr == nil {
			return s.GetJob(ctx, existingID)
		}
	}
	return job, err
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (s *Store) GetJob(ctx context.Context, id string) (domain.Job, error) {
	var job domain.Job
	var available, created, updated int64
	err := s.db.QueryRowContext(ctx, `SELECT id,type,account_id,payload,status,result,error,attempts,max_attempts,available_at,created_at,updated_at FROM jobs WHERE id=?`, id).
		Scan(&job.ID, &job.Type, &job.AccountID, &job.Payload, &job.Status, &job.Result, &job.Error, &job.Attempts, &job.MaxAttempts, &available, &created, &updated)
	job.AvailableAt, job.CreatedAt, job.UpdatedAt = time.Unix(available, 0).UTC(), time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return job, err
}

func (s *Store) ClaimJob(ctx context.Context) (domain.Job, error) {
	var job domain.Job
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var available, created, updated int64
		err := tx.QueryRowContext(ctx, `SELECT id,type,account_id,payload,status,result,error,attempts,max_attempts,available_at,created_at,updated_at FROM jobs WHERE status='queued' AND available_at<=unixepoch() ORDER BY created_at LIMIT 1`).
			Scan(&job.ID, &job.Type, &job.AccountID, &job.Payload, &job.Status, &job.Result, &job.Error, &job.Attempts, &job.MaxAttempts, &available, &created, &updated)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE jobs SET status='running',locked_at=unixepoch(),attempts=attempts+1,updated_at=unixepoch() WHERE id=? AND status='queued'`, job.ID)
		if err != nil {
			return err
		}
		count, _ := result.RowsAffected()
		if count != 1 {
			return sql.ErrNoRows
		}
		job.Status, job.Attempts = "running", job.Attempts+1
		job.AvailableAt, job.CreatedAt, job.UpdatedAt = time.Unix(available, 0).UTC(), time.Unix(created, 0).UTC(), time.Now().UTC()
		return nil
	})
	return job, err
}

func (s *Store) CompleteJob(ctx context.Context, id, result string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status='completed',result=?,error='',unique_key=CASE WHEN type='monitor_account' THEN unique_key ELSE NULL END,updated_at=unixepoch() WHERE id=?`, result, id)
	return err
}

func (s *Store) FailJob(ctx context.Context, job domain.Job, jobErr error) error {
	status := "failed"
	available := time.Now().UTC()
	if job.Attempts < job.MaxAttempts {
		status = "queued"
		delay := time.Duration(1<<min(job.Attempts, 6)) * time.Second
		available = available.Add(delay)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status=?,error=?,available_at=?,unique_key=CASE WHEN ?='failed' THEN NULL ELSE unique_key END,updated_at=unixepoch() WHERE id=?`, status, jobErr.Error(), available.Unix(), status, job.ID)
	return err
}

// FailJobTerminal 直接将任务置为终态 failed 并清空 unique_key，不再按 max_attempts 重试。
func (s *Store) FailJobTerminal(ctx context.Context, id string, jobErr error) error {
	errMsg := ""
	if jobErr != nil {
		errMsg = jobErr.Error()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status='failed', error=?, available_at=unixepoch(), unique_key=NULL, updated_at=unixepoch() WHERE id=?`, errMsg, id)
	return err
}

func (s *Store) AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	result, err := s.db.ExecContext(ctx, `INSERT INTO scheduler_leases(name,owner,expires_at,updated_at) VALUES(?,?,?,?) ON CONFLICT(name) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at,updated_at=excluded.updated_at WHERE scheduler_leases.expires_at<? OR scheduler_leases.owner=?`,
		name, owner, now.Add(ttl).Unix(), now.Unix(), now.Unix(), owner)
	if err != nil {
		return false, err
	}
	count, _ := result.RowsAffected()
	return count == 1, nil
}

func (s *Store) RecordActionEvent(ctx context.Context, key string, accountID int64, eventType, status, detail string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO action_events(event_key,account_id,type,status,detail,created_at,updated_at) VALUES(?,?,?,?,?,unixepoch(),unixepoch())`, key, accountID, eventType, status, detail)
	if err != nil {
		return false, err
	}
	count, _ := result.RowsAffected()
	return count == 1, nil
}

func (s *Store) DeleteActionEvent(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM action_events WHERE event_key=?`, key)
	return err
}

func (s *Store) AddOutbox(ctx context.Context, event domain.NotificationEvent, channels []string) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, channel := range channels {
			id := event.ID + ":" + channel
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO notification_outbox(id,event_id,channel,payload,status,available_at,created_at,updated_at) VALUES(?,?,?,?,'queued',unixepoch(),unixepoch(),unixepoch())`, id, event.ID, channel, string(payload)); err != nil {
				return err
			}
		}
		return nil
	})
}

type OutboxItem struct {
	ID, Channel, Payload  string
	Attempts, MaxAttempts int
}

func (s *Store) ClaimOutbox(ctx context.Context) (OutboxItem, error) {
	var item OutboxItem
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT id,channel,payload,attempts,max_attempts FROM notification_outbox WHERE status='queued' AND available_at<=unixepoch() ORDER BY created_at LIMIT 1`).Scan(&item.ID, &item.Channel, &item.Payload, &item.Attempts, &item.MaxAttempts); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE notification_outbox SET status='sending',attempts=attempts+1,updated_at=unixepoch() WHERE id=? AND status='queued'`, item.ID)
		if err != nil {
			return err
		}
		count, _ := result.RowsAffected()
		if count != 1 {
			return sql.ErrNoRows
		}
		item.Attempts++
		return nil
	})
	return item, err
}

func (s *Store) CompleteOutbox(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_outbox SET status='sent',last_error='',updated_at=unixepoch() WHERE id=?`, id)
	return err
}

func (s *Store) FailOutbox(ctx context.Context, item OutboxItem, sendErr error) error {
	status := "failed"
	available := time.Now().UTC()
	if item.Attempts < item.MaxAttempts {
		status = "queued"
		available = available.Add(time.Duration(1<<min(item.Attempts, 7)) * time.Second)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notification_outbox SET status=?,last_error=?,available_at=?,updated_at=unixepoch() WHERE id=?`, status, sendErr.Error(), available.Unix(), item.ID)
	return err
}

func (s *Store) BillingCache(ctx context.Context, accountID int64, cacheType, cycle string, maxAge time.Duration, target any) (bool, error) {
	var data string
	var updated int64
	err := s.db.QueryRowContext(ctx, `SELECT data,updated_at FROM billing_cache WHERE account_id=? AND cache_type=? AND billing_cycle=?`, accountID, cacheType, cycle).Scan(&data, &updated)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && time.Since(time.Unix(updated, 0)) > maxAge) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(data), target)
}

func (s *Store) SetBillingCache(ctx context.Context, accountID int64, cacheType, cycle string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO billing_cache(account_id,cache_type,billing_cycle,data,updated_at) VALUES(?,?,?,?,unixepoch()) ON CONFLICT(account_id,cache_type,billing_cycle) DO UPDATE SET data=excluded.data,updated_at=excluded.updated_at`, accountID, cacheType, cycle, string(data))
	return err
}

func (s *Store) CountQueuedJobs(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE status IN ('queued','running')`).Scan(&count)
	return count, err
}

func (s *Store) DebugStats(ctx context.Context) (map[string]int, error) {
	result := map[string]int{}
	for _, table := range []string{"accounts", "logs", "jobs", "notification_outbox", "api_keys"} {
		var count int
		if err := s.db.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count); err != nil {
			return nil, err
		}
		result[table] = count
	}
	return result, nil
}
