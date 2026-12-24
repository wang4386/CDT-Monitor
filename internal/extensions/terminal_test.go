package extensions

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/websocket"
)

// --- in-process SSH server ---------------------------------------------------

type testSSHServer struct {
	addr        string
	fingerprint string
	authCalls   atomic.Int32
	shells      atomic.Int32
	execs       atomic.Int32
	// osRelease is served to exec requests for /etc/os-release (Plan 07
	// probe); tests may replace it before connecting.
	osRelease string
}

const testOSReleaseAlpine = "NAME=\"Alpine Linux\"\nID=alpine\nVERSION_ID=3.21.0\nPRETTY_NAME=\"Alpine Linux v3.21\"\n"

func startTestSSHServer(t *testing.T) *testSSHServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{7}, 64)))
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	srv := &testSSHServer{fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), osRelease: testOSReleaseAlpine}
	config := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			srv.authCalls.Add(1)
			if c.User() == "root" && string(password) == "test-pw" {
				return nil, nil
			}
			return nil, fmt.Errorf("invalid credentials")
		},
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.addr = listener.Addr().String()
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				_, chans, reqs, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "session" {
						ch.Reject(ssh.UnknownChannelType, "only session channels")
						continue
					}
					channel, requests, err := ch.Accept()
					if err != nil {
						continue
					}
					go func() {
						for req := range requests {
							switch req.Type {
							case "pty-req":
								req.Reply(true, nil)
							case "exec":
								var payload struct{ Command string }
								if err := ssh.Unmarshal(req.Payload, &payload); err != nil || !strings.Contains(payload.Command, "os-release") {
									req.Reply(false, nil)
									continue
								}
								req.Reply(true, nil)
								srv.execs.Add(1)
								go func() {
									_, _ = channel.Write([]byte(srv.osRelease))
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
									_ = channel.Close()
								}()
							case "shell":
								req.Reply(true, nil)
								srv.shells.Add(1)
								go echoShell(channel)
							default:
								req.Reply(false, nil)
							}
						}
					}()
				}
			}(conn)
		}
	}()
	return srv
}

func echoShell(ch ssh.Channel) {
	defer ch.Close()
	_, _ = ch.Write([]byte("banner\r\n"))
	buf := make([]byte, 4096)
	var pending []byte
	for {
		n, err := ch.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			if bytes.Contains(pending, []byte("whoami")) {
				_, _ = ch.Write([]byte("terminal-user-root\r\n"))
				pending = pending[:0]
			}
		}
		if err != nil {
			return
		}
	}
}

// --- harness -------------------------------------------------------------------

type terminalHarness struct {
	store     *store.Store
	ext       *TerminalExtension
	server    *httptest.Server
	accountID int64
	sshPort   int
}

func newTerminalHarness(t *testing.T, sshSrv *testSSHServer) *terminalHarness {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	cfg := domain.Config{
		AdminPassword: "Admin-Pw-123!", TrafficThreshold: 95, ShutdownMode: "KeepCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{{
			AccessKeyID: "LTAItest", AccessKeySecret: "secret", RegionID: "cn-hongkong",
			InstanceID: "i-test", PublicIP: "127.0.0.1", MaxTraffic: 200, SiteType: "china",
		}},
	}
	if err := st.SaveConfig(ctx, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	saved, err := st.GetConfig(ctx)
	if err != nil || len(saved.Accounts) != 1 {
		t.Fatalf("get config: %v accounts=%d", err, len(saved.Accounts))
	}
	sessionToken, err := st.CreateSession(ctx, "127.0.0.1", "test-agent", time.Hour)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	guard := SessionGuard(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := sessionToken
			if alt := r.Header.Get("X-Test-Session"); alt != "" {
				token = alt
			}
			next.ServeHTTP(w, r.WithContext(WithSessionToken(r.Context(), token)))
		})
	})
	ext := NewTerminalExtension(st, nil, guard)
	mux := http.NewServeMux()
	ext.RegisterRoutes(mux, nil, func(context.Context) bool { return true })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	var port int
	fmt.Sscanf(portStr, "%d", &port)
	return &terminalHarness{store: st, ext: ext, server: server, accountID: saved.Accounts[0].ID, sshPort: port}
}

func (h *terminalHarness) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, h.server.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post %s: %v", path, err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	data, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(data, &out)
	return resp.StatusCode, out
}

func (h *terminalHarness) verify(t *testing.T) {
	t.Helper()
	code, resp := h.post(t, "/api/v1/extensions/terminal/verify", map[string]any{"password": "Admin-Pw-123!"})
	if code != http.StatusOK {
		t.Fatalf("verify status = %d, resp = %v", code, resp)
	}
	if resp["ok"] != true {
		t.Fatalf("verify did not open a window: %v", resp)
	}
}

func (h *terminalHarness) connectBody() map[string]any {
	return map[string]any{
		"account_id": h.accountID, "host": "127.0.0.1", "port": h.sshPort,
		"username": "root", "auth_type": "password", "password": "test-pw",
		"save_profile": true,
	}
}

// --- tests -------------------------------------------------------------------

func TestTerminalFullFlow(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	h.verify(t)

	// First connect: no trust yet -> fingerprint confirmation required.
	code, resp := h.post(t, "/api/v1/extensions/terminal/connect", h.connectBody())
	if code != http.StatusOK || resp["status"] != "confirm_required" {
		t.Fatalf("connect = %d %v", code, resp)
	}
	if resp["fingerprint"] != sshSrv.fingerprint {
		t.Fatalf("fingerprint = %v, want %v", resp["fingerprint"], sshSrv.fingerprint)
	}
	if sshSrv.authCalls.Load() != 0 {
		t.Fatal("probe must not attempt authentication")
	}
	confirmToken, _ := resp["confirm_token"].(string)

	code, resp = h.post(t, "/api/v1/extensions/terminal/connect/confirm", map[string]any{"confirm_token": confirmToken})
	if code != http.StatusOK || resp["status"] != "ready" {
		t.Fatalf("confirm = %d %v", code, resp)
	}
	ticket, _ := resp["ticket"].(string)
	if ticket == "" {
		t.Fatalf("no ticket: %v", resp)
	}

	// WebSocket bridge: status frame, then echo round-trip.
	wsURL := "ws" + strings.TrimPrefix(h.server.URL, "http") + "/api/v1/extensions/terminal/connect/ws?ticket=" + ticket + "&cols=80&rows=24"
	wsCfg, err := websocket.NewConfig(wsURL, h.server.URL+"/")
	if err != nil {
		t.Fatalf("ws config: %v", err)
	}
	// The ticket binds the caller's user agent; the POST helper sends
	// Go's default, so the WS handshake must present the same one.
	wsCfg.Header.Set("User-Agent", "Go-http-client/1.1")
	ws, err := websocket.DialConfig(wsCfg)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer ws.Close()
	deadline := time.Now().Add(10 * time.Second)
	var gotStatus, gotEcho bool
	for time.Now().Before(deadline) && !(gotStatus && gotEcho) {
		var frame wsFrame
		ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := wsFrameCodec.Receive(ws, &frame); err != nil {
			t.Fatalf("ws receive: %v", err)
		}
		if !frame.binary && strings.Contains(string(frame.data), `"connected"`) {
			gotStatus = true
			if err := wsFrameCodec.Send(ws, wsFrame{binary: true, data: []byte("whoami\n")}); err != nil {
				t.Fatalf("ws send: %v", err)
			}
			continue
		}
		if frame.binary && strings.Contains(string(frame.data), "terminal-user-root") {
			gotEcho = true
		}
	}
	if !gotStatus || !gotEcho {
		t.Fatalf("flow incomplete: status=%v echo=%v", gotStatus, gotEcho)
	}
	if sshSrv.shells.Load() != 1 {
		t.Fatalf("shells = %d, want 1", sshSrv.shells.Load())
	}
	ws.Close()

	// Profile was saved on success; audit row exists and settles.
	ctx := context.Background()
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p, err := h.store.GetTerminalProfile(ctx, h.accountID)
		if err == nil && p != nil && p.SecretConfigured {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	p, err := h.store.GetTerminalProfile(ctx, h.accountID)
	if err != nil || p == nil || !p.SecretConfigured {
		t.Fatalf("profile after flow: %+v %v", p, err)
	}
	var audit *store.TerminalAuditEntry
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		audit, err = h.store.LatestTerminalAudit(ctx, h.accountID)
		if err == nil && audit != nil && audit.EndedAt > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if audit == nil || audit.EndedAt == 0 {
		t.Fatalf("audit row not settled: %+v", audit)
	}
	if audit.Username != "root" || audit.Host != "127.0.0.1" {
		t.Fatalf("audit metadata wrong: %+v", audit)
	}

	// Second connect: trust exists -> straight to ready, no credentials
	// needed because the target matches the saved profile.
	body := h.connectBody()
	delete(body, "password")
	code, resp = h.post(t, "/api/v1/extensions/terminal/connect", body)
	if code != http.StatusOK || resp["status"] != "ready" {
		t.Fatalf("second connect = %d %v", code, resp)
	}
}

func TestTerminalConnectRequiresWindow(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	code, resp := h.post(t, "/api/v1/extensions/terminal/connect", h.connectBody())
	if code != http.StatusUnauthorized {
		t.Fatalf("connect without window = %d %v, want 401", code, resp)
	}
}

func TestTerminalTargetGuard(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	h.verify(t)
	body := h.connectBody()
	body["host"] = "10.1.2.3" // private, not the recorded instance IP
	code, resp := h.post(t, "/api/v1/extensions/terminal/connect", body)
	if code != http.StatusBadRequest {
		t.Fatalf("private target = %d %v, want 400", code, resp)
	}
}

func TestTerminalStoredSecretNotReusedForOtherTarget(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	ctx := context.Background()
	err := h.store.SaveTerminalProfile(ctx, store.TerminalProfile{
		AccountID: h.accountID, Host: "127.0.0.1", Port: h.sshPort, Username: "root", AuthType: "password",
	}, &store.TerminalSecret{Password: "test-pw"})
	if err != nil {
		t.Fatalf("save profile: %v", err)
	}
	h.verify(t)
	body := h.connectBody()
	body["host"] = "203.0.113.7" // public TEST-NET address, differs from profile
	delete(body, "password")
	code, resp := h.post(t, "/api/v1/extensions/terminal/connect", body)
	if code != http.StatusBadRequest {
		t.Fatalf("foreign target without credentials = %d %v, want 400", code, resp)
	}
	if sshSrv.authCalls.Load() != 0 {
		t.Fatal("stored secret must never be sent to a different target")
	}
}

func TestTerminalHostKeyMismatchBlocksAuth(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	ctx := context.Background()
	// Pre-seed trust with a WRONG key for the endpoint.
	_, otherPriv, err := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 64)))
	if err != nil {
		t.Fatalf("other key: %v", err)
	}
	otherSigner, err := ssh.NewSignerFromKey(otherPriv)
	if err != nil {
		t.Fatalf("other signer: %v", err)
	}
	wrote, err := h.store.SaveTerminalTrustIfAbsent(ctx, h.accountID, "127.0.0.1", h.sshPort,
		ssh.FingerprintSHA256(otherSigner.PublicKey()),
		base64.StdEncoding.EncodeToString(otherSigner.PublicKey().Marshal()))
	if err != nil || !wrote {
		t.Fatalf("seed trust: wrote=%v err=%v", wrote, err)
	}
	h.verify(t)
	code, resp := h.post(t, "/api/v1/extensions/terminal/connect", h.connectBody())
	if code != http.StatusOK || resp["status"] != "ready" {
		t.Fatalf("connect with (wrong) trust = %d %v", code, resp)
	}
	ticket, _ := resp["ticket"].(string)
	wsURL := "ws" + strings.TrimPrefix(h.server.URL, "http") + "/api/v1/extensions/terminal/connect/ws?ticket=" + ticket
	wsCfg, err := websocket.NewConfig(wsURL, h.server.URL+"/")
	if err != nil {
		t.Fatalf("ws config: %v", err)
	}
	// The ticket binds the caller's user agent; the POST helper sends
	// Go's default, so the WS handshake must present the same one.
	wsCfg.Header.Set("User-Agent", "Go-http-client/1.1")
	ws, err := websocket.DialConfig(wsCfg)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	var frame wsFrame
	if err := wsFrameCodec.Receive(ws, &frame); err != nil {
		t.Fatalf("ws receive: %v", err)
	}
	if frame.binary || !strings.Contains(string(frame.data), "主机密钥") {
		t.Fatalf("expected host-key error frame, got binary=%v data=%s", frame.binary, frame.data)
	}
	if sshSrv.authCalls.Load() != 0 {
		t.Fatal("password must never be attempted when the host key mismatches")
	}
}

func TestTerminalTicketBoundToSession(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	ctx := context.Background()
	// Pre-seed trust so connect issues a ticket directly.
	_, priv, err := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{7}, 64)))
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	wrote, err := h.store.SaveTerminalTrustIfAbsent(ctx, h.accountID, "127.0.0.1", h.sshPort,
		ssh.FingerprintSHA256(signer.PublicKey()),
		base64.StdEncoding.EncodeToString(signer.PublicKey().Marshal()))
	if err != nil || !wrote {
		t.Fatalf("seed trust: wrote=%v err=%v", wrote, err)
	}
	h.verify(t)
	code, resp := h.post(t, "/api/v1/extensions/terminal/connect", h.connectBody())
	if code != http.StatusOK || resp["status"] != "ready" {
		t.Fatalf("connect = %d %v", code, resp)
	}
	ticket, _ := resp["ticket"].(string)

	// A different admin session must not redeem the ticket.
	wsURL := "ws" + strings.TrimPrefix(h.server.URL, "http") + "/api/v1/extensions/terminal/connect/ws?ticket=" + ticket
	wsCfg, err := websocket.NewConfig(wsURL, h.server.URL+"/")
	if err != nil {
		t.Fatalf("ws config: %v", err)
	}
	wsCfg.Header.Set("User-Agent", "Go-http-client/1.1")
	wsCfg.Header.Set("X-Test-Session", "someone-elses-session")
	ws, err := websocket.DialConfig(wsCfg)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	var frame wsFrame
	if err := wsFrameCodec.Receive(ws, &frame); err != nil {
		t.Fatalf("ws receive: %v", err)
	}
	if frame.binary || !strings.Contains(string(frame.data), "会话不一致") {
		t.Fatalf("expected binding error frame, got binary=%v data=%s", frame.binary, frame.data)
	}
	if sshSrv.shells.Load() != 0 {
		t.Fatal("no shell may start for a foreign session")
	}
}

func TestTerminalTrustOnlyListedForReset(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	ctx := context.Background()
	// Trust without any saved profile.
	if _, err := h.store.SaveTerminalTrustIfAbsent(ctx, h.accountID, "203.0.113.9", 22,
		"SHA256:abc", "a2V5"); err != nil {
		t.Fatalf("seed trust: %v", err)
	}
	h.verify(t)
	req, err := http.NewRequest(http.MethodGet, h.server.URL+"/api/v1/extensions/terminal/profiles", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("list profiles: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Profiles []map[string]any `json:"profiles"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	found := false
	for _, p := range out.Profiles {
		if p["trust_only"] == true && p["host"] == "203.0.113.9" {
			found = true
		}
	}
	if !found {
		t.Fatalf("trust-only endpoint missing from profiles list: %v", out.Profiles)
	}
}

// Plan 06: the re-auth window is server-side state keyed by the caller's
// binding — no token is issued, and a fresh request with the same session
// (a page reload) sees the window through the status endpoint.
func TestTerminalWindowStatusEndpoint(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	getStatus := func() map[string]any {
		t.Helper()
		resp, err := http.DefaultClient.Get(h.server.URL + "/api/v1/extensions/terminal/window")
		if err != nil {
			t.Fatalf("window status: %v", err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode window status: %v", err)
		}
		return out
	}
	if got := getStatus(); got["verified"] != false {
		t.Fatalf("before verify: verified = %v, want false", got["verified"])
	}
	h.verify(t)
	got := getStatus()
	if got["verified"] != true {
		t.Fatalf("after verify: verified = %v, want true", got["verified"])
	}
	exp, ok := got["expires_at"].(float64)
	if !ok || time.Until(time.Unix(int64(exp), 0)) < 3*time.Hour {
		t.Fatalf("expires_at = %v, want roughly 4h out", got["expires_at"])
	}
}

// Plan 06: sliding renewal must never push a window past its absolute cap
// (created + terminalWindowMaxAge), and a window never leaks across
// sessions.
func TestTerminalWindowSlideAndCap(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/terminal/window", nil)
	req = req.WithContext(WithSessionToken(req.Context(), "slide-session"))
	req.Header.Set("User-Agent", "slide-agent")
	key := windowKey(bindingOf(req))

	expires := h.ext.OpenWindow(req)
	if until := time.Until(expires); until < 3*time.Hour+59*time.Minute || until > 4*time.Hour+time.Minute {
		t.Fatalf("fresh window expires in %v, want ~4h", until)
	}

	h.ext.mu.Lock()
	w := h.ext.windows[key]
	w.created = time.Now().Add(-23 * time.Hour)
	w.expires = time.Now().Add(time.Minute)
	h.ext.windows[key] = w
	h.ext.mu.Unlock()

	h.ext.slideWindow(bindingOf(req))
	h.ext.mu.Lock()
	w = h.ext.windows[key]
	h.ext.mu.Unlock()
	if want := w.created.Add(terminalWindowMaxAge); !w.expires.Equal(want) {
		t.Fatalf("slide exceeded cap: expires = %v, want %v", w.expires, want)
	}
	if !h.ext.validWindow(req) {
		t.Fatalf("window should be valid after slide")
	}

	other := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/terminal/window", nil)
	other = other.WithContext(WithSessionToken(other.Context(), "other-session"))
	other.Header.Set("User-Agent", "slide-agent")
	if h.ext.validWindow(other) {
		t.Fatalf("window leaked to another session")
	}
}

// Amended Plan 06 (2026-12-08): the window is keyed by the login session
// alone — a changed egress IP or user agent (mobile/proxied networks)
// must not invalidate it, while a different session still must not see
// it.
func TestTerminalWindowSurvivesIPChange(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	mkReq := func(session, ip, ua string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/terminal/window", nil)
		req = req.WithContext(WithSessionToken(req.Context(), session))
		req.Header.Set("X-Forwarded-For", ip)
		req.Header.Set("User-Agent", ua)
		return req
	}
	h.ext.OpenWindow(mkReq("sess-a", "203.0.113.1", "agent-1"))
	if !h.ext.validWindow(mkReq("sess-a", "198.51.100.9", "agent-2")) {
		t.Fatalf("window must survive egress IP / UA change within one session")
	}
	if h.ext.validWindow(mkReq("sess-b", "203.0.113.1", "agent-1")) {
		t.Fatalf("window leaked to another session")
	}
}

// The strict verify limiter counts failures only: ceremony begins have
// their own budget, a success clears the counter, and five failures —
// not five attempts — trigger the block (2026-12-08 lockout report).
func TestTerminalVerifyLimiterSemantics(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/terminal/verify", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.77")

	for i := 0; i < 30; i++ {
		if !h.ext.AllowCeremonyBegin(req) {
			t.Fatalf("begin %d unexpectedly blocked", i+1)
		}
	}
	if h.ext.VerifyBlocked(req) {
		t.Fatalf("ceremony begins must not consume the strict verify budget")
	}
	for i := 0; i < 4; i++ {
		h.ext.RecordVerifyFailure(req)
	}
	if h.ext.VerifyBlocked(req) {
		t.Fatalf("blocked after only 4 failures")
	}
	h.ext.ClearVerifyFailures(req)
	for i := 0; i < 4; i++ {
		h.ext.RecordVerifyFailure(req)
	}
	if h.ext.VerifyBlocked(req) {
		t.Fatalf("success did not clear the failure counter")
	}
	h.ext.RecordVerifyFailure(req)
	if !h.ext.VerifyBlocked(req) {
		t.Fatalf("not blocked after 5 failures")
	}
}

func TestParseOSReleaseID(t *testing.T) {
	cases := map[string]string{
		"ID=alpine\n":                            "alpine",
		"NAME=\"Debian GNU/Linux\"\nID=debian\n": "debian",
		"ID=\"ubuntu\"\nID_LIKE=debian\n":        "ubuntu",
		"ID_LIKE=\"rhel fedora\"\n":              "rhel",
		"ID=Debian\n":                            "debian",
		"PRETTY_NAME=\"Something\"\n":            "",
		"ID=not a valid id!\n":                   "",
		"":                                       "",
		"ID=\nID_LIKE=\n":                        "",
		"garbage line without equals\nID=arch\n": "arch",
		"ID=opensuse-tumbleweed\nID_LIKE=\"opensuse\"\n": "opensuse-tumbleweed",
	}
	for input, want := range cases {
		if got := parseOSReleaseID(input); got != want {
			t.Errorf("parseOSReleaseID(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestTerminalProbeRecordsOS(t *testing.T) {
	sshSrv := startTestSSHServer(t)
	h := newTerminalHarness(t, sshSrv)
	h.verify(t)

	code, resp := h.post(t, "/api/v1/extensions/terminal/connect", h.connectBody())
	if code != http.StatusOK || resp["status"] != "confirm_required" {
		t.Fatalf("connect = %d %v", code, resp)
	}
	confirmToken, _ := resp["confirm_token"].(string)
	code, resp = h.post(t, "/api/v1/extensions/terminal/connect/confirm", map[string]any{"confirm_token": confirmToken})
	if code != http.StatusOK || resp["status"] != "ready" {
		t.Fatalf("confirm = %d %v", code, resp)
	}
	ticket, _ := resp["ticket"].(string)
	wsURL := "ws" + strings.TrimPrefix(h.server.URL, "http") + "/api/v1/extensions/terminal/connect/ws?ticket=" + ticket + "&cols=80&rows=24"
	wsCfg, err := websocket.NewConfig(wsURL, h.server.URL+"/")
	if err != nil {
		t.Fatalf("ws config: %v", err)
	}
	wsCfg.Header.Set("User-Agent", "Go-http-client/1.1")
	ws, err := websocket.DialConfig(wsCfg)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer ws.Close()

	// The probe runs after the session is established; poll the store
	// until the detected OS lands (or fail after the deadline).
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		accounts, err := h.store.ListAccounts(ctx)
		if err == nil && len(accounts) == 1 && accounts[0].OSDetected == "alpine" {
			if sshSrv.execs.Load() < 1 {
				t.Fatal("os_detected written without an exec probe")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	accounts, _ := h.store.ListAccounts(ctx)
	var got string
	if len(accounts) == 1 {
		got = accounts[0].OSDetected
	}
	t.Fatalf("os_detected = %q, want alpine (execs=%d)", got, sshSrv.execs.Load())
}
