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

	// 2. List extensions -> ddns present and disabled by default.
	recList := doAuthed(http.MethodGet, "/api/v1/extensions", "", false)
	if recList.Code != http.StatusOK {
		t.Fatalf("list extensions failed: %d %s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Extensions []struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil || len(listResp.Extensions) != 1 || listResp.Extensions[0].ID != "ddns" || listResp.Extensions[0].Enabled {
		t.Fatalf("unexpected extensions payload: %s", recList.Body.String())
	}

	// 3. Disabled ddns routes return 404.
	if rec404 := doAuthed(http.MethodGet, "/api/v1/extensions/ddns/records", "", false); rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on disabled ddns route, got %d", rec404.Code)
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
