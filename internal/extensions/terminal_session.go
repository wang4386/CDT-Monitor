package extensions

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/security"
	"github.com/wang4386/CDT-Monitor/internal/store"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/websocket"
)

// --- connect flow -----------------------------------------------------------

type connectRequest struct {
	AccountID   int64  `json:"account_id"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	AuthType    string `json:"auth_type"`
	Password    string `json:"password"`
	PrivateKey  string `json:"private_key"`
	Passphrase  string `json:"passphrase"`
	SaveProfile bool   `json:"save_profile"`
}

func (e *TerminalExtension) connect(w http.ResponseWriter, r *http.Request) {
	if !e.requireWindow(w, r) {
		return
	}
	var req connectRequest
	if err := decodeTerminalJSON(w, r, &req); err != nil {
		return
	}
	ctx := r.Context()
	acc, found, err := e.accountByID(ctx, req.AccountID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_connect_failed", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "account_not_found", "实例不存在")
		return
	}
	profile, _ := e.store.GetTerminalProfile(ctx, req.AccountID)

	host := strings.TrimSpace(req.Host)
	if host == "" && profile != nil {
		host = profile.Host
	}
	if host == "" {
		host = defaultHost(acc)
	}
	port := req.Port
	if port == 0 && profile != nil {
		port = profile.Port
	}
	if port == 0 {
		port = 22
	}
	username := strings.TrimSpace(req.Username)
	if username == "" && profile != nil {
		username = profile.Username
	}
	if username == "" {
		username = "root"
	}
	authType := req.AuthType
	if authType == "" && profile != nil {
		authType = profile.AuthType
	}
	if authType != "key" {
		authType = "password"
	}

	// A stored secret may only ever be sent to the exact endpoint and user
	// it was saved for (Plan 05 §11-5). Any deviation requires the client
	// to supply fresh credentials.
	targetMatchesProfile := profile != nil && profile.Host == host && profile.Port == port &&
		profile.Username == username && profile.AuthType == authType
	secret := &store.TerminalSecret{Password: req.Password, PrivateKey: req.PrivateKey, Passphrase: req.Passphrase}
	provided := req.Password != "" || req.PrivateKey != ""
	if !provided {
		if !targetMatchesProfile {
			writeError(w, http.StatusBadRequest, "credentials_required", "连接目标与已保存配置不一致，请重新输入凭据")
			return
		}
		stored, err := e.store.GetTerminalSecret(ctx, req.AccountID, host, port, username, authType)
		if err != nil || stored == nil {
			writeError(w, http.StatusBadRequest, "credentials_required", "没有可用的已保存凭据，请重新输入")
			return
		}
		secret = stored
	}

	dialIP, err := resolveTarget(ctx, host, []string{acc.PublicIP, acc.PublicIPv6})
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_target", err.Error())
		return
	}

	intent := connectIntent{
		accountID: req.AccountID, host: host, dialIP: dialIP, port: port,
		username: username, authType: authType, secret: secret, saveProfile: req.SaveProfile,
	}

	fp, keyB64, trusted, err := e.store.GetTerminalTrust(ctx, req.AccountID, host, port)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_connect_failed", err.Error())
		return
	}
	if trusted {
		intent.fingerprint = fp
		intent.hostKeyB64 = keyB64
		e.issueTicket(w, r, intent, "")
		return
	}

	// Untrusted endpoint: probe the host key without sending any
	// credential, then ask the user to confirm the fingerprint.
	key, err := probeHostKey(intent)
	if err != nil {
		writeError(w, http.StatusBadGateway, "host_unreachable", "无法连接目标主机或未取得主机密钥："+err.Error())
		return
	}
	fingerprint := ssh.FingerprintSHA256(key)
	token, err := security.NewToken(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_connect_failed", "无法创建确认令牌")
		return
	}
	e.mu.Lock()
	e.sweepLocked()
	e.pending = map[string]*pendingConfirm{} // single pending slot
	e.pending[token] = &pendingConfirm{
		intent:      intent,
		fingerprint: fingerprint,
		keyType:     key.Type(),
		binding:     bindingOf(r),
		expires:     time.Now().Add(terminalConfirmTTL),
	}
	e.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "confirm_required", "confirm_token": token,
		"fingerprint": fingerprint, "key_type": key.Type(),
		"host": host, "port": port,
	})
}

func (e *TerminalExtension) confirmConnect(w http.ResponseWriter, r *http.Request) {
	if !e.requireWindow(w, r) {
		return
	}
	var req struct {
		ConfirmToken string `json:"confirm_token"`
	}
	if err := decodeTerminalJSON(w, r, &req); err != nil {
		return
	}
	e.mu.Lock()
	p, ok := e.pending[req.ConfirmToken]
	if ok {
		delete(e.pending, req.ConfirmToken)
	}
	e.mu.Unlock()
	if !ok || time.Now().After(p.expires) {
		writeError(w, http.StatusBadRequest, "confirm_expired", "指纹确认已过期，请重新连接")
		return
	}
	if !p.binding.matches(r) {
		writeError(w, http.StatusForbidden, "confirm_binding_mismatch", "确认请求与发起连接的会话不一致")
		return
	}
	// Re-probe and require the key to be exactly the one the user saw;
	// only then persist trust (CAS) and hand out a connect ticket.
	key, err := probeHostKey(p.intent)
	if err != nil {
		writeError(w, http.StatusBadGateway, "host_unreachable", "确认时无法连接目标主机，已中止连接")
		return
	}
	if ssh.FingerprintSHA256(key) != p.fingerprint {
		writeError(w, http.StatusConflict, "host_key_changed", "主机密钥在确认期间发生变化，已中止连接")
		return
	}
	keyB64 := base64.StdEncoding.EncodeToString(key.Marshal())
	wrote, err := e.store.SaveTerminalTrustIfAbsent(r.Context(), p.intent.accountID, p.intent.host, p.intent.port, p.fingerprint, keyB64)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_trust_failed", err.Error())
		return
	}
	if !wrote {
		// Someone else confirmed first; their key must match ours.
		fp, _, ok, err := e.store.GetTerminalTrust(r.Context(), p.intent.accountID, p.intent.host, p.intent.port)
		if err != nil || !ok || fp != p.fingerprint {
			writeError(w, http.StatusConflict, "host_key_mismatch", "主机指纹与已保存的信任记录不一致，连接被拒绝")
			return
		}
	}
	p.intent.fingerprint = p.fingerprint
	p.intent.hostKeyB64 = keyB64
	_ = e.store.AddLog(r.Context(), "audit", fmt.Sprintf("终端主机指纹首次确认 [实例 #%d %s:%d %s]", p.intent.accountID, p.intent.host, p.intent.port, p.fingerprint))
	e.issueTicket(w, r, p.intent, req.ConfirmToken)
}

func (e *TerminalExtension) issueTicket(w http.ResponseWriter, r *http.Request, intent connectIntent, confirm string) {
	token, err := security.NewToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "terminal_connect_failed", "无法创建连接票据")
		return
	}
	e.mu.Lock()
	e.sweepLocked()
	e.tickets = map[string]*connectTicket{} // single outstanding ticket
	e.tickets[token] = &connectTicket{intent: intent, confirm: confirm, binding: bindingOf(r), expires: time.Now().Add(terminalTicketTTL)}
	e.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "ticket": token})
}

func (e *TerminalExtension) takeTicket(token string) (*connectTicket, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.tickets[token]
	if ok {
		delete(e.tickets, token)
	}
	if !ok || time.Now().After(t.expires) {
		return nil, false
	}
	return t, true
}

// --- SSH dialing --------------------------------------------------------------

var errProbeDone = errors.New("host key captured")

func probeHostKey(intent connectIntent) (ssh.PublicKey, error) {
	var captured ssh.PublicKey
	cfg := &ssh.ClientConfig{
		User: intent.username,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			captured = key
			return errProbeDone
		},
		Timeout: terminalDialTimeout,
	}
	addr := net.JoinHostPort(intent.dialIP, strconv.Itoa(intent.port))
	_, _ = ssh.Dial("tcp", addr, cfg)
	if captured == nil {
		return nil, errors.New("未取得主机密钥")
	}
	return captured, nil
}

func authMethods(intent connectIntent) ([]ssh.AuthMethod, error) {
	if intent.secret == nil {
		return nil, errors.New("缺少连接凭据")
	}
	if intent.authType == "key" {
		var signer ssh.Signer
		var err error
		if strings.TrimSpace(intent.secret.Passphrase) != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(intent.secret.PrivateKey), []byte(intent.secret.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(intent.secret.PrivateKey))
		}
		if err != nil {
			return nil, errors.New("私钥解析失败，请检查私钥与口令")
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	pw := intent.secret.Password
	return []ssh.AuthMethod{
		ssh.Password(pw),
		ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = pw
			}
			return answers, nil
		}),
	}, nil
}

func dialSSH(intent connectIntent) (*ssh.Client, error) {
	auth, err := authMethods(intent)
	if err != nil {
		return nil, err
	}
	expected, err := base64.StdEncoding.DecodeString(intent.hostKeyB64)
	if err != nil || len(expected) == 0 {
		return nil, errors.New("缺少主机信任记录")
	}
	cfg := &ssh.ClientConfig{
		User: intent.username,
		Auth: auth,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), expected) {
				return errors.New("主机密钥与信任记录不一致")
			}
			return nil
		},
		Timeout: terminalDialTimeout,
	}
	addr := net.JoinHostPort(intent.dialIP, strconv.Itoa(intent.port))
	return ssh.Dial("tcp", addr, cfg)
}

// --- session manager ----------------------------------------------------------

const (
	terminalIdleTimeout  = 15 * time.Minute
	terminalMaxLifetime  = 2 * time.Hour
	terminalMaxFrameSize = 64 << 10
)

type terminalSession struct {
	id        int64 // audit row id
	accountID int64
	client    *ssh.Client
	sshSess   *ssh.Session
	ws        *websocket.Conn
	stdin     io.WriteCloser
	startedAt time.Time
	done      chan struct{}

	mu        sync.Mutex
	lastInput time.Time
	closeOnce sync.Once
	onClose   func(reason string)
}

func (s *terminalSession) touchInput() {
	s.mu.Lock()
	s.lastInput = time.Now()
	s.mu.Unlock()
}

func (s *terminalSession) idleFor() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.lastInput)
}

func (s *terminalSession) close(reason string) {
	s.closeOnce.Do(func() {
		close(s.done)
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		if s.sshSess != nil {
			_ = s.sshSess.Close()
		}
		if s.client != nil {
			_ = s.client.Close()
		}
		if s.ws != nil {
			_ = s.ws.Close()
		}
		if s.onClose != nil {
			s.onClose(reason)
		}
	})
}

type terminalSessionManager struct {
	store  *store.Store
	logger *slog.Logger

	mu      sync.Mutex
	current *terminalSession
	setups  map[int64]context.CancelFunc // in-flight connection setups
	seq     int64
}

func newTerminalSessionManager(st *store.Store, logger *slog.Logger) *terminalSessionManager {
	return &terminalSessionManager{store: st, logger: logger, setups: make(map[int64]context.CancelFunc)}
}

// beginSetup registers an in-flight connection attempt so closeAll can
// cancel it before it ever becomes a session. It returns the setup id
// for endSetup.
func (m *terminalSessionManager) beginSetup(cancel context.CancelFunc) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	m.setups[m.seq] = cancel
	return m.seq
}

func (m *terminalSessionManager) endSetup(id int64) {
	m.mu.Lock()
	delete(m.setups, id)
	m.mu.Unlock()
}

// establish registers a freshly opened session, closing the previous one
// only after the new shell is live (Plan 05 §11-8: a failed new connection
// must not kill a healthy session).
func (m *terminalSessionManager) establish(s *terminalSession) {
	m.mu.Lock()
	old := m.current
	m.current = s
	m.mu.Unlock()
	if old != nil && old != s {
		old.close("replaced")
	}
}

func (m *terminalSessionManager) clear(s *terminalSession) {
	m.mu.Lock()
	if m.current == s {
		m.current = nil
	}
	m.mu.Unlock()
}

func (m *terminalSessionManager) closeAll(reason string) {
	m.mu.Lock()
	cur := m.current
	m.current = nil
	setups := make([]context.CancelFunc, 0, len(m.setups))
	for _, cancel := range m.setups {
		setups = append(setups, cancel)
	}
	m.mu.Unlock()
	for _, cancel := range setups {
		cancel()
	}
	if cur != nil {
		cur.close(reason)
	}
}

// --- WebSocket bridge -----------------------------------------------------------

type wsFrame struct {
	binary bool
	data   []byte
}

var wsFrameCodec = websocket.Codec{
	Marshal: func(v any) ([]byte, byte, error) {
		f, ok := v.(wsFrame)
		if !ok {
			return nil, 0, errors.New("unexpected ws frame type")
		}
		if f.binary {
			return f.data, websocket.BinaryFrame, nil
		}
		return f.data, websocket.TextFrame, nil
	},
	Unmarshal: func(data []byte, payloadType byte, v any) error {
		f, ok := v.(*wsFrame)
		if !ok {
			return errors.New("unexpected ws frame target")
		}
		f.binary = payloadType == websocket.BinaryFrame
		f.data = append(f.data[:0], data...)
		return nil
	},
}

func checkWSOrigin(config *websocket.Config, r *http.Request) error {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return errors.New("missing origin")
	}
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Host, r.Host) {
		return errors.New("cross-origin websocket rejected")
	}
	config.Origin = u
	return nil
}

func (e *TerminalExtension) connectWS(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("ticket"))
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	if cols <= 0 || cols > 500 {
		cols = 120
	}
	if rows <= 0 || rows > 300 {
		rows = 32
	}
	sessionToken := sessionTokenFrom(r.Context())
	clientIP := terminalClientIP(r)

	server := websocket.Server{
		Handshake: checkWSOrigin,
		Handler: func(ws *websocket.Conn) {
			// The ticket is consumed only after the upgrade (including
			// the Origin check) has succeeded, and only by the caller it
			// was issued to.
			ticket, ok := e.takeTicket(token)
			if !ok {
				_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "连接票据无效或已过期，请重新连接"))})
				return
			}
			if !ticket.binding.matches(r) {
				_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "连接票据与当前会话不一致，请重新连接"))})
				return
			}
			e.serveTerminal(ws, ticket.intent, ticket.binding, cols, rows, sessionToken, clientIP)
		},
	}
	server.ServeHTTP(w, r)
}

const terminalSetupTimeout = 45 * time.Second

func (e *TerminalExtension) serveTerminal(ws *websocket.Conn, intent connectIntent, binding requestBinding, cols, rows int, sessionToken, clientIP string) {
	ws.MaxPayloadBytes = terminalMaxFrameSize
	ctx := context.Background()

	// Re-validate at redemption time: the account must still exist and
	// the host trust the ticket was issued against must still be in
	// place (a profile delete or trust reset revokes the intent).
	if _, found, err := e.accountByID(ctx, intent.accountID); err != nil || !found {
		_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "实例已不存在，连接取消"))})
		return
	}
	if _, keyB64, ok, err := e.store.GetTerminalTrust(ctx, intent.accountID, intent.host, intent.port); err != nil || !ok || keyB64 != intent.hostKeyB64 {
		_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "主机信任记录已变更，请重新连接并确认指纹"))})
		return
	}

	// The lifecycle context spans the whole session; the setup phase
	// additionally gets a deadline and is registered with the session
	// manager, so disabling the extension or logging out cancels even a
	// connection that is still being dialed.
	sessionCtx := ctx
	var lifecycleCancel context.CancelFunc
	if e.lifecycle != nil {
		sessionCtx, lifecycleCancel = e.lifecycle(ctx)
		defer lifecycleCancel()
	}
	setupCtx, setupCancel := context.WithTimeout(sessionCtx, terminalSetupTimeout)
	setupID := e.sessions.beginSetup(setupCancel)
	defer e.sessions.endSetup(setupID)
	defer setupCancel()

	type dialResult struct {
		client *ssh.Client
		err    error
	}
	dialCh := make(chan dialResult, 1)
	go func() {
		c, err := dialSSH(intent)
		dialCh <- dialResult{c, err}
	}()
	var client *ssh.Client
	select {
	case res := <-dialCh:
		if res.err != nil {
			_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "SSH 连接失败："+sshDialErrorText(res.err)))})
			return
		}
		client = res.client
	case <-setupCtx.Done():
		go func() {
			if res := <-dialCh; res.client != nil {
				_ = res.client.Close()
			}
		}()
		_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "连接建立超时或已被取消"))})
		return
	}
	// If the setup phase is cancelled from here on, closing the client
	// unblocks any pending session negotiation.
	setupDone := make(chan struct{})
	defer close(setupDone)
	go func() {
		select {
		case <-setupCtx.Done():
			_ = client.Close()
		case <-setupDone:
		}
	}()
	sshSess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "无法创建 SSH 会话"))})
		return
	}
	stdin, err := sshSess.StdinPipe()
	if err != nil {
		_ = sshSess.Close()
		_ = client.Close()
		return
	}
	stdoutPipe, err := sshSess.StdoutPipe()
	if err != nil {
		_ = sshSess.Close()
		_ = client.Close()
		return
	}
	stderrPipe, err := sshSess.StderrPipe()
	if err != nil {
		_ = sshSess.Close()
		_ = client.Close()
		return
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}
	if err := sshSess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		_ = sshSess.Close()
		_ = client.Close()
		_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "无法申请终端 PTY"))})
		return
	}
	if err := sshSess.Shell(); err != nil {
		_ = sshSess.Close()
		_ = client.Close()
		_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "无法启动远程 Shell"))})
		return
	}

	sess := &terminalSession{
		accountID: intent.accountID,
		client:    client,
		sshSess:   sshSess,
		ws:        ws,
		stdin:     stdin,
		startedAt: time.Now(),
		lastInput: time.Now(),
		done:      make(chan struct{}),
	}

	auditID, auditErr := e.store.StartTerminalAudit(ctx, store.TerminalAuditEntry{
		AccountID:   intent.accountID,
		SessionHash: sessionHashOf(sessionToken),
		Host:        intent.host,
		Port:        intent.port,
		Username:    intent.username,
		ClientIP:    clientIP,
		StartedAt:   sess.startedAt.Unix(),
	})
	if auditErr != nil {
		// No audit trail, no shell: an unrecorded remote session must
		// never be handed out. The previous session stays untouched.
		e.logger.Error("terminal audit start failed, refusing session", "error", auditErr)
		_ = sshSess.Close()
		_ = client.Close()
		_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("error", "审计记录写入失败，连接已拒绝"))})
		return
	}
	sess.id = auditID
	sess.onClose = func(reason string) {
		e.sessions.clear(sess)
		if auditID > 0 {
			if err := e.store.FinishTerminalAudit(context.Background(), auditID, reason); err != nil {
				e.logger.Error("terminal audit finish failed", "audit_id", auditID, "error", err)
			}
		}
	}

	// Persist the profile only now that the connection actually works,
	// so a typo'd credential never lands in the database. Skip the
	// write-back if the account disappeared in the meantime.
	if intent.saveProfile {
		if _, found, err := e.accountByID(ctx, intent.accountID); err == nil && found {
			secret := intent.secret
			if err := e.store.SaveTerminalProfile(ctx, store.TerminalProfile{
				AccountID: intent.accountID, Host: intent.host, Port: intent.port,
				Username: intent.username, AuthType: intent.authType,
			}, secret); err != nil {
				e.logger.Warn("terminal profile save failed", "error", err)
			}
		}
	}

	e.sessions.establish(sess)
	defer sess.close("closed")
	// A successfully established session renews the re-auth window
	// (Plan 06 sliding renewal, still under the absolute cap).
	e.slideWindow(binding)
	// Best-effort OS probe for the card icon (Plan 07 stage B); runs on
	// its own goroutine and exec channel, never blocks the shell.
	go e.probeOSRelease(sess)

	_ = wsFrameCodec.Send(ws, wsFrame{data: []byte(terminalStatusJSON("connected", ""))})

	var wg sync.WaitGroup
	// SSH output -> browser (binary frames). stdout and stderr share the
	// stream; websocket.Conn serializes concurrent writes internally.
	pump := func(pipe io.Reader) {
		defer wg.Done()
		defer sess.close("remote-closed")
		buf := make([]byte, 32<<10)
		for {
			n, err := pipe.Read(buf)
			if n > 0 {
				chunk := append([]byte(nil), buf[:n]...)
				if sendErr := wsFrameCodec.Send(ws, wsFrame{binary: true, data: chunk}); sendErr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	wg.Add(2)
	go pump(stdoutPipe)
	go pump(stderrPipe)

	// Watchdog: idle (input-based), absolute lifetime, lifecycle cancel,
	// and session validity (logout kills the terminal).
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		validCheck := time.NewTicker(30 * time.Second)
		defer validCheck.Stop()
		for {
			select {
			case <-sess.done:
				return
			case <-sessionCtx.Done():
				sess.close("extension-disabled")
				return
			case <-validCheck.C:
				if sessionToken != "" {
					valid, err := e.store.ValidateSession(ctx, sessionToken)
					if err == nil && !valid {
						sess.close("logout")
						return
					}
				}
			case <-ticker.C:
				if sess.idleFor() > terminalIdleTimeout {
					sess.close("idle-timeout")
					return
				}
				if time.Since(sess.startedAt) > terminalMaxLifetime {
					sess.close("max-lifetime")
					return
				}
			}
		}
	}()

	// Browser -> SSH loop (this goroutine).
	for {
		var frame wsFrame
		if err := wsFrameCodec.Receive(ws, &frame); err != nil {
			sess.close("client-disconnected")
			break
		}
		if frame.binary {
			sess.touchInput()
			if _, err := stdin.Write(frame.data); err != nil {
				sess.close("remote-closed")
				break
			}
			continue
		}
		// Text frames are control messages.
		var ctrl struct {
			Type string `json:"type"`
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
		}
		if err := json.Unmarshal(frame.data, &ctrl); err != nil {
			continue
		}
		if ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
			_ = sshSess.WindowChange(ctrl.Rows, ctrl.Cols)
		}
	}
	wg.Wait()
}

func terminalStatusJSON(kind, message string) string {
	raw, _ := json.Marshal(map[string]string{"type": kind, "message": message})
	return string(raw)
}

func sshDialErrorText(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unable to authenticate"):
		return "认证失败，请检查用户名与凭据"
	case strings.Contains(msg, "主机密钥与信任记录不一致"):
		return "主机密钥与信任记录不一致，连接被拒绝"
	case strings.Contains(msg, "connection refused"):
		return "目标主机拒绝连接，请检查端口与 SSH 服务"
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline"):
		return "连接超时，请检查网络与目标地址"
	default:
		return msg
	}
}
