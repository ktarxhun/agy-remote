// Package server exposes the HTTP pairing/authentication endpoints and the
// E2EE binary WebSocket RPC/event multiplexer for agy-remote-daemon.
package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	"agyremote/daemon/internal/acp"
	"agyremote/daemon/internal/auth"
	"agyremote/daemon/internal/desktop"
	"agyremote/daemon/internal/store"
	"agyremote/daemon/internal/swap"
	"agyremote/daemon/internal/workspace"
)

const (
	defaultVersion    = "1.0.0"
	maxLogoutBodySize = 1 << 20
)

// Deps groups the backend services wired into the HTTP and WebSocket Server.
type Deps struct {
	Auth      *auth.Manager
	Store     *store.Store
	ACP       *acp.Supervisor
	Swap      *swap.Client
	Workspace *workspace.Service
	Desktop   *desktop.Watcher
	Version   string
	RPID      string
}

// Server serves HTTP auth/pairing routes and encrypted binary WebSocket RPCs.
type Server struct {
	deps    Deps
	version string
	handler http.Handler

	mu      sync.Mutex
	clients map[*wsClient]struct{}
	closed  atomic.Bool
}

// NewServer constructs a Server from deps and builds its HTTP router.
func NewServer(deps Deps) *Server {
	ver := deps.Version
	if ver == "" {
		ver = defaultVersion
	}
	s := &Server{
		deps:    deps,
		version: ver,
		clients: make(map[*wsClient]struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/api/v1/pair/begin", s.requireAuthHandler(func(m *auth.Manager) http.HandlerFunc { return m.HandlePairBegin }))
	mux.HandleFunc("/api/v1/pair/finish", s.requireAuthHandler(func(m *auth.Manager) http.HandlerFunc { return m.HandlePairFinish }))
	mux.HandleFunc("/api/v1/auth/begin", s.requireAuthHandler(func(m *auth.Manager) http.HandlerFunc { return m.HandleAuthBegin }))
	mux.HandleFunc("/api/v1/auth/finish", s.requireAuthHandler(func(m *auth.Manager) http.HandlerFunc { return m.HandleAuthFinish }))
	mux.HandleFunc("/api/v1/auth/cookie/begin", s.requireAuthHandler(func(m *auth.Manager) http.HandlerFunc { return m.HandleAuthCookieBegin }))
	mux.HandleFunc("/api/v1/auth/cookie/finish", s.requireAuthHandler(func(m *auth.Manager) http.HandlerFunc { return m.HandleAuthCookieFinish }))
	mux.HandleFunc("/api/v1/auth/resume", s.handleAuthResume)
	mux.HandleFunc("/api/v1/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("/ws", s.handleWS)

	s.handler = mux
	return s
}

// Handler returns the configured HTTP handler for the daemon server.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Close closes all active WebSocket connections cleanly.
func (s *Server) Close() error {
	s.closed.Store(true)
	s.mu.Lock()
	clients := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	s.clients = make(map[*wsClient]struct{})
	s.mu.Unlock()

	for _, c := range clients {
		c.closeNow("server shutdown")
	}
	return nil
}

// CloseSessionWS terminates any active WebSocket connections bound to sid.
func (s *Server) CloseSessionWS(sid string) {
	if sid == "" {
		return
	}
	s.mu.Lock()
	var targets []*wsClient
	for c := range s.clients {
		if c.sid == sid {
			targets = append(targets, c)
		}
	}
	s.mu.Unlock()

	for _, c := range targets {
		c.closeNow("session closed")
	}
}

// CloseDeviceWS terminates any active WebSocket connections bound to deviceID.
func (s *Server) CloseDeviceWS(deviceID string) {
	if deviceID == "" {
		return
	}
	s.mu.Lock()
	var targets []*wsClient
	for c := range s.clients {
		if c.deviceID == deviceID {
			targets = append(targets, c)
		}
	}
	s.mu.Unlock()

	for _, c := range targets {
		c.closeNow("device revoked")
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"version": s.version,
	})
}

func (s *Server) requireAuthHandler(pick func(*auth.Manager) http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Auth == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "auth service unavailable")
			return
		}
		pick(s.deps.Auth)(w, r)
	}
}

func (s *Server) handleAuthResume(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "auth service unavailable")
		return
	}
	bodyBytes, ok := readAndRestoreBody(w, r, maxLogoutBodySize)
	if !ok {
		return
	}
	var req struct {
		OldSID string `json:"old_sid"`
	}
	_ = json.Unmarshal(bodyBytes, &req)

	rec := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
	s.deps.Auth.HandleAuthResume(rec, r)
	if rec.status == http.StatusOK && req.OldSID != "" {
		s.CloseSessionWS(req.OldSID)
	}
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "auth service unavailable")
		return
	}
	bodyBytes, ok := readAndRestoreBody(w, r, maxLogoutBodySize)
	if !ok {
		return
	}
	var req struct {
		SID string `json:"sid"`
	}
	_ = json.Unmarshal(bodyBytes, &req)

	rec := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
	s.deps.Auth.HandleAuthLogout(rec, r)
	if rec.status == http.StatusOK && req.SID != "" {
		s.CloseSessionWS(req.SID)
	}
}

func readAndRestoreBody(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	limited := http.MaxBytesReader(w, r.Body, maxBytes)
	bodyBytes, err := io.ReadAll(limited)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	return bodyBytes, true
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
