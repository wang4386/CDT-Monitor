package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/engine"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestExtensionsHTTPAuthCSRFAndDefaultDisabled(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-http", AccessKeySecret: "secret-http", RegionID: "cn-hongkong", InstanceID: "i-http", MaxTraffic: 200, SiteType: "china"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, nil, nil, logger, 1)
	srv := New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)

	// 1. Unauthenticated access rejected with 401.
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/v1/extensions", nil)
	recUnauth := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", recUnauth.Code)
	}

	// Login to obtain admin session + CSRF cookie.
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"Strong-Password-42!"}`))
	reqLogin.Header.Set("Content-Type", "application/json")
	recLogin := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	cookies := recLogin.Result().Cookies()
	var csrf string
	for _, c := range cookies {
		if c.Name == "cdt_csrf" {
			csrf = c.Value
		}
	}
	if csrf == "" {
		t.Fatal("missing cdt_csrf cookie")
	}

	doAuthed := func(method, path, body string, withCSRF bool) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != "" {
			rBody = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rBody)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if withCSRF {
			req.Header.Set("X-CDT-CSRF", csrf)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 2. List extensions -> ddns, terminal, and aws_lightsail present, all disabled by default.
	recList := doAuthed(http.MethodGet, "/api/v1/extensions", "", false)
	if recList.Code != http.StatusOK {
		t.Fatalf("list extensions failed: %d %s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Extensions []struct {
			ID          string `json:"id"`
			Enabled     bool   `json:"enabled"`
			HasSettings *bool  `json:"has_settings"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil || len(listResp.Extensions) != 3 ||
		listResp.Extensions[0].ID != "ddns" || listResp.Extensions[0].Enabled ||
		listResp.Extensions[1].ID != "terminal" || listResp.Extensions[1].Enabled ||
		listResp.Extensions[2].ID != domain.ProviderAWSLightsail || listResp.Extensions[2].Enabled {
		t.Fatalf("unexpected extensions payload: %s", recList.Body.String())
	}
	if listResp.Extensions[2].HasSettings == nil || *listResp.Extensions[2].HasSettings {
		t.Fatalf("aws_lightsail extension must report has_settings=false, got %s", recList.Body.String())
	}

	// 3. Disabled extension routes return 404.
	if rec404 := doAuthed(http.MethodGet, "/api/v1/extensions/ddns/records", "", false); rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on disabled ddns route, got %d", rec404.Code)
	}
	if rec404 := doAuthed(http.MethodGet, "/api/v1/extensions/terminal/profiles", "", false); rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on disabled terminal route, got %d", rec404.Code)
	}

	// 4. Mutating without CSRF rejected with 403.
	if recCSRF := doAuthed(http.MethodPost, "/api/v1/extensions/ddns/enable", "{}", false); recCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 missing CSRF, got %d", recCSRF.Code)
	}

	// 5. Enable ddns with CSRF, create & list record (secret masked), then disable.
	if recEn := doAuthed(http.MethodPost, "/api/v1/extensions/ddns/enable", "{}", true); recEn.Code != http.StatusOK {
		t.Fatalf("enable ddns failed: %d %s", recEn.Code, recEn.Body.String())
	}
	if recAdd := doAuthed(http.MethodPost, "/api/v1/extensions/ddns/records", `{"name":"hk.example.com","zone_id":"z1","api_token":"cf-http-secret","record_type":"A","ttl":60,"account_id":1,"enabled":true}`, true); recAdd.Code != http.StatusOK {
		t.Fatalf("create ddns record failed: %d %s", recAdd.Code, recAdd.Body.String())
	}
	recRecords := doAuthed(http.MethodGet, "/api/v1/extensions/ddns/records", "", false)
	if recRecords.Code != http.StatusOK || strings.Contains(recRecords.Body.String(), "cf-http-secret") {
		t.Fatalf("unexpected records response: %d %s", recRecords.Code, recRecords.Body.String())
	}
	if recDis := doAuthed(http.MethodPost, "/api/v1/extensions/ddns/disable", "{}", true); recDis.Code != http.StatusOK {
		t.Fatalf("disable ddns failed: %d", recDis.Code)
	}
}

// Terminal routes must reject API keys outright — even a key carrying an
// "admin" scope — while an admin session passes the guard and only fails
// later at the re-auth window check (Plan 05 §11-2).
func TestTerminalRoutesRejectAPIKeys(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(t.Context(), domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-http", AccessKeySecret: "secret-http", RegionID: "cn-hongkong", InstanceID: "i-http", MaxTraffic: 200, SiteType: "china"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, nil, nil, logger, 1)
	srv := New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)

	// Worst case: an API key whose scopes include "admin", created directly
	// in the store (the HTTP API refuses to mint such keys).
	_, apiToken, err := st.CreateAPIKey(t.Context(), "evil", []string{"admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	reqLogin := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"Strong-Password-42!"}`))
	reqLogin.Header.Set("Content-Type", "application/json")
	recLogin := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	cookies := recLogin.Result().Cookies()
	var csrf string
	for _, c := range cookies {
		if c.Name == "cdt_csrf" {
			csrf = c.Value
		}
	}
	doSession := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if method != http.MethodGet {
			req.Header.Set("X-CDT-CSRF", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	if rec := doSession(http.MethodPost, "/api/v1/extensions/terminal/enable"); rec.Code != http.StatusOK {
		t.Fatalf("enable terminal failed: %d %s", rec.Code, rec.Body.String())
	}

	// Session passes the guard; the window check is what rejects (401 with
	// terminal_verify_required, not the guard's unauthorized).
	rec := doSession(http.MethodGet, "/api/v1/extensions/terminal/profiles")
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "terminal_verify_required") {
		t.Fatalf("session request should reach window check, got %d %s", rec.Code, rec.Body.String())
	}

	// API key with admin scope is stopped by the guard itself.
	reqKey := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/terminal/profiles", nil)
	reqKey.Header.Set("Authorization", "Bearer "+apiToken)
	recKey := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recKey, reqKey)
	if recKey.Code != http.StatusUnauthorized || !strings.Contains(recKey.Body.String(), "需要管理员会话登录") {
		t.Fatalf("API key should be rejected by the session guard, got %d %s", recKey.Code, recKey.Body.String())
	}
}
