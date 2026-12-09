package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"agyremote/daemon/internal/acp"
	"agyremote/daemon/internal/auth"
	"agyremote/daemon/internal/desktop"
	"agyremote/daemon/internal/swap"
	"agyremote/daemon/internal/workspace"
)

const (
	wsReadLimitBytes      = 16 * 1024 * 1024 // 16 MiB for 10 MiB base64 attachments + overhead
	wsWriteTimeout        = 15 * time.Second
	wsSessionPollInterval = 15 * time.Second
	wsMaxOutboundQueue    = 1024
	defaultDesktopLimit   = 50
)

type rpcRequest struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	Type   string    `json:"type"`
	ID     string    `json:"id"`
	Result any       `json:"result,omitempty"`
	Error  *rpcError `json:"error,omitempty"`
}

type pushEventEnvelope struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Event any    `json:"event"`
}

type desktopUpdateEvent struct {
	ConvID       string                  `json:"conv_id"`
	Entry        desktop.TranscriptEntry `json:"entry"`
	TurnFinished bool                    `json:"turn_finished"`
}

type wsClient struct {
	srv      *Server
	conn     *websocket.Conn
	sid      string
	deviceID string
	sess     *auth.ActiveSession

	cancel context.CancelFunc

	writeMu sync.Mutex
	queueMu sync.Mutex
	queue   [][]byte
	notify  chan struct{}
	closed  bool
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.closed.Load() {
		writeJSONError(w, http.StatusServiceUnavailable, "server shutting down")
		return
	}
	if s.deps.Auth == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "auth service unavailable")
		return
	}

	sid := r.URL.Query().Get("sid")
	sess, ok := s.deps.Auth.ValidateSession(sid)
	if !ok || sess == nil || sess.Cipher == nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized session")
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: s.wsOriginPatterns(),
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(wsReadLimitBytes)

	connCtx, cancel := context.WithCancel(r.Context())
	client := &wsClient{
		srv:      s,
		conn:     conn,
		sid:      sid,
		deviceID: sess.DeviceID,
		sess:     sess,
		cancel:   cancel,
		notify:   make(chan struct{}, 1),
	}

	s.registerClient(client)
	defer func() {
		s.unregisterClient(client)
		client.closeNow("connection ended")
	}()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		client.writeLoop(connCtx)
	}()

	client.readLoop(connCtx, &wg)
	cancel()
	wg.Wait()
}

func (s *Server) wsOriginPatterns() []string {
	patterns := make([]string, 0, 3)
	if rpID := strings.TrimSpace(s.deps.RPID); rpID != "" {
		patterns = append(patterns, rpID)
	}
	patterns = append(patterns, "127.0.0.1:*", "localhost:*")
	return patterns
}

func (s *Server) registerClient(c *wsClient) {
	s.mu.Lock()
	s.clients[c] = struct{}{}
	s.mu.Unlock()
}

func (s *Server) unregisterClient(c *wsClient) {
	s.mu.Lock()
	delete(s.clients, c)
	s.mu.Unlock()
}

// HandleACPEvent satisfies acp.EventSink and broadcasts ACP SessionEvents as E2EE frames.
func (s *Server) HandleACPEvent(ev acp.SessionEvent) {
	s.broadcastEvent("acp.event", ev)
}

// HandleDesktopUpdate broadcasts live read-only desktop transcript updates as E2EE frames.
func (s *Server) HandleDesktopUpdate(convID string, entry desktop.TranscriptEntry, turnFinished bool) {
	s.broadcastEvent("desktop.update", desktopUpdateEvent{
		ConvID:       convID,
		Entry:        entry,
		TurnFinished: turnFinished,
	})
}

// BroadcastSwapUpdated pushes an updated agy-swap quota snapshot to active clients.
func (s *Server) BroadcastSwapUpdated(snap swap.Snapshot) {
	s.broadcastEvent("swap.updated", snap)
}

func (s *Server) broadcastEvent(name string, event any) {
	if s.closed.Load() {
		return
	}
	raw, err := json.Marshal(pushEventEnvelope{
		Type:  "event",
		Name:  name,
		Event: event,
	})
	if err != nil {
		return
	}

	s.mu.Lock()
	clients := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	s.mu.Unlock()

	for _, c := range clients {
		if s.deps.Auth != nil {
			if _, ok := s.deps.Auth.ValidateSession(c.sid); !ok {
				c.closeNow("session expired")
				continue
			}
		}
		c.enqueue(raw)
	}
}

func (c *wsClient) isClosed() bool {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	return c.closed
}

func (c *wsClient) closeNow(_ string) {
	c.queueMu.Lock()
	already := c.closed
	c.closed = true
	c.queue = nil
	c.queueMu.Unlock()

	if c.cancel != nil {
		c.cancel()
	}
	if !already && c.conn != nil {
		_ = c.conn.CloseNow()
	}
}

func (c *wsClient) enqueue(plain []byte) bool {
	c.queueMu.Lock()
	if c.closed {
		c.queueMu.Unlock()
		return false
	}
	if len(c.queue) >= wsMaxOutboundQueue {
		c.queueMu.Unlock()
		c.closeNow("outbound queue overflow")
		return false
	}
	c.queue = append(c.queue, plain)
	c.queueMu.Unlock()

	select {
	case c.notify <- struct{}{}:
	default:
	}
	return true
}

func (c *wsClient) sendJSON(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.enqueue(raw)
}

func (c *wsClient) popNext() ([]byte, bool) {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if c.closed || len(c.queue) == 0 {
		return nil, false
	}
	msg := c.queue[0]
	c.queue[0] = nil
	c.queue = c.queue[1:]
	return msg, true
}

func (c *wsClient) writeLoop(ctx context.Context) {
	ticker := time.NewTicker(wsSessionPollInterval)
	defer ticker.Stop()

	for {
		for {
			plain, ok := c.popNext()
			if !ok {
				break
			}
			if err := c.writeEncryptedFrame(ctx, plain); err != nil {
				c.closeNow("write failed")
				return
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-c.notify:
		case <-ticker.C:
			if c.srv.deps.Auth != nil {
				if _, ok := c.srv.deps.Auth.ValidateSession(c.sid); !ok {
					c.closeNow("session expired")
					return
				}
			}
		}
	}
}

// writeEncryptedFrame encrypts and writes atomically under writeMu so FrameCipher
// sequence numbers never hit the wire out of order across concurrent events/RPCs.
func (c *wsClient) writeEncryptedFrame(ctx context.Context, plain []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if c.isClosed() {
		return errors.New("connection closed")
	}
	if c.srv.deps.Auth != nil {
		if _, ok := c.srv.deps.Auth.ValidateSession(c.sid); !ok {
			return errors.New("session expired or revoked")
		}
	}

	frame, err := c.sess.Cipher.Encrypt(plain)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
	defer cancel()
	return c.conn.Write(writeCtx, websocket.MessageBinary, frame)
}

func (c *wsClient) readLoop(ctx context.Context, wg *sync.WaitGroup) {
	for {
		msgType, rawFrame, err := c.conn.Read(ctx)
		if err != nil {
			return
		}
		if msgType != websocket.MessageBinary {
			_ = c.conn.Close(websocket.StatusUnsupportedData, "binary frames required")
			return
		}

		if c.srv.deps.Auth != nil {
			if _, ok := c.srv.deps.Auth.ValidateSession(c.sid); !ok {
				_ = c.conn.Close(websocket.StatusPolicyViolation, "session expired or revoked")
				return
			}
		}

		plain, err := c.sess.Cipher.Decrypt(rawFrame)
		if err != nil {
			_ = c.conn.Close(websocket.StatusPolicyViolation, "frame decryption failed")
			return
		}

		var req rpcRequest
		if err := json.Unmarshal(plain, &req); err != nil {
			continue
		}
		if req.Type != "request" || req.ID == "" || req.Method == "" {
			if req.ID != "" {
				c.sendJSON(rpcResponse{
					Type:  "response",
					ID:    req.ID,
					Error: &rpcError{Code: "invalid_request", Message: "invalid rpc request envelope"},
				})
			}
			continue
		}

		wg.Add(1)
		go func(r rpcRequest) {
			defer wg.Done()
			resp := c.srv.dispatchRPC(ctx, r)
			c.sendJSON(resp)
		}(req)
	}
}

func (s *Server) dispatchRPC(ctx context.Context, req rpcRequest) rpcResponse {
	result, rpcErr := s.executeMethod(ctx, req.Method, req.Params)
	if rpcErr != nil {
		return rpcResponse{
			Type:  "response",
			ID:    req.ID,
			Error: rpcErr,
		}
	}
	return rpcResponse{
		Type:   "response",
		ID:     req.ID,
		Result: result,
	}
}

func (s *Server) executeMethod(ctx context.Context, method string, rawParams json.RawMessage) (any, *rpcError) {
	switch method {
	// -------------------------------------------------------------------------
	// Sessions & ACP
	// -------------------------------------------------------------------------
	case "sessions.list":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		sessions, err := s.deps.ACP.ListSessions(ctx)
		if err != nil {
			return nil, mapErr(err)
		}
		if sessions == nil {
			sessions = []acp.SessionSummary{}
		}
		return map[string]any{"sessions": sessions}, nil

	case "sessions.create":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ProjectPath string `json:"project_path"`
			Model       string `json:"model"`
			Effort      string `json:"effort"`
			Mode        string `json:"mode"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ProjectPath == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "project_path is required"}
		}
		sum, callErr := s.deps.ACP.CreateSession(ctx, p.ProjectPath, p.Model, p.Effort, p.Mode)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"session": sum}, nil

	case "sessions.resume":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ConversationID string `json:"conversation_id"`
			ProjectPath    string `json:"project_path"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		sum, callErr := s.deps.ACP.ResumeSession(ctx, p.ConversationID, p.ProjectPath)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"session": sum}, nil

	case "sessions.rename":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID string `json:"thread_id"`
			Title    string `json:"title"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id is required"}
		}
		sum, callErr := s.deps.ACP.RenameSession(p.ThreadID, p.Title)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"session": sum}, nil

	case "sessions.delete":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID string `json:"thread_id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id is required"}
		}
		if callErr := s.deps.ACP.DeleteSession(ctx, p.ThreadID); callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"ok": true}, nil

	case "acp.prompt":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID    string `json:"thread_id"`
			Text        string `json:"text"`
			Attachments []struct {
				Kind       string `json:"kind"`
				Name       string `json:"name"`
				MimeType   string `json:"mime_type"`
				Path       string `json:"path"`
				Data       []byte `json:"data"`
				DataBase64 string `json:"data_base64"`
			} `json:"attachments"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id is required"}
		}
		atts := make([]acp.PromptAttachment, 0, len(p.Attachments))
		for _, a := range p.Attachments {
			data := a.Data
			if len(data) == 0 && a.DataBase64 != "" {
				decoded, decErr := decodeFlexibleBase64(a.DataBase64)
				if decErr != nil {
					return nil, &rpcError{Code: "invalid_params", Message: "invalid attachment base64"}
				}
				data = decoded
			}
			atts = append(atts, acp.PromptAttachment{
				Kind:     a.Kind,
				Name:     a.Name,
				MimeType: a.MimeType,
				Path:     a.Path,
				Data:     data,
			})
		}
		if callErr := s.deps.ACP.SendPrompt(ctx, p.ThreadID, p.Text, atts); callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"ok": true}, nil

	case "acp.cancel":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID string `json:"thread_id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id is required"}
		}
		if callErr := s.deps.ACP.CancelTurn(ctx, p.ThreadID); callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"ok": true}, nil

	case "acp.permission.respond":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID  string `json:"thread_id"`
			RequestID string `json:"request_id"`
			Decision  string `json:"decision"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" || p.RequestID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id and request_id are required"}
		}
		if callErr := s.deps.ACP.RespondPermission(ctx, p.ThreadID, p.RequestID, p.Decision); callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"ok": true}, nil

	case "acp.question.respond":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID  string          `json:"thread_id"`
			RequestID string          `json:"request_id"`
			Answer    json.RawMessage `json:"answer"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" || p.RequestID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id and request_id are required"}
		}
		if callErr := s.deps.ACP.RespondQuestion(ctx, p.ThreadID, p.RequestID, p.Answer); callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"ok": true}, nil

	case "acp.config.set":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID string `json:"thread_id"`
			OptionID string `json:"option_id"`
			Value    string `json:"value"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" || p.OptionID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id and option_id are required"}
		}
		if callErr := s.deps.ACP.SetConfigOption(ctx, p.ThreadID, p.OptionID, p.Value); callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"ok": true}, nil

	case "acp.swap_retry.confirm":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID string `json:"thread_id"`
			Proceed  bool   `json:"proceed"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id is required"}
		}
		if callErr := s.deps.ACP.ConfirmSwapRetry(ctx, p.ThreadID, p.Proceed); callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"ok": true}, nil

	case "replay":
		if s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "acp supervisor unavailable"}
		}
		var p struct {
			ThreadID     string `json:"thread_id"`
			AfterEventID uint64 `json:"after_event_id"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ThreadID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "thread_id is required"}
		}
		events := s.deps.ACP.ReplayEvents(p.ThreadID, p.AfterEventID)
		if events == nil {
			events = []acp.SessionEvent{}
		}
		return map[string]any{"events": events}, nil

	// -------------------------------------------------------------------------
	// agy-swap Quota & Account Rotation
	// -------------------------------------------------------------------------
	case "swap.snapshot":
		if s.deps.Swap == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "swap client unavailable"}
		}
		snap, callErr := s.deps.Swap.GetSnapshot(ctx)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"snapshot": snap}, nil

	case "swap.refresh":
		if s.deps.Swap == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "swap client unavailable"}
		}
		snap, callErr := s.deps.Swap.RefreshLimits(ctx)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		s.BroadcastSwapUpdated(snap)
		return map[string]any{"snapshot": snap}, nil

	case "swap.switch":
		if s.deps.Swap == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "swap client unavailable"}
		}
		var p struct {
			Account string `json:"account"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		var (
			snap    swap.Snapshot
			callErr error
		)
		if s.deps.ACP != nil {
			if err := s.deps.ACP.ManualSwapAccount(ctx, p.Account); err != nil {
				return nil, mapErr(err)
			}
			snap, callErr = s.deps.Swap.GetSnapshot(ctx)
		} else {
			snap, callErr = s.deps.Swap.Switch(ctx, p.Account)
		}
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		s.BroadcastSwapUpdated(snap)
		return map[string]any{"snapshot": snap}, nil

	case "swap.next":
		if s.deps.Swap == nil && s.deps.ACP == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "swap client unavailable"}
		}
		var (
			snap    swap.Snapshot
			callErr error
		)
		if s.deps.ACP != nil {
			snap, callErr = s.deps.ACP.ManualSwapNext(ctx)
		} else {
			snap, callErr = s.deps.Swap.Next(ctx)
		}
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		s.BroadcastSwapUpdated(snap)
		return map[string]any{"snapshot": snap}, nil

	// -------------------------------------------------------------------------
	// Workspace & Git Diffs
	// -------------------------------------------------------------------------
	case "workspace.projects":
		if s.deps.Workspace == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "workspace service unavailable"}
		}
		projects, callErr := s.deps.Workspace.ListProjects(ctx)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		if projects == nil {
			projects = []workspace.ProjectInfo{}
		}
		return map[string]any{"projects": projects}, nil

	case "workspace.files.search":
		if s.deps.Workspace == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "workspace service unavailable"}
		}
		var p struct {
			ProjectPath string `json:"project_path"`
			Query       string `json:"query"`
			Limit       int    `json:"limit"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ProjectPath == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "project_path is required"}
		}
		files, callErr := s.deps.Workspace.SearchFiles(ctx, p.ProjectPath, p.Query, p.Limit)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		if files == nil {
			files = []string{}
		}
		return map[string]any{"files": files}, nil

	case "git.status":
		if s.deps.Workspace == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "workspace service unavailable"}
		}
		var p struct {
			ProjectPath string `json:"project_path"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ProjectPath == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "project_path is required"}
		}
		files, callErr := s.deps.Workspace.ListChangedFiles(ctx, p.ProjectPath)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		if files == nil {
			files = []workspace.ChangedFile{}
		}
		return map[string]any{"files": files}, nil

	case "git.diff":
		if s.deps.Workspace == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "workspace service unavailable"}
		}
		var p struct {
			ProjectPath string `json:"project_path"`
			RelFile     string `json:"rel_file"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ProjectPath == "" || p.RelFile == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "project_path and rel_file are required"}
		}
		diff, callErr := s.deps.Workspace.GetFileDiff(ctx, p.ProjectPath, p.RelFile)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		return map[string]any{"diff": diff}, nil

	// -------------------------------------------------------------------------
	// Desktop Transcript Monitor (Read-Only)
	// -------------------------------------------------------------------------
	case "desktop.list":
		if s.deps.Desktop == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "desktop watcher unavailable"}
		}
		var p struct {
			Limit int `json:"limit"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		limit := p.Limit
		if limit <= 0 {
			limit = defaultDesktopLimit
		}
		convs, callErr := s.deps.Desktop.ListConversations(limit)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		if convs == nil {
			convs = []desktop.DesktopConversation{}
		}
		return map[string]any{"conversations": convs}, nil

	case "desktop.transcript":
		if s.deps.Desktop == nil {
			return nil, &rpcError{Code: "service_unavailable", Message: "desktop watcher unavailable"}
		}
		var p struct {
			ConvID    string `json:"conv_id"`
			AfterStep *int   `json:"after_step"`
		}
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		if p.ConvID == "" {
			return nil, &rpcError{Code: "invalid_params", Message: "conv_id is required"}
		}
		afterStep := -1
		if p.AfterStep != nil {
			afterStep = *p.AfterStep
		}
		entries, callErr := s.deps.Desktop.ReadTranscript(p.ConvID, afterStep)
		if callErr != nil {
			return nil, mapErr(callErr)
		}
		if entries == nil {
			entries = []desktop.TranscriptEntry{}
		}
		return map[string]any{
			"conv_id": p.ConvID,
			"entries": entries,
		}, nil

	default:
		return nil, &rpcError{
			Code:    "unknown_method",
			Message: "unknown rpc method: " + method,
		}
	}
}

func decodeParams(raw json.RawMessage, dst any) *rpcError {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return &rpcError{
			Code:    "invalid_params",
			Message: "invalid params json: " + err.Error(),
		}
	}
	return nil
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.URLEncoding.DecodeString(s)
}

func mapErr(err error) *rpcError {
	switch {
	case errors.Is(err, acp.ErrSessionNotFound),
		errors.Is(err, acp.ErrPermissionNotFound),
		errors.Is(err, acp.ErrQuestionNotFound),
		errors.Is(err, acp.ErrNoPendingSwapRetry),
		errors.Is(err, os.ErrNotExist):
		return &rpcError{Code: "not_found", Message: err.Error()}
	case errors.Is(err, workspace.ErrPathOutsideWorkspace):
		return &rpcError{Code: "forbidden", Message: err.Error()}
	case errors.Is(err, acp.ErrInvalidDecision),
		errors.Is(err, acp.ErrInvalidAnswer),
		errors.Is(err, acp.ErrEmptyPrompt),
		errors.Is(err, acp.ErrInvalidConversationID),
		errors.Is(err, workspace.ErrInvalidRelativePath),
		errors.Is(err, workspace.ErrAttachmentTooLarge),
		errors.Is(err, workspace.ErrNotGitRepo),
		errors.Is(err, swap.ErrEmptyAccount),
		errors.Is(err, swap.ErrInvalidAccount):
		return &rpcError{Code: "invalid_params", Message: err.Error()}
	case errors.Is(err, acp.ErrWaitingSwapConfirm):
		return &rpcError{Code: "conflict", Message: err.Error()}
	default:
		return &rpcError{Code: "internal_error", Message: err.Error()}
	}
}
