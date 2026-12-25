package extensions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/provider"
)

// syncViaProviderAccount resolves the record's zone through its provider
// account and pushes the chosen IP via that provider's engine.
func (e *DDNSExtension) syncViaProviderAccount(ctx context.Context, rec *ddns.RecordConfig, ip string) (bool, error) {
	acct, err := e.store.GetProviderAccount(ctx, rec.ProviderAccountID, true)
	if err != nil {
		return false, err
	}
	provider, ok := e.providers[acct.Provider]
	if !ok {
		return false, fmt.Errorf("不支持的 DNS 供应商: %s", acct.Provider)
	}
	zone, err := provider.ResolveZone(ctx, acct.Credentials, rec.Name)
	if err != nil {
		return false, err
	}
	if rec.ZoneID != zone.ID {
		_ = e.store.UpdateDDNSZone(ctx, rec.ID, zone.ID)
	}
	return provider.SyncRecord(ctx, acct.Credentials, zone, rec.Name, rec.RecordType, ip, rec.TTL, rec.Proxied)
}

func (e *DDNSExtension) listProviders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"providers": ddns.Providers()})
}

func (e *DDNSExtension) listAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := e.store.ListProviderAccounts(r.Context(), false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_ddns_accounts_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

func (e *DDNSExtension) saveAccount(w http.ResponseWriter, r *http.Request) {
	var req ddns.ProviderAccount
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if r.Method == http.MethodPut {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_id", "无效的账号 ID")
			return
		}
		req.ID = id
		// Provider is immutable: credentials are provider-shaped.
		existing, err := e.store.GetProviderAccount(r.Context(), id, false)
		if err != nil {
			writeError(w, http.StatusBadRequest, "save_ddns_account_failed", err.Error())
			return
		}
		req.Provider = existing.Provider
	} else {
		req.ID = 0
	}
	id, err := e.store.SaveProviderAccount(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "save_ddns_account_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (e *DDNSExtension) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_id", "无效的账号 ID")
		return
	}
	if err := e.store.DeleteProviderAccount(r.Context(), id); err != nil {
		writeError(w, http.StatusBadRequest, "delete_ddns_account_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// testAccount validates provider credentials against the provider's live API.
// With account_id it starts from the stored credentials; any non-blank
// credential in the body overrides the stored value, so an edit form can be
// tested before it is saved.
func (e *DDNSExtension) testAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID            int64             `json:"account_id"`
		Provider             string            `json:"provider"`
		Credentials          map[string]string `json:"credentials"`
		UseStoredGlobalToken bool              `json:"use_stored_global_token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	providerID := strings.TrimSpace(req.Provider)
	creds := map[string]string{}
	if req.UseStoredGlobalToken {
		stored, tErr := e.store.GetDefaultDDNSToken(r.Context())
		if tErr != nil {
			writeError(w, http.StatusBadRequest, "test_ddns_account_failed", tErr.Error())
			return
		}
		if stored == "" {
			writeError(w, http.StatusBadRequest, "test_ddns_account_failed", "尚未配置全局 Cloudflare 密钥")
			return
		}
		providerID = "cloudflare"
		creds["api_token"] = stored
	}
	if req.AccountID > 0 {
		acct, err := e.store.GetProviderAccount(r.Context(), req.AccountID, true)
		if err != nil {
			writeError(w, http.StatusBadRequest, "test_ddns_account_failed", err.Error())
			return
		}
		providerID = acct.Provider
		for k, v := range acct.Credentials {
			creds[k] = v
		}
	}
	for k, v := range req.Credentials {
		if strings.TrimSpace(v) != "" {
			creds[k] = strings.TrimSpace(v)
		}
	}
	provider, ok := e.providers[providerID]
	if !ok {
		writeError(w, http.StatusBadRequest, "test_ddns_account_failed", "不支持的 DNS 供应商: "+providerID)
		return
	}
	summary, err := provider.Validate(r.Context(), creds)
	if err != nil {
		writeError(w, http.StatusBadGateway, "test_ddns_account_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary})
}

// membership reports, per cloud instance id, the first enabled DDNS record
// that contains it — used for the dashboard card marker.
// Accounts whose provider extension is disabled are omitted.
func (e *DDNSExtension) membership(w http.ResponseWriter, r *http.Request) {
	records, err := e.store.ListDDNSRecords(r.Context(), false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ddns_membership_failed", err.Error())
		return
	}
	accounts, err := e.store.ListAccounts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ddns_membership_failed", err.Error())
		return
	}
	providerEnabled := make(map[string]bool)
	enabledAccount := make(map[int64]bool, len(accounts))
	for _, acc := range accounts {
		p := provider.NormalizeProvider(acc.Provider)
		en, ok := providerEnabled[p]
		if !ok {
			en, err = e.isProviderEnabled(r.Context(), p)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "ddns_membership_failed", err.Error())
				return
			}
			providerEnabled[p] = en
		}
		enabledAccount[acc.ID] = en
	}
	type membershipEntry struct {
		RecordID int64  `json:"record_id"`
		Name     string `json:"name"`
		Color    string `json:"color"`
	}
	out := map[string]membershipEntry{}
	for _, rec := range records {
		if !rec.Enabled {
			continue
		}
		ids := rec.AccountIDs
		if len(ids) == 0 && rec.AccountID > 0 {
			ids = []int64{rec.AccountID}
		}
		for _, id := range ids {
			if !enabledAccount[id] {
				continue
			}
			key := strconv.FormatInt(id, 10)
			if _, exists := out[key]; !exists {
				out[key] = membershipEntry{RecordID: rec.ID, Name: rec.Name, Color: rec.Color}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"membership": out})
}
