package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

type DDNSExtension struct {
	store     *store.Store
	client    *ddns.CloudflareClient
	logger    *slog.Logger
	isEnabled func(context.Context) bool
	wrapCtx   func(context.Context) (context.Context, context.CancelFunc)

	recLockMu sync.Mutex
	recLocks  map[int64]chan struct{}

	cursorMu   sync.Mutex
	nextCursor int
}

func NewDDNSExtension(st *store.Store, logger *slog.Logger, opts ...ddns.Option) *DDNSExtension {
	if logger == nil {
		logger = slog.Default()
	}
	ext := &DDNSExtension{
		store:    st,
		client:   ddns.NewCloudflareClient(opts...),
		logger:   logger,
		recLocks: make(map[int64]chan struct{}),
	}
	ext.isEnabled = func(ctx context.Context) bool {
		if ext.store == nil {
			return false
		}
		val, ok, err := ext.store.GetSetting(ctx, "ext_enabled_ddns")
		return err == nil && ok && (val == "1" || strings.EqualFold(val, "true"))
	}
	ext.wrapCtx = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithCancel(ctx)
	}
	return ext
}

func (e *DDNSExtension) SetLifecycleContext(wrap func(context.Context) (context.Context, context.CancelFunc)) {
	if wrap != nil {
		e.wrapCtx = wrap
	}
}

func (e *DDNSExtension) Meta() Metadata {
	return Metadata{
		ID:          "ddns",
		Name:        "Cloudflare DDNS",
		Description: "根据 ECS 实例公网 IPv4 / IPv6 自动同步 Cloudflare DNS 解析记录（可选端口就绪探活）",
		Version:     "1.0.0",
		Category:    "network",
		Permissions: []string{"Cloudflare API (Zone:DNS:Edit)", "可选目标实例 TCP 端口探活"},
	}
}

func (e *DDNSExtension) SetClient(client *ddns.CloudflareClient) {
	if client != nil {
		e.client = client
	}
}

// acquireRecordLock serializes syncs, edits, and deletes per record while honoring context deadlines.
func (e *DDNSExtension) acquireRecordLock(ctx context.Context, recordID int64) (func(), error) {
	e.recLockMu.Lock()
	ch, ok := e.recLocks[recordID]
	if !ok {
		ch = make(chan struct{}, 1)
		e.recLocks[recordID] = ch
	}
	e.recLockMu.Unlock()

	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *DDNSExtension) RegisterRoutes(mux *http.ServeMux, require func(scope string, next http.Handler) http.Handler, isEnabled func(context.Context) bool) {
	if isEnabled != nil {
		e.isEnabled = isEnabled
	}
	guard := func(next http.HandlerFunc) http.Handler {
		return require("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !e.isEnabled(r.Context()) {
				writeError(w, http.StatusNotFound, "extension_disabled", "Cloudflare DDNS 扩展尚未启用")
				return
			}
			next(w, r)
		}))
	}

	mux.Handle("GET /api/v1/extensions/ddns/records", guard(e.listRecords))
	mux.Handle("POST /api/v1/extensions/ddns/records", guard(e.saveRecord))
	mux.Handle("PUT /api/v1/extensions/ddns/records/{id}", guard(e.saveRecord))
	mux.Handle("DELETE /api/v1/extensions/ddns/records/{id}", guard(e.deleteRecord))
	mux.Handle("POST /api/v1/extensions/ddns/records/{id}/sync", guard(e.syncRecord))
}

func (e *DDNSExtension) listRecords(w http.ResponseWriter, r *http.Request) {
	records, err := e.store.ListDDNSRecords(r.Context(), false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records})
}

func (e *DDNSExtension) saveRecord(w http.ResponseWriter, r *http.Request) {
	var req ddns.RecordConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if r.Method == http.MethodPut {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_id", "无效的记录 ID")
			return
		}
		req.ID = id
		lockCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		unlock, lockErr := e.acquireRecordLock(lockCtx, id)
		if lockErr != nil {
			writeError(w, http.StatusConflict, "record_busy", "该 DDNS 记录正在同步中，请稍后再保存")
			return
		}
		defer unlock()
	} else {
		req.ID = 0
	}
	id, err := e.store.SaveDDNSRecord(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "save_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (e *DDNSExtension) deleteRecord(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_id", "无效的记录 ID")
		return
	}
	lockCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	unlock, lockErr := e.acquireRecordLock(lockCtx, id)
	if lockErr != nil {
		writeError(w, http.StatusConflict, "record_busy", "该 DDNS 记录正在同步中，请稍后再删除")
		return
	}
	defer unlock()

	if err := e.store.DeleteDDNSRecord(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "delete_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (e *DDNSExtension) syncRecord(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_id", "无效的记录 ID")
		return
	}
	// Bound total probe + lock wait + lookup + write duration under HTTP WriteTimeout (30s)
	// and tie cancellation to extension disablement.
	baseCtx, baseCancel := e.wrapCtx(r.Context())
	defer baseCancel()
	syncCtx, cancel := context.WithTimeout(baseCtx, 22*time.Second)
	defer cancel()

	changed, err := e.SyncRecordByID(syncCtx, id)
	if errors.Is(err, ErrExtensionDisabled) || !e.isEnabled(r.Context()) {
		writeError(w, http.StatusNotFound, "extension_disabled", "Cloudflare DDNS 扩展尚未启用")
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeError(w, http.StatusConflict, "record_busy", "同步等待超时或该记录正被后台同步，请稍后重试")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "sync_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"synced": true, "changed": changed})
}

func (e *DDNSExtension) Tick(ctx context.Context) error {
	records, err := e.store.ListDDNSRecords(ctx, false)
	if err != nil {
		return err
	}
	ids := make([]int64, 0, len(records))
	for _, rec := range records {
		if rec.Enabled {
			ids = append(ids, rec.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}

	e.cursorMu.Lock()
	start := e.nextCursor % len(ids)
	e.cursorMu.Unlock()

	ordered := make([]int64, len(ids))
	for i := range ids {
		ordered[i] = ids[(start+i)%len(ids)]
	}

	// Bounded concurrency prevents slow TCP probes on one record from starving later healthy records,
	// while the rotating cursor carries unsynced records forward if a tick expires mid-batch.
	const maxWorkers = 4
	sem := make(chan struct{}, maxWorkers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	dispatched := 0

loop:
	for _, id := range ordered {
		if ctx.Err() != nil || !e.isEnabled(ctx) {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break loop
		}
		if ctx.Err() != nil || !e.isEnabled(ctx) {
			<-sem
			break
		}
		dispatched++
		wg.Add(1)
		go func(recordID int64) {
			defer wg.Done()
			defer func() { <-sem }()
			if _, err := e.syncRecordLocked(ctx, recordID, true); err != nil && !errors.Is(err, ErrExtensionDisabled) {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()

	if dispatched > 0 {
		e.cursorMu.Lock()
		e.nextCursor = (start + dispatched) % len(ids)
		e.cursorMu.Unlock()
	}
	return firstErr
}

func (e *DDNSExtension) SyncRecordByID(ctx context.Context, recordID int64) (bool, error) {
	baseCtx, cancel := e.wrapCtx(ctx)
	defer cancel()
	return e.syncRecordLocked(baseCtx, recordID, false)
}

func (e *DDNSExtension) syncRecordLocked(ctx context.Context, recordID int64, requireEnabled bool) (bool, error) {
	unlock, err := e.acquireRecordLock(ctx, recordID)
	if err != nil {
		return false, err
	}
	defer unlock()

	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !e.isEnabled(ctx) {
		return false, ErrExtensionDisabled
	}

	records, err := e.store.ListDDNSRecords(ctx, true)
	if err != nil {
		return false, err
	}
	var rec *ddns.RecordConfig
	for i := range records {
		if records[i].ID == recordID {
			rec = &records[i]
			break
		}
	}
	if rec == nil {
		return false, fmt.Errorf("DDNS 记录 #%d 不存在", recordID)
	}
	if requireEnabled && !rec.Enabled {
		return false, nil
	}

	cfg, err := e.store.GetConfig(ctx)
	if err != nil {
		return false, err
	}
	acc, ok := findAccount(cfg.Accounts, rec.AccountID)
	if !ok {
		err := fmt.Errorf("关联实例 #%d 不存在", rec.AccountID)
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return false, err
	}
	if acc.InstanceStatus != domain.StatusRunning {
		err := fmt.Errorf("实例 #%d 当前状态为 %s，需 Running 才能同步 DNS", rec.AccountID, acc.InstanceStatus)
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return false, err
	}

	var ip string
	if rec.RecordType == "AAAA" {
		verified, vErr := e.store.IsAccountIPv6Verified(ctx, rec.AccountID)
		if vErr != nil || !verified {
			err := fmt.Errorf("实例 #%d IPv6 地址尚未确认（或最近查询失败），跳过 AAAA 同步", rec.AccountID)
			_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
			return false, err
		}
		ip = strings.TrimSpace(acc.PublicIPv6)
	} else {
		ip = strings.TrimSpace(acc.PublicIP)
	}
	if ip == "" {
		err := fmt.Errorf("实例 #%d 暂无 %s 公网地址", rec.AccountID, rec.RecordType)
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return false, err
	}
	if rec.ProbePort > 0 {
		if err := ddns.ProbeTCP(ctx, ip, rec.ProbePort, 3*time.Second); err != nil {
			wrapErr := fmt.Errorf("TCP 探活 %s:%d 失败: %w", ip, rec.ProbePort, err)
			_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, wrapErr.Error())
			return false, wrapErr
		}
	}

	// Re-check extension enablement and cancellation right before calling Cloudflare API.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !e.isEnabled(ctx) {
		return false, ErrExtensionDisabled
	}

	changed, err := e.client.SyncRecord(ctx, rec.APIToken, rec.ZoneID, rec.Name, rec.RecordType, ip, rec.TTL, rec.Proxied)
	if err != nil {
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return false, err
	}
	_ = e.store.UpdateDDNSStatus(ctx, rec.ID, ip, "")
	if changed {
		_ = e.store.AddLog(ctx, "info", fmt.Sprintf("[扩展:DDNS] %s (%s) -> %s", rec.Name, rec.RecordType, ip))
	}
	return changed, nil
}

func findAccount(accounts []domain.Account, id int64) (domain.Account, bool) {
	for _, a := range accounts {
		if a.ID == id {
			return a, true
		}
	}
	return domain.Account{}, false
}
