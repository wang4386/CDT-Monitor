package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/store"
)

type Metadata struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Version     string   `json:"version"`
	Category    string   `json:"category"`
	Permissions []string `json:"permissions,omitempty"`
	HasSettings *bool    `json:"has_settings,omitempty"`
}

type Status struct {
	Metadata
	Enabled bool `json:"enabled"`
}

// Extension defines a pluggable optional module managed by the extension registry.
type Extension interface {
	Meta() Metadata
	RegisterRoutes(mux *http.ServeMux, require func(scope string, next http.Handler) http.Handler, isEnabled func(context.Context) bool)
	Tick(ctx context.Context) error
}

// lifecycleAware allows Manager to bind per-extension generation cancellation
// so disabling an extension cancels both scheduled ticks and in-flight manual syncs.
type lifecycleAware interface {
	SetLifecycleContext(wrap func(context.Context) (context.Context, context.CancelFunc))
}

// Manager owns extension discovery, enable/disable state, route registration, and periodic scheduling.
type Manager struct {
	store   *store.Store
	logger  *slog.Logger
	ownerID string
	exts    []Extension
	byID    map[string]Extension
	mu      sync.Mutex

	stopMu  sync.Mutex
	stopChs map[string]chan struct{}
}

func NewManager(st *store.Store, logger *slog.Logger, exts ...Extension) *Manager {
	host, _ := os.Hostname()
	if logger == nil {
		logger = slog.Default()
	}
	m := &Manager{
		store:   st,
		logger:  logger,
		ownerID: fmt.Sprintf("extensions-%s-%d", host, os.Getpid()),
		exts:    make([]Extension, 0, len(exts)),
		byID:    make(map[string]Extension, len(exts)),
		stopChs: make(map[string]chan struct{}),
	}
	for _, ext := range exts {
		if ext == nil {
			continue
		}
		id := strings.TrimSpace(ext.Meta().ID)
		if id == "" || m.byID[id] != nil {
			continue
		}
		m.exts = append(m.exts, ext)
		m.byID[id] = ext
		if la, ok := ext.(lifecycleAware); ok {
			extID := id
			la.SetLifecycleContext(func(parent context.Context) (context.Context, context.CancelFunc) {
				return m.wrapExtensionContext(parent, extID)
			})
		}
	}
	return m
}

func (m *Manager) settingKey(id string) string {
	return "ext_enabled_" + id
}

func (m *Manager) currentStopChan(id string) chan struct{} {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	ch, ok := m.stopChs[id]
	if !ok {
		ch = make(chan struct{})
		m.stopChs[id] = ch
	}
	return ch
}

func (m *Manager) wrapExtensionContext(parent context.Context, id string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stopCh := m.currentStopChan(id)
	if !m.IsEnabled(ctx, id) {
		cancel()
		return ctx, cancel
	}
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (m *Manager) IsEnabledErr(ctx context.Context, id string) (bool, error) {
	if m.store == nil || m.byID[id] == nil {
		return false, nil
	}
	val, ok, err := m.store.GetSetting(ctx, m.settingKey(id))
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return val == "1" || strings.EqualFold(val, "true"), nil
}

func (m *Manager) IsEnabled(ctx context.Context, id string) bool {
	enabled, err := m.IsEnabledErr(ctx, id)
	return err == nil && enabled
}

func (m *Manager) SetEnabled(ctx context.Context, id string, enabled bool) error {
	ext, ok := m.byID[id]
	if !ok {
		return ErrExtensionNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	val := "false"
	action := "停用"
	if enabled {
		val = "true"
		action = "启用"
	}
	if err := m.store.SetSetting(ctx, m.settingKey(id), val); err != nil {
		return err
	}
	m.stopMu.Lock()
	if !enabled {
		if ch, exists := m.stopChs[id]; exists {
			close(ch)
			delete(m.stopChs, id)
		}
	} else if _, exists := m.stopChs[id]; !exists {
		m.stopChs[id] = make(chan struct{})
	}
	m.stopMu.Unlock()
	_ = m.store.AddLog(ctx, "audit", fmt.Sprintf("[扩展] 管理员%s扩展：%s (%s)", action, ext.Meta().Name, id))
	return nil
}

func (m *Manager) List(ctx context.Context) []Status {
	out := make([]Status, 0, len(m.exts))
	for _, ext := range m.exts {
		meta := ext.Meta()
		out = append(out, Status{
			Metadata: meta,
			Enabled:  m.IsEnabled(ctx, meta.ID),
		})
	}
	return out
}

func (m *Manager) RegisterRoutes(mux *http.ServeMux, require func(scope string, next http.Handler) http.Handler) {
	mux.Handle("GET /api/v1/extensions", require("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"extensions": m.List(r.Context())})
	})))
	mux.Handle("POST /api/v1/extensions/{id}/enable", require("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.handleToggle(w, r, true)
	})))
	mux.Handle("POST /api/v1/extensions/{id}/disable", require("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.handleToggle(w, r, false)
	})))

	for _, ext := range m.exts {
		extID := ext.Meta().ID
		ext.RegisterRoutes(mux, require, func(ctx context.Context) bool {
			return m.IsEnabled(ctx, extID)
		})
	}
}

func (m *Manager) handleToggle(w http.ResponseWriter, r *http.Request, enabled bool) {
	id := strings.TrimSpace(r.PathValue("id"))
	err := m.SetEnabled(r.Context(), id, enabled)
	if errors.Is(err, ErrExtensionNotFound) {
		writeError(w, http.StatusNotFound, "extension_not_found", fmt.Sprintf("未知扩展: %s", id))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "toggle_extension_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "enabled": enabled})
}

func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.RunOnce(ctx)
		}
	}
}

// RunOnce acquires the extension scheduler lease and runs Tick only for enabled extensions.
func (m *Manager) RunOnce(ctx context.Context) {
	if m.store == nil {
		return
	}
	acquired, err := m.store.AcquireLease(ctx, "extensions-scheduler", m.ownerID, 90*time.Second)
	if err != nil || !acquired {
		return
	}
	for _, ext := range m.exts {
		id := ext.Meta().ID
		if !m.IsEnabled(ctx, id) {
			continue
		}
		tickBase, tickCancel := m.wrapExtensionContext(ctx, id)
		tickCtx, cancel := context.WithTimeout(tickBase, 45*time.Second)
		if err := ext.Tick(tickCtx); err != nil && !errors.Is(err, context.Canceled) {
			m.logger.Warn("extension tick error", "extension", id, "error", err)
		}
		cancel()
		tickCancel()
	}
}

var ErrExtensionNotFound = errors.New("extension not found")
var ErrExtensionDisabled = errors.New("extension is disabled")

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}
