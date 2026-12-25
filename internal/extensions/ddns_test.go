package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestDDNSExtensionDisabledByDefaultAndLifecycle(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-1", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-1", MaxTraffic: 200, SiteType: "china", Remark: "HK-1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	acctID := accts[0].ID
	if err := st.UpdateRuntimeWithIPs(ctx, acctID, 12.5, domain.StatusRunning, "1.2.3.4", "2001:db8::1", time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}

	var cfRequests int
	var patchCount int
	currentCF := map[string]any{}
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfRequests++
		if r.Header.Get("Authorization") != "Bearer cf-secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			var list []any
			if len(currentCF) > 0 {
				list = append(list, currentCF)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": list})
		case http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "cf-rec-1"
			currentCF = body
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": currentCF})
		case http.MethodPatch:
			patchCount++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "cf-rec-1"
			currentCF = body
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": currentCF})
		case http.MethodPut:
			t.Fatalf("unexpected PUT instead of PATCH")
		}
	}))
	defer cfSrv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ddnsExt := NewDDNSExtension(st, logger, ddns.WithBaseURL(cfSrv.URL), ddns.WithHTTPClient(cfSrv.Client()))
	mgr := NewManager(st, logger, ddnsExt)

	mux := http.NewServeMux()
	passthrough := func(_ string, next http.Handler) http.Handler { return next }
	mgr.RegisterRoutes(mux, passthrough)

	// 1. Default disabled: list returns enabled=false, ddns endpoints return 404, RunOnce skips Tick.
	list := mgr.List(ctx)
	if len(list) != 1 || list[0].ID != "ddns" || list[0].Enabled {
		t.Fatalf("expected ddns extension disabled by default, got %+v", list)
	}
	reqDisabled := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/ddns/records", nil)
	recDisabled := httptest.NewRecorder()
	mux.ServeHTTP(recDisabled, reqDisabled)
	if recDisabled.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when disabled, got %d %s", recDisabled.Code, recDisabled.Body.String())
	}

	// Pre-insert a record while disabled and confirm RunOnce does NOT hit Cloudflare.
	recID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "hk.example.com", ZoneID: "z1", APIToken: "cf-secret-token",
		RecordType: "A", TTL: 60, AccountID: acctID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.RunOnce(ctx)
	if cfRequests != 0 {
		t.Fatalf("disabled extension must not call Cloudflare during RunOnce, got %d requests", cfRequests)
	}

	// 2. Enable extension and verify SaveConfig does NOT reset ext_enabled_ddns.
	reqEn := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/ddns/enable", nil)
	recEn := httptest.NewRecorder()
	mux.ServeHTTP(recEn, reqEn)
	if recEn.Code != http.StatusOK || !mgr.IsEnabled(ctx, "ddns") {
		t.Fatalf("enable failed: code=%d body=%s", recEn.Code, recEn.Body.String())
	}
	cfg, _ := st.GetConfig(ctx)
	if err := st.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if !mgr.IsEnabled(ctx, "ddns") {
		t.Fatal("SaveConfig wiped ext_enabled_ddns")
	}

	// 3. GET records hides api_token but marks token_configured=true.
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/ddns/records", nil)
	recList := httptest.NewRecorder()
	mux.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK || strings.Contains(recList.Body.String(), "cf-secret-token") || !strings.Contains(recList.Body.String(), `"token_configured":true`) {
		t.Fatalf("unexpected records list: code=%d body=%s", recList.Code, recList.Body.String())
	}

	// 4. PUT record with blank api_token preserves secret and updates probe_port cleanly.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	openPort := ln.Addr().(*net.TCPAddr).Port
	ln.Close() // closed port -> probe should block sync when enabled

	// Update with openPort while closed to verify TCP probe failure blocks DNS write.
	reqUpd := httptest.NewRequest(http.MethodPut, "/api/v1/extensions/ddns/records/1",
		strings.NewReader(`{"name":"hk.example.com","zone_id":"z1","record_type":"A","ttl":60,"probe_port":`+strconv.Itoa(openPort)+`,"account_id":`+strconv.Itoa(int(acctID))+`,"enabled":true}`))
	recUpd := httptest.NewRecorder()
	mux.ServeHTTP(recUpd, reqUpd)
	if recUpd.Code != http.StatusOK {
		t.Fatalf("update record failed: %d %s", recUpd.Code, recUpd.Body.String())
	}
	_ = st.UpdateRuntimeWithIPs(ctx, acctID, 12.5, domain.StatusRunning, "127.0.0.1", "2001:db8::1", time.Now(), time.Now())
	if _, err := ddnsExt.SyncRecordByID(ctx, recID); err == nil {
		t.Fatal("expected SyncRecordByID to fail when TCP probe port is closed")
	}

	// Re-update probe_port to 0 and run RunOnce -> creates Cloudflare A record.
	_, err = st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		ID: recID, Name: "hk.example.com", ZoneID: "z1",
		RecordType: "A", TTL: 60, ProbePort: 0, AccountID: acctID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.RunOnce(ctx)
	if currentCF["content"] != "127.0.0.1" {
		t.Fatalf("expected Cloudflare record synced to 127.0.0.1, got %#v", currentCF)
	}

	// Change IP to 5.6.7.8 and POST manual sync -> uses PATCH.
	_ = st.UpdateRuntimeWithIPs(ctx, acctID, 12.5, domain.StatusRunning, "5.6.7.8", "", time.Now(), time.Now())
	reqSync := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/ddns/records/1/sync", nil)
	recSync := httptest.NewRecorder()
	mux.ServeHTTP(recSync, reqSync)
	if recSync.Code != http.StatusOK || patchCount != 1 || currentCF["content"] != "5.6.7.8" {
		t.Fatalf("manual sync PATCH failed: code=%d patchCount=%d cf=%#v body=%s", recSync.Code, patchCount, currentCF, recSync.Body.String())
	}

	// 5. Disable extension -> route returns 404 again.
	reqDis := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/ddns/disable", nil)
	recDis := httptest.NewRecorder()
	mux.ServeHTTP(recDis, reqDis)
	if recDis.Code != http.StatusOK || mgr.IsEnabled(ctx, "ddns") {
		t.Fatalf("disable failed: %d", recDis.Code)
	}
	reqAfter := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/ddns/records", nil)
	recAfter := httptest.NewRecorder()
	mux.ServeHTTP(recAfter, reqAfter)
	if recAfter.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after disable, got %d", recAfter.Code)
	}
}

func TestDDNSValidationTargetResetAndUnverifiedIPv6(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-1", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-1", MaxTraffic: 200, SiteType: "china", Remark: "HK-1"},
			{AccessKeyID: "LTAI-2", AccessKeySecret: "sec-2", RegionID: "cn-hongkong", InstanceID: "i-hk-2", MaxTraffic: 200, SiteType: "china", Remark: "HK-2"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	acct1, acct2 := accts[0].ID, accts[1].ID
	_ = st.UpdateRuntimeWithIPs(ctx, acct1, 10, domain.StatusRunning, "1.1.1.1", "2001:db8::1", time.Now(), time.Now())

	var cfCalls int
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfCalls++
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []any{}})
	}))
	defer cfSrv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ddnsExt := NewDDNSExtension(st, logger, ddns.WithBaseURL(cfSrv.URL), ddns.WithHTTPClient(cfSrv.Client()))
	mgr := NewManager(st, logger, ddnsExt)
	_ = mgr.SetEnabled(ctx, "ddns", true)

	// 1. Save AAAA record + reject duplicate (same zone/name/type on another account).
	id1, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "v6.example.com", ZoneID: "Z1", APIToken: "tok-1",
		RecordType: "AAAA", Proxied: true, TTL: 60, AccountID: acct1, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, dupErr := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "V6.EXAMPLE.COM", ZoneID: "z1", APIToken: "tok-2",
		RecordType: "aaaa", TTL: 60, AccountID: acct2, Enabled: true,
	}); dupErr == nil {
		t.Fatal("expected duplicate zone/name/type DDNS error")
	}

	// Verify proxied normalized TTL to 1.
	recs, _ := st.ListDDNSRecords(ctx, true)
	if recs[0].TTL != 1 {
		t.Fatalf("expected proxied TTL normalized to 1, got %d", recs[0].TTL)
	}

	// 2. When IPv6 is unverified (default or lookup failure), AAAA sync is refused without hitting Cloudflare.
	if _, syncErr := ddnsExt.SyncRecordByID(ctx, id1); syncErr == nil || cfCalls != 0 {
		t.Fatalf("expected AAAA sync blocked when IPv6 unverified by default (err=%v, cfCalls=%d)", syncErr, cfCalls)
	}
	_ = st.SetAccountIPv6Verified(ctx, acct1, false)
	if _, syncErr := ddnsExt.SyncRecordByID(ctx, id1); syncErr == nil || cfCalls != 0 {
		t.Fatalf("expected AAAA sync blocked when IPv6 explicitly unverified (err=%v, cfCalls=%d)", syncErr, cfCalls)
	}

	// Verify last_error got populated, then change target hostname with blank token -> preserves tok-1 AND clears last_error.
	recsBefore, _ := st.ListDDNSRecords(ctx, true)
	if recsBefore[0].LastError == "" {
		t.Fatal("expected last_error recorded for unverified IPv6")
	}
	if _, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		ID: id1, Name: "v6-new.example.com", ZoneID: "Z1",
		RecordType: "AAAA", Proxied: true, TTL: 60, AccountID: acct1, Enabled: true,
	}); err != nil {
		t.Fatalf("update with target change & blank token failed: %v", err)
	}
	recsAfter, _ := st.ListDDNSRecords(ctx, true)
	if recsAfter[0].APIToken != "tok-1" {
		t.Fatalf("expected blank-token update to preserve tok-1, got %q", recsAfter[0].APIToken)
	}
	if recsAfter[0].LastError != "" || recsAfter[0].LastIP != "" {
		t.Fatalf("expected sync status cleared on target change, got ip=%q err=%q", recsAfter[0].LastIP, recsAfter[0].LastError)
	}

	// 3. Disabling DDNS cancels an in-flight manual sync before Cloudflare write.
	started := make(chan struct{})
	release := make(chan struct{})
	var writes int
	slowCF := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
		}
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []any{}})
	}))
	defer slowCF.Close()
	defer close(release)

	ddnsExt.SetClient(ddns.NewCloudflareClient(ddns.WithBaseURL(slowCF.URL), ddns.WithHTTPClient(slowCF.Client())))
	_ = st.SetAccountIPv6Verified(ctx, acct1, true)
	errCh := make(chan error, 1)
	go func() {
		_, sErr := ddnsExt.SyncRecordByID(ctx, id1)
		errCh <- sErr
	}()
	<-started
	if err := mgr.SetEnabled(ctx, "ddns", false); err != nil {
		t.Fatal(err)
	}
	if syncErr := <-errCh; syncErr == nil || writes != 0 {
		t.Fatalf("expected cancelled sync and 0 writes on disable, got err=%v writes=%d", syncErr, writes)
	}
}

func TestDDNSGlobalTokenAndPriorityFailover(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-1", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-1", MaxTraffic: 200, SiteType: "china", Remark: "Primary-HK"},
			{AccessKeyID: "LTAI-2", AccessKeySecret: "sec-2", RegionID: "ap-southeast-1", InstanceID: "i-sg-2", MaxTraffic: 200, SiteType: "china", Remark: "Backup-SG"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	primaryID, backupID := accts[0].ID, accts[1].ID

	// Primary starts Stopped, backup is Running.
	_ = st.UpdateRuntimeWithIPs(ctx, primaryID, 5, domain.StatusStopped, "10.0.0.1", "", time.Now(), time.Now())
	_ = st.UpdateRuntimeWithIPs(ctx, backupID, 5, domain.StatusRunning, "10.0.0.2", "", time.Now(), time.Now())

	currentCF := map[string]any{}
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer global-cf-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			var list []any
			if len(currentCF) > 0 {
				list = append(list, currentCF)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": list})
		case http.MethodPost, http.MethodPatch:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "cf-rec-failover"
			currentCF = body
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": currentCF})
		}
	}))
	defer cfSrv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ddnsExt := NewDDNSExtension(st, logger, ddns.WithBaseURL(cfSrv.URL), ddns.WithHTTPClient(cfSrv.Client()))
	mgr := NewManager(st, logger, ddnsExt)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux, func(_ string, next http.Handler) http.Handler { return next })
	_ = mgr.SetEnabled(ctx, "ddns", true)

	// Set global token via HTTP config endpoint.
	reqCfg := httptest.NewRequest(http.MethodPut, "/api/v1/extensions/ddns/config", strings.NewReader(`{"api_token":"global-cf-secret"}`))
	recCfg := httptest.NewRecorder()
	mux.ServeHTTP(recCfg, reqCfg)
	if recCfg.Code != http.StatusOK {
		t.Fatalf("save global ddns config failed: %d %s", recCfg.Code, recCfg.Body.String())
	}

	// Create record without per-record token, ordered [primaryID, backupID].
	recID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "edge.example.com", ZoneID: "z-edge", RecordType: "A", TTL: 60,
		AccountIDs: []int64{primaryID, backupID}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Primary is Stopped -> fails over to Backup-SG and marks ActiveAccountID = backupID.
	if _, err := ddnsExt.SyncRecordByID(ctx, recID); err != nil {
		t.Fatalf("expected failover sync to succeed: %v", err)
	}
	if currentCF["content"] != "10.0.0.2" {
		t.Fatalf("expected IP 10.0.0.2 on backup failover, got %#v", currentCF["content"])
	}
	recs, _ := st.ListDDNSRecords(ctx, false)
	if recs[0].ActiveAccountID != backupID || recs[0].LastIP != "10.0.0.2" {
		t.Fatalf("expected active_account_id=%d last_ip=10.0.0.2, got %+v", backupID, recs[0])
	}

	// 2. Primary recovers to Running -> automatically switches back to Primary-HK!
	_ = st.UpdateRuntimeWithIPs(ctx, primaryID, 5, domain.StatusRunning, "10.0.0.1", "", time.Now(), time.Now())
	if _, err := ddnsExt.SyncRecordByID(ctx, recID); err != nil {
		t.Fatalf("expected failback sync to succeed: %v", err)
	}
	if currentCF["content"] != "10.0.0.1" {
		t.Fatalf("expected failback IP 10.0.0.1, got %#v", currentCF["content"])
	}
	recs, _ = st.ListDDNSRecords(ctx, false)
	if recs[0].ActiveAccountID != primaryID || recs[0].LastIP != "10.0.0.1" {
		t.Fatalf("expected failback active_account_id=%d last_ip=10.0.0.1, got %+v", primaryID, recs[0])
	}
}

func TestLightsailExtensionMetadataAndNoLifecycleAware(t *testing.T) {
	ext := NewLightsailExtension()
	meta := ext.Meta()
	if meta.ID != domain.ProviderAWSLightsail {
		t.Fatalf("meta.ID = %q, want %q", meta.ID, domain.ProviderAWSLightsail)
	}
	if meta.HasSettings == nil || *meta.HasSettings {
		t.Fatalf("lightsail HasSettings must be explicitly false, got %v", meta.HasSettings)
	}
	if _, ok := any(ext).(lifecycleAware); ok {
		t.Fatal("LightsailExtension must NOT implement lifecycleAware")
	}
}

func TestDDNSSkipsDisabledProviderDoubleChecksAndFiltersMembership(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err := st.SetSetting(ctx, provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "true"); err != nil {
		t.Fatal(err)
	}
	if err := st.Setup(ctx, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-1", AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 500},
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-2", AccessKeySecret: "s", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	awsID, aliyunID := accts[0].ID, accts[1].ID
	_ = st.UpdateRuntimeWithIPs(ctx, awsID, 1, domain.StatusRunning, "198.51.100.1", "", time.Now(), time.Now())
	_ = st.UpdateRuntimeWithIPs(ctx, aliyunID, 1, domain.StatusRunning, "203.0.113.2", "", time.Now(), time.Now())

	mixedRecID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "mix.example.com", ZoneID: "z1", APIToken: "cf-tok", RecordType: "A", TTL: 60,
		AccountIDs: []int64{awsID, aliyunID}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	onlyAWSRecID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "aws.example.com", ZoneID: "z1", APIToken: "cf-tok", RecordType: "A", TTL: 60,
		AccountIDs: []int64{awsID}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 停用光帆。
	if err := st.SetSetting(ctx, provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "false"); err != nil {
		t.Fatal(err)
	}
	_ = st.SetSetting(ctx, "ext_enabled_ddns", "true")

	var writes int
	currentIP := ""
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []any{}})
		case http.MethodPost, http.MethodPatch:
			writes++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			currentIP, _ = body["content"].(string)
			body["id"] = "cf-1"
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": body})
		}
	}))
	defer cfSrv.Close()

	ext := NewDDNSExtension(st, slog.New(slog.NewTextHandler(io.Discard, nil)), ddns.WithBaseURL(cfSrv.URL), ddns.WithHTTPClient(cfSrv.Client()))

	// 1) 混布记录跳过已停用光帆，切到阿里云。
	if _, err := ext.SyncRecordByID(ctx, mixedRecID); err != nil {
		t.Fatalf("mixed sync failed: %v", err)
	}
	if currentIP != "203.0.113.2" {
		t.Fatalf("expected aliyun IP 203.0.113.2, got %q", currentIP)
	}

	// 2) 全停用候选手动同步报 ErrDisabled，后台 Tick 返回 nil 且日志节流。
	writes = 0
	if _, err := ext.SyncRecordByID(ctx, onlyAWSRecID); !errors.Is(err, provider.ErrDisabled) || writes != 0 {
		t.Fatalf("all-disabled manual sync err=%v writes=%d, want ErrDisabled/0", err, writes)
	}
	if _, err := ext.syncRecordLocked(ctx, onlyAWSRecID, true); err != nil {
		t.Fatalf("all-disabled background sync should return nil, got %v", err)
	}

	// 3) 写 DNS 前二次确认：候选检查时为 true，写入前变为 false -> 中止写入，不调用 Cloudflare。
	calls := 0
	ext.SetProviderEnabledCheck(func(_ context.Context, id string) (bool, error) {
		if id != domain.ProviderAWSLightsail {
			return true, nil
		}
		calls++
		return calls == 1, nil
	})
	writes = 0
	if _, err := ext.SyncRecordByID(ctx, onlyAWSRecID); !errors.Is(err, provider.ErrDisabled) || writes != 0 {
		t.Fatalf("pre-write recheck err=%v writes=%d, want ErrDisabled/0", err, writes)
	}

	// 4) membership 过滤已停用光帆，仅保留阿里云。
	ext.SetProviderEnabledCheck(st.IsProviderEnabled)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/ddns/membership", nil)
	rec := httptest.NewRecorder()
	ext.membership(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("membership status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Membership map[string]any `json:"membership"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, exists := payload.Membership[strconv.FormatInt(awsID, 10)]; exists {
		t.Fatalf("membership leaked disabled lightsail account: %s", rec.Body.String())
	}
	if _, exists := payload.Membership[strconv.FormatInt(aliyunID, 10)]; !exists {
		t.Fatalf("membership missing enabled aliyun account: %s", rec.Body.String())
	}
}
