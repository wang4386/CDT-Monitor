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
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

type DDNSExtension struct {
	store           *store.Store
	client          *ddns.CloudflareClient
	providers       map[string]ddns.Provider
	logger          *slog.Logger
	isEnabled       func(context.Context) bool
	providerEnabled func(context.Context, string) (bool, error)
	wrapCtx         func(context.Context) (context.Context, context.CancelFunc)

	recLockMu sync.Mutex
	recLocks  map[int64]chan struct{}

	cursorMu   sync.Mutex
	nextCursor int

	disabledLogMu   sync.Mutex
	lastDisabledLog map[int64]time.Time
}

func NewDDNSExtension(st *store.Store, logger *slog.Logger, opts ...ddns.Option) *DDNSExtension {
	if logger == nil {
		logger = slog.Default()
	}
	ext := &DDNSExtension{
		store:           st,
		client:          ddns.NewCloudflareClient(opts...),
		providers:       ddns.NewProviders(),
		logger:          logger,
		recLocks:        make(map[int64]chan struct{}),
		lastDisabledLog: make(map[int64]time.Time),
	}
	ext.isEnabled = func(ctx context.Context) bool {
		if ext.store == nil {
			return false
		}
		val, ok, err := ext.store.GetSetting(ctx, "ext_enabled_ddns")
		return err == nil && ok && (val == "1" || strings.EqualFold(val, "true"))
	}
	ext.providerEnabled = func(ctx context.Context, providerID string) (bool, error) {
		if ext.store == nil {
			return provider.NormalizeProvider(providerID) == domain.ProviderAliyunCDT, nil
		}
		return ext.store.IsProviderEnabled(ctx, providerID)
	}
	ext.wrapCtx = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithCancel(ctx)
	}
	return ext
}

// SetProviderEnabledCheck 可选注入厂商扩展启用检查函数（默认直读 store.IsProviderEnabled）。
func (e *DDNSExtension) SetProviderEnabledCheck(fn func(context.Context, string) (bool, error)) {
	if fn != nil {
		e.providerEnabled = fn
	}
}

func (e *DDNSExtension) isProviderEnabled(ctx context.Context, providerID string) (bool, error) {
	if e.providerEnabled == nil {
		return provider.NormalizeProvider(providerID) == domain.ProviderAliyunCDT, nil
	}
	return e.providerEnabled(ctx, providerID)
}

func (e *DDNSExtension) shouldLogDisabledRecord(recordID int64, now time.Time) bool {
	e.disabledLogMu.Lock()
	defer e.disabledLogMu.Unlock()
	if e.lastDisabledLog == nil {
		e.lastDisabledLog = make(map[int64]time.Time)
	}
	if prev, ok := e.lastDisabledLog[recordID]; ok && now.Sub(prev) < time.Hour {
		return false
	}
	e.lastDisabledLog[recordID] = now
	return true
}

func (e *DDNSExtension) SetLifecycleContext(wrap func(context.Context) (context.Context, context.CancelFunc)) {
	if wrap != nil {
		e.wrapCtx = wrap
	}
}

func (e *DDNSExtension) Meta() Metadata {
	return Metadata{
		ID:          "ddns",
		Name:        "DDNS",
		Description: "根据 ECS 实例公网 IPv4 / IPv6 自动同步 DNS 解析记录（Cloudflare / DNSPod / 阿里云 / 华为云，可选端口就绪探活）",
		Version:     "1.1.0",
		Category:    "network",
		Permissions: []string{"所选 DNS 供应商 API（域名解析读写）", "可选目标实例 TCP 端口探活"},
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

	mux.Handle("GET /api/v1/extensions/ddns/config", guard(e.getConfig))
	mux.Handle("PUT /api/v1/extensions/ddns/config", guard(e.saveConfig))
	mux.Handle("GET /api/v1/extensions/ddns/providers", guard(e.listProviders))
	mux.Handle("GET /api/v1/extensions/ddns/accounts", guard(e.listAccounts))
	mux.Handle("POST /api/v1/extensions/ddns/accounts", guard(e.saveAccount))
	mux.Handle("PUT /api/v1/extensions/ddns/accounts/{id}", guard(e.saveAccount))
	mux.Handle("DELETE /api/v1/extensions/ddns/accounts/{id}", guard(e.deleteAccount))
	mux.Handle("POST /api/v1/extensions/ddns/accounts/test", guard(e.testAccount))
	mux.Handle("GET /api/v1/extensions/ddns/membership", guard(e.membership))
	mux.Handle("GET /api/v1/extensions/ddns/records", guard(e.listRecords))
	mux.Handle("POST /api/v1/extensions/ddns/records", guard(e.saveRecord))
	mux.Handle("PUT /api/v1/extensions/ddns/records/{id}", guard(e.saveRecord))
	mux.Handle("DELETE /api/v1/extensions/ddns/records/{id}", guard(e.deleteRecord))
	mux.Handle("POST /api/v1/extensions/ddns/records/{id}/sync", guard(e.syncRecord))
}

func (e *DDNSExtension) getConfig(w http.ResponseWriter, r *http.Request) {
	configured, err := e.store.HasDefaultDDNSToken(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "get_ddns_config_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"default_token_configured": configured})
}

func (e *DDNSExtension) saveConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		APIToken string `json:"api_token"`
		Clear    bool   `json:"clear"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	token := strings.TrimSpace(req.APIToken)
	if !req.Clear && token == "" {
		writeError(w, http.StatusBadRequest, "missing_token", "Cloudflare API Token 不能为空")
		return
	}
	if req.Clear {
		token = ""
	}
	if err := e.store.SetDefaultDDNSToken(r.Context(), token); err != nil {
		writeError(w, http.StatusInternalServerError, "save_ddns_config_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"default_token_configured": !req.Clear})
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
		if errors.Is(err, provider.ErrDisabled) {
			writeError(w, http.StatusForbidden, "extension_disabled", err.Error())
			return
		}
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
			if _, err := e.syncRecordLocked(ctx, recordID, true); err != nil && !errors.Is(err, ErrExtensionDisabled) && !errors.Is(err, provider.ErrDisabled) {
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

	// Legacy records (no provider account) resolve a Cloudflare token from
	// the record itself or the global default; account-backed records skip
	// this entirely and authenticate through their provider account.
	var token string
	if rec.ProviderAccountID == 0 {
		token = strings.TrimSpace(rec.APIToken)
		if token == "" {
			defToken, tErr := e.store.GetDefaultDDNSToken(ctx)
			if tErr != nil {
				_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, tErr.Error())
				return false, tErr
			}
			token = strings.TrimSpace(defToken)
		}
		if token == "" {
			err := errors.New("未配置 Cloudflare API Token")
			_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, err.Error())
			return false, err
		}
	}

	cfg, err := e.store.GetConfig(ctx)
	if err != nil {
		return false, err
	}

	candidates := rec.AccountIDs
	if len(candidates) == 0 && rec.AccountID > 0 {
		candidates = []int64{rec.AccountID}
	}
	if len(candidates) == 0 {
		err := errors.New("未绑定任何目标实例")
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, err.Error())
		return false, err
	}

	// Gather every member's state, then let the record's strategy decide.
	// Schedule linkage: members outside their advanced-schedule window are
	// filtered out, and a member about to be stopped yields early.
	loc := time.Local
	if cfg.Timezone != "" {
		if l, lErr := time.LoadLocation(cfg.Timezone); lErr == nil {
			loc = l
		}
	}
	now := time.Now().In(loc)
	infos := make([]candidateInfo, 0, len(candidates))
	accountsByID := make(map[int64]domain.Account, len(candidates))
	disabledCount := 0
	for _, candID := range candidates {
		info := candidateInfo{ID: candID, InWindow: true}
		acc, ip, candErr := e.resolveHealthyCandidate(ctx, cfg.Accounts, rec, candID)
		if candErr != nil {
			info.Reason = candErr.Error()
			if errors.Is(candErr, provider.ErrDisabled) {
				disabledCount++
			}
		} else {
			info.Healthy = true
			info.IP = ip
			info.UsedGB = acc.TrafficUsed
			// 额度回退：手动 max_traffic 优先，留空时用厂商 API 推导的 auto_quota
			// （AWS 光帆的套餐额度在监控周期里写入）。两者都未如则为 0。
			if acc.MaxTraffic > 0 {
				info.MaxGB = acc.MaxTraffic
			} else {
				info.MaxGB = acc.AutoQuota
			}
			if provider.CapabilitiesForAccount(acc).ScheduledPower {
				info.InWindow, info.StopSoon = scheduleWindow(acc.StartCron, acc.StopCron, now)
			}
			accountsByID[candID] = acc
		}
		infos = append(infos, info)
	}
	choice := chooseCandidate(rec, infos)
	if choice.Index < 0 {
		reasons := make([]string, 0, len(infos))
		for _, info := range infos {
			switch {
			case !info.Healthy:
				reasons = append(reasons, info.Reason)
			case !info.InWindow:
				reasons = append(reasons, fmt.Sprintf("#%d 不在编排时段内", info.ID))
			}
		}
		if len(infos) > 0 && disabledCount == len(infos) {
			msg := fmt.Sprintf("所有绑定实例所属扩展均已停用，已暂停同步: %s", strings.Join(reasons, "; "))
			_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, msg)
			if e.shouldLogDisabledRecord(rec.ID, time.Now()) {
				_ = e.store.AddLog(ctx, "warning", fmt.Sprintf("[扩展:DDNS] %s (%s) %s", rec.Name, rec.RecordType, msg))
			}
			if requireEnabled {
				return false, nil
			}
			return false, fmt.Errorf("%w: %s", provider.ErrDisabled, msg)
		}
		combinedErr := fmt.Errorf("所有编排实例均不可用: %s", strings.Join(reasons, "; "))
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, combinedErr.Error())
		return false, combinedErr
	}
	chosen := accountsByID[infos[choice.Index].ID]
	chosenIP := infos[choice.Index].IP

	// Re-check extension and provider enablement and cancellation right before calling DNS API.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !e.isEnabled(ctx) {
		return false, ErrExtensionDisabled
	}
	provEnabled, provErr := e.isProviderEnabled(ctx, chosen.Provider)
	if provErr != nil {
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, provErr.Error())
		return false, provErr
	}
	if !provEnabled {
		disabledErr := fmt.Errorf("%w: 实例 #%d 所属扩展（%s）已停用，已中止 DNS 写入", provider.ErrDisabled, chosen.ID, provider.DisplayName(chosen.Provider))
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, disabledErr.Error())
		if e.shouldLogDisabledRecord(rec.ID, time.Now()) {
			_ = e.store.AddLog(ctx, "warning", fmt.Sprintf("[扩展:DDNS] %s (%s) %s", rec.Name, rec.RecordType, disabledErr.Error()))
		}
		return false, disabledErr
	}

	var changed bool
	if rec.ProviderAccountID > 0 {
		changed, err = e.syncViaProviderAccount(ctx, rec, chosenIP)
	} else {
		changed, err = e.client.SyncRecord(ctx, token, rec.ZoneID, rec.Name, rec.RecordType, chosenIP, rec.TTL, rec.Proxied)
	}
	if err != nil {
		_ = e.store.UpdateDDNSStatus(ctx, rec.ID, rec.ActiveAccountID, rec.LastIP, err.Error())
		return false, err
	}
	_ = e.store.UpdateDDNSStatus(ctx, rec.ID, chosen.ID, chosenIP, "")
	if changed {
		msg := fmt.Sprintf("[扩展:DDNS] %s (%s) -> %s (实例 #%d)", rec.Name, rec.RecordType, chosenIP, chosen.ID)
		if chosen.ID != rec.ActiveAccountID && choice.Reason != "" && (rec.Strategy != "priority" || strings.HasPrefix(choice.Reason, "编排联动")) {
			msg += "：" + choice.Reason
		}
		_ = e.store.AddLog(ctx, "info", msg)
	}
	return changed, nil
}

func (e *DDNSExtension) resolveHealthyCandidate(ctx context.Context, accounts []domain.Account, rec *ddns.RecordConfig, accountID int64) (domain.Account, string, error) {
	acc, ok := findAccount(accounts, accountID)
	if !ok {
		return domain.Account{}, "", fmt.Errorf("#%d 不存在", accountID)
	}
	enabled, enErr := e.isProviderEnabled(ctx, acc.Provider)
	if enErr != nil {
		return domain.Account{}, "", fmt.Errorf("#%d 检查厂商扩展状态失败: %w", accountID, enErr)
	}
	if !enabled {
		return domain.Account{}, "", fmt.Errorf("%w: #%d 所属扩展（%s）已停用", provider.ErrDisabled, accountID, provider.DisplayName(acc.Provider))
	}
	// 能力闸门：dns_linkage 为假的厂商不得进入 DDNS 候选池。
	if !provider.CapabilitiesForAccount(acc).DNSLinkage {
		return domain.Account{}, "", fmt.Errorf("#%d 所属厂商不支持 DNS 联动", accountID)
	}
	if acc.InstanceStatus != domain.StatusRunning {
		return domain.Account{}, "", fmt.Errorf("#%d %s", accountID, acc.InstanceStatus)
	}
	var ip string
	if rec.RecordType == "AAAA" {
		verified, vErr := e.store.IsAccountIPv6Verified(ctx, accountID)
		if vErr != nil || !verified {
			return domain.Account{}, "", fmt.Errorf("#%d IPv6 未确认", accountID)
		}
		ip = strings.TrimSpace(acc.PublicIPv6)
	} else {
		ip = strings.TrimSpace(acc.PublicIP)
	}
	if ip == "" {
		return domain.Account{}, "", fmt.Errorf("#%d 暂无 %s 公网地址", accountID, rec.RecordType)
	}
	if rec.ProbePort > 0 {
		if err := ddns.ProbeTCP(ctx, ip, rec.ProbePort, 3*time.Second); err != nil {
			return domain.Account{}, "", fmt.Errorf("#%d 探活 %s:%d 失败", accountID, ip, rec.ProbePort)
		}
	}
	return acc, ip, nil
}

func findAccount(accounts []domain.Account, id int64) (domain.Account, bool) {
	for _, a := range accounts {
		if a.ID == id {
			return a, true
		}
	}
	return domain.Account{}, false
}
