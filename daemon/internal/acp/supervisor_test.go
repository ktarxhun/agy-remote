package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agyremote/daemon/internal/swap"
	"agyremote/daemon/internal/workspace"
)

// fakeSwapper implements Swapper for deterministic unit tests.
type fakeSwapper struct {
	mu           sync.Mutex
	activeEmail  string
	nextQueue    []string
	autoSwap     swap.AutoSwapStatus
	snapshotErr  error
	nextErr      error
	switchErr    error
	onNext       func()
	nextCalls    int
	switchCalls  []string
	snapshotCall int
}

func newFakeSwapper(initial string, nextQueue ...string) *fakeSwapper {
	return &fakeSwapper{
		activeEmail: initial,
		nextQueue:   nextQueue,
		autoSwap: swap.AutoSwapStatus{
			Enabled:     true,
			Mode:        "turn-boundary",
			HandoffMode: "clean-summary",
		},
	}
}

func (f *fakeSwapper) GetSnapshot(_ context.Context) (swap.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapshotCall++
	if f.snapshotErr != nil {
		return swap.Snapshot{}, f.snapshotErr
	}
	return swap.Snapshot{
		ActiveEmail: f.activeEmail,
		AutoSwap:    f.autoSwap,
		FetchedAt:   time.Now().UTC(),
	}, nil
}

func (f *fakeSwapper) Next(_ context.Context) (swap.Snapshot, error) {
	f.mu.Lock()
	hook := f.onNext
	f.mu.Unlock()
	if hook != nil {
		hook()
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextCalls++
	if f.nextErr != nil {
		return swap.Snapshot{}, f.nextErr
	}
	if len(f.nextQueue) == 0 {
		return swap.Snapshot{}, errors.New("no eligible next account")
	}
	f.activeEmail = f.nextQueue[0]
	f.nextQueue = f.nextQueue[1:]
	return swap.Snapshot{
		ActiveEmail: f.activeEmail,
		AutoSwap:    f.autoSwap,
		FetchedAt:   time.Now().UTC(),
	}, nil
}

func (f *fakeSwapper) Switch(_ context.Context, account string) (swap.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.switchCalls = append(f.switchCalls, account)
	if f.switchErr != nil {
		return swap.Snapshot{}, f.switchErr
	}
	f.activeEmail = account
	return swap.Snapshot{
		ActiveEmail: f.activeEmail,
		AutoSwap:    f.autoSwap,
		FetchedAt:   time.Now().UTC(),
	}, nil
}

func (f *fakeSwapper) NextCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nextCalls
}

func (f *fakeSwapper) SwitchCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.switchCalls))
	copy(out, f.switchCalls)
	return out
}

// fakeACPProcess simulates an `agy acp` subprocess speaking real newline-delimited
// JSON-RPC 2.0 over io.Pipe stdin/stdout.
type fakeACPProcess struct {
	id          int
	projectPath string
	account     string

	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter

	writeMu sync.Mutex
	mu      sync.Mutex
	closed  bool
	doneCh  chan struct{}

	// Recorded wire traffic
	initParams     json.RawMessage
	authCalls      []string
	newCalls       int
	loadCalls      []string
	resumeCalls    []string
	closeCalls     []string
	listCalls      int
	cancelCalls    int
	configCalls    []map[string]any
	promptCalls    []recordedPrompt
	cancelSignalCh chan struct{}

	// Pending agent -> client requests awaiting client JSON-RPC response
	agentRespMu sync.Mutex
	agentResp   map[string]chan fakeRPCResp

	// Customizable handlers
	onInitialize      func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onAuthenticate    func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onSessionNew      func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onSessionLoad     func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onSessionResume   func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onSessionList     func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onSessionClose    func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onSessionPrompt   func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
	onSessionCancel   func(p *fakeACPProcess, params json.RawMessage)
	onSetConfigOption func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError)
}

type recordedPrompt struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type fakeRPCResp struct {
	Result json.RawMessage
	Error  *RPCError
}

func newFakeACPProcess(id int, projectPath, account string) *fakeACPProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &fakeACPProcess{
		id:             id,
		projectPath:    projectPath,
		account:        account,
		stdinR:         inR,
		stdinW:         inW,
		stdoutR:        outR,
		stdoutW:        outW,
		doneCh:         make(chan struct{}),
		cancelSignalCh: make(chan struct{}, 8),
		agentResp:      make(map[string]chan fakeRPCResp),
	}
	go p.serve()
	return p
}

func (p *fakeACPProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeACPProcess) Stdout() io.ReadCloser { return p.stdoutR }

func (p *fakeACPProcess) Close() error {
	p.mu.Lock()
	already := p.closed
	p.closed = true
	p.mu.Unlock()
	if already {
		return nil
	}
	_ = p.stdinW.Close()
	_ = p.stdinR.Close()
	_ = p.stdoutW.Close()
	_ = p.stdoutR.Close()
	<-p.doneCh
	return nil
}

func (p *fakeACPProcess) IsClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *fakeACPProcess) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdoutW.Write(data)
	return err
}

func (p *fakeACPProcess) SendNotification(method string, params any) error {
	return p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (p *fakeACPProcess) SendRequest(id any, method string, params any) (json.RawMessage, *RPCError, error) {
	rawID, err := json.Marshal(id)
	if err != nil {
		return nil, nil, err
	}
	key := string(rawID)
	ch := make(chan fakeRPCResp, 1)
	p.agentRespMu.Lock()
	p.agentResp[key] = ch
	p.agentRespMu.Unlock()

	if err := p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(rawID),
		"method":  method,
		"params":  params,
	}); err != nil {
		return nil, nil, err
	}

	select {
	case resp := <-ch:
		return resp.Result, resp.Error, nil
	case <-p.doneCh:
		return nil, nil, io.EOF
	}
}

func (p *fakeACPProcess) serve() {
	defer close(p.doneCh)
	reader := bufio.NewReaderSize(p.stdinR, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var msg struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id,omitempty"`
				Method  string          `json:"method,omitempty"`
				Params  json.RawMessage `json:"params,omitempty"`
				Result  json.RawMessage `json:"result,omitempty"`
				Error   *RPCError       `json:"error,omitempty"`
			}
			if jErr := json.Unmarshal(line, &msg); jErr == nil {
				if msg.Method == "" && len(msg.ID) > 0 {
					// Client response to an Agent -> Client request
					key := strings.TrimSpace(string(msg.ID))
					p.agentRespMu.Lock()
					ch := p.agentResp[key]
					delete(p.agentResp, key)
					p.agentRespMu.Unlock()
					if ch != nil {
						ch <- fakeRPCResp{Result: msg.Result, Error: msg.Error}
					}
				} else if msg.Method != "" {
					// Handle requests asynchronously so session/cancel and permission responses
					// can arrive while session/prompt is still in progress.
					go p.handleIncoming(msg.ID, msg.Method, msg.Params)
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *fakeACPProcess) handleIncoming(id json.RawMessage, method string, params json.RawMessage) {
	var res any
	var rpcErr *RPCError

	switch method {
	case "initialize":
		p.mu.Lock()
		p.initParams = append(json.RawMessage(nil), params...)
		fn := p.onInitialize
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "Fake ACP", "version": "1.0.0"},
				"agentCapabilities": map[string]any{
					"loadSession": true,
					"promptCapabilities": map[string]any{
						"image":           true,
						"embeddedContext": true,
					},
					"sessionCapabilities": map[string]any{
						"load":  map[string]any{},
						"list":  map[string]any{},
						"close": map[string]any{},
					},
				},
			}
		}
	case "authenticate":
		var ap struct {
			MethodID string `json:"methodId"`
		}
		_ = json.Unmarshal(params, &ap)
		p.mu.Lock()
		p.authCalls = append(p.authCalls, ap.MethodID)
		fn := p.onAuthenticate
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{}
		}
	case "session/new":
		p.mu.Lock()
		p.newCalls++
		n := p.newCalls
		fn := p.onSessionNew
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{
				"sessionId": "conv-" + string(rune('0'+p.id)) + "-" + string(rune('0'+n)),
			}
		}
	case "session/load":
		var lp struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(params, &lp)
		p.mu.Lock()
		p.loadCalls = append(p.loadCalls, lp.SessionID)
		fn := p.onSessionLoad
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{}
		}
	case "session/resume":
		var rp struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(params, &rp)
		p.mu.Lock()
		p.resumeCalls = append(p.resumeCalls, rp.SessionID)
		fn := p.onSessionResume
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{}
		}
	case "session/list":
		p.mu.Lock()
		p.listCalls++
		fn := p.onSessionList
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{"sessions": []any{}}
		}
	case "session/close":
		var cp struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(params, &cp)
		p.mu.Lock()
		p.closeCalls = append(p.closeCalls, cp.SessionID)
		fn := p.onSessionClose
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{}
		}
	case "session/set_config_option":
		var m map[string]any
		_ = json.Unmarshal(params, &m)
		p.mu.Lock()
		p.configCalls = append(p.configCalls, m)
		fn := p.onSetConfigOption
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{"configOptions": []any{}}
		}
	case "session/prompt":
		var pp recordedPrompt
		_ = json.Unmarshal(params, &pp)
		p.mu.Lock()
		p.promptCalls = append(p.promptCalls, pp)
		fn := p.onSessionPrompt
		p.mu.Unlock()
		if fn != nil {
			res, rpcErr = fn(p, params)
		} else {
			res = map[string]any{"stopReason": "end_turn"}
		}
	case "session/cancel":
		p.mu.Lock()
		p.cancelCalls++
		fn := p.onSessionCancel
		p.mu.Unlock()
		select {
		case p.cancelSignalCh <- struct{}{}:
		default:
		}
		if fn != nil {
			fn(p, params)
		}
		return // notification, no response
	default:
		rpcErr = &RPCError{Code: -32601, Message: "method not found: " + method}
	}

	if len(id) == 0 {
		return
	}
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
	}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = res
	}
	_ = p.writeJSON(resp)
}

func (p *fakeACPProcess) PromptCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.promptCalls)
}

func (p *fakeACPProcess) Prompts() []recordedPrompt {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]recordedPrompt, len(p.promptCalls))
	copy(out, p.promptCalls)
	return out
}

func (p *fakeACPProcess) CancelCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cancelCalls
}

func (p *fakeACPProcess) LoadCalls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.loadCalls))
	copy(out, p.loadCalls)
	return out
}

// fakeFactory implements WorkerFactory and invokes a setup hook for each spawned worker.
type fakeFactory struct {
	mu      sync.Mutex
	swapper *fakeSwapper
	workers []*fakeACPProcess
	setup   func(index int, proc *fakeACPProcess)
}

func (f *fakeFactory) Spawn(_ context.Context, projectPath string) (WorkerProcess, error) {
	f.mu.Lock()
	idx := len(f.workers)
	acct := ""
	if f.swapper != nil {
		f.swapper.mu.Lock()
		acct = f.swapper.activeEmail
		f.swapper.mu.Unlock()
	}
	proc := newFakeACPProcess(idx+1, projectPath, acct)
	if f.setup != nil {
		f.setup(idx, proc)
	}
	f.workers = append(f.workers, proc)
	f.mu.Unlock()
	return proc, nil
}

func (f *fakeFactory) Workers() []*fakeACPProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*fakeACPProcess, len(f.workers))
	copy(out, f.workers)
	return out
}

// eventCollector safely records streamed SessionEvents and wakes waiters immediately.
type eventCollector struct {
	mu     sync.Mutex
	events []SessionEvent
	notify chan struct{}
}

func newEventCollector() *eventCollector {
	return &eventCollector{notify: make(chan struct{}, 1)}
}

func (c *eventCollector) Sink(ev SessionEvent) {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func (c *eventCollector) Snapshot() []SessionEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]SessionEvent, len(c.events))
	copy(out, c.events)
	return out
}

func (c *eventCollector) WaitFor(t *testing.T, timeout time.Duration, desc string, pred func(SessionEvent) bool) SessionEvent {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		for _, ev := range c.events {
			if pred(ev) {
				c.mu.Unlock()
				return ev
			}
		}
		c.mu.Unlock()
		select {
		case <-c.notify:
		case <-deadline.C:
			t.Fatalf("timed out after %v waiting for event: %s (seen %d events)", timeout, desc, len(c.Snapshot()))
		}
	}
}

func (c *eventCollector) WaitCount(t *testing.T, timeout time.Duration, want int) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		n := len(c.events)
		c.mu.Unlock()
		if n >= want {
			return
		}
		select {
		case <-c.notify:
		case <-deadline.C:
			t.Fatalf("timed out after %v waiting for %d events (got %d)", timeout, want, n)
		}
	}
}

func promptAllText(blocks []ContentBlock) string {
	var b strings.Builder
	for _, blk := range blocks {
		if blk.Text != "" {
			b.WriteString(blk.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// -----------------------------------------------------------------------------
// Required Test 1: Session Lifecycle, Prompt, Permission & Cancel
// -----------------------------------------------------------------------------

func TestAcpSessionLifecyclePromptPermissionAndCancel(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	ws, err := workspace.NewService([]string{projDir}, filepath.Join(t.TempDir(), "attach"), 0)
	if err != nil {
		t.Fatalf("workspace.NewService: %v", err)
	}
	swapper := newFakeSwapper("pro1@example.com")
	events := newEventCollector()

	var permDecisionSeen atomic.Value
	var turnCount atomic.Int32
	cancelTurnStarted := make(chan struct{})

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-lifecycle-1"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				n := turnCount.Add(1)
				if n == 1 {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-lifecycle-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Checking files..."},
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-lifecycle-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-1",
							"title":         "Bash: go test",
							"kind":          "execute",
							"status":        "in_progress",
						},
					})
					res, rpcErr, err := p.SendRequest(77, "session/request_permission", map[string]any{
						"sessionId": "conv-lifecycle-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-1",
							"title":      "Bash: go test",
							"kind":       "execute",
						},
						"options": []map[string]any{
							{"optionId": "opt-allow-once", "name": "Allow once", "kind": "allow_once"},
							{"optionId": "opt-allow-always", "name": "Allow always", "kind": "allow_always"},
							{"optionId": "opt-deny", "name": "Deny", "kind": "reject_once"},
						},
					})
					if err != nil || rpcErr != nil {
						return nil, &RPCError{Code: -32000, Message: "permission failed"}
					}
					permDecisionSeen.Store(string(res))
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-lifecycle-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call_update",
							"toolCallId":    "tc-1",
							"status":        "completed",
							"rawOutput":     map[string]any{"stdout": "PASS"},
						},
					})
					return map[string]any{"stopReason": "end_turn"}, nil
				}

				// Second turn blocks until session/cancel arrives.
				close(cancelTurnStarted)
				<-p.cancelSignalCh
				return map[string]any{"stopReason": "cancelled"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, ws, events.Sink)
	defer sup.Close(ctx)

	summary, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if summary.ThreadID == "" {
		t.Fatalf("expected non-empty ThreadID")
	}
	if summary.ConversationID != "conv-lifecycle-1" {
		t.Fatalf("ConversationID = %q, want conv-lifecycle-1", summary.ConversationID)
	}
	if summary.BoundAccount != "pro1@example.com" {
		t.Fatalf("BoundAccount = %q, want pro1@example.com", summary.BoundAccount)
	}

	// Verify initialize sent honest clientInfo.name = "AgyRemote".
	workers := factory.Workers()
	if len(workers) != 1 {
		t.Fatalf("spawned %d workers, want 1", len(workers))
	}
	var initReq struct {
		ProtocolVersion int `json:"protocolVersion"`
		ClientInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"clientInfo"`
	}
	workers[0].mu.Lock()
	rawInit := workers[0].initParams
	workers[0].mu.Unlock()
	if err := json.Unmarshal(rawInit, &initReq); err != nil {
		t.Fatalf("unmarshal initialize params: %v", err)
	}
	if initReq.ProtocolVersion != 1 {
		t.Fatalf("protocolVersion = %d, want 1", initReq.ProtocolVersion)
	}
	if initReq.ClientInfo.Name != "AgyRemote" {
		t.Fatalf("clientInfo.name = %q, want AgyRemote", initReq.ClientInfo.Name)
	}

	// Turn 1: prompt streams text_delta, tool_call, permission_request.
	if err := sup.SendPrompt(ctx, summary.ThreadID, "Run tests", nil); err != nil {
		t.Fatalf("SendPrompt turn 1: %v", err)
	}

	events.WaitFor(t, 3*time.Second, "text_delta", func(ev SessionEvent) bool {
		return ev.ThreadID == summary.ThreadID && ev.Kind == EventTextDelta
	})
	events.WaitFor(t, 3*time.Second, "tool_call", func(ev SessionEvent) bool {
		return ev.ThreadID == summary.ThreadID && ev.Kind == EventToolCall
	})
	permEv := events.WaitFor(t, 3*time.Second, "permission_request", func(ev SessionEvent) bool {
		return ev.ThreadID == summary.ThreadID && ev.Kind == EventPermissionReq
	})

	var permPayload struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(permEv.Payload, &permPayload); err != nil || permPayload.RequestID == "" {
		t.Fatalf("invalid permission_request payload %s: %v", string(permEv.Payload), err)
	}

	if err := sup.RespondPermission(ctx, summary.ThreadID, permPayload.RequestID, PermissionAllowOnce); err != nil {
		t.Fatalf("RespondPermission: %v", err)
	}

	events.WaitFor(t, 3*time.Second, "tool_result", func(ev SessionEvent) bool {
		return ev.ThreadID == summary.ThreadID && ev.Kind == EventToolResult
	})
	events.WaitFor(t, 3*time.Second, "turn_done 1", func(ev SessionEvent) bool {
		return ev.ThreadID == summary.ThreadID && ev.Kind == EventTurnDone
	})

	gotPermResp, _ := permDecisionSeen.Load().(string)
	if !strings.Contains(gotPermResp, "opt-allow-once") {
		t.Fatalf("permission response = %q, want optionId opt-allow-once", gotPermResp)
	}

	// Turn 2: CancelTurn sends session/cancel and resolves turn cleanly.
	if err := sup.SendPrompt(ctx, summary.ThreadID, "Long running task", nil); err != nil {
		t.Fatalf("SendPrompt turn 2: %v", err)
	}
	select {
	case <-cancelTurnStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for turn 2 to start")
	}

	if err := sup.CancelTurn(ctx, summary.ThreadID); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}

	events.WaitFor(t, 3*time.Second, "turn_done cancelled", func(ev SessionEvent) bool {
		return ev.ThreadID == summary.ThreadID && ev.Kind == EventTurnDone && strings.Contains(string(ev.Payload), "cancelled")
	})

	if workers[0].CancelCount() != 1 {
		t.Fatalf("session/cancel count = %d, want 1", workers[0].CancelCount())
	}
}

// -----------------------------------------------------------------------------
// Required Test 2: Quota Error Before Tools -> Auto-Swap + Clean-Summary + 1 Auto-Retry
// -----------------------------------------------------------------------------

func TestQuotaErrorZeroToolsAutoRetriesWithCleanSummaryFallback(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				// Worker #1 on acct1: Turn 1 succeeds to build transcript, Turn 2 hits quota before any tool call.
				var turns atomic.Int32
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-acct1"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					if turns.Add(1) == 1 {
						_ = p.SendNotification("session/update", map[string]any{
							"sessionId": "conv-acct1",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "Reviewed auth.go and found token store."},
							},
						})
						return map[string]any{"stopReason": "end_turn"}, nil
					}
					return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED: quota exceeded for current account"}
				}
				return
			}

			// Worker #2 on acct2: session/load fails cross-account, session/new succeeds, retried prompt succeeds.
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return nil, &RPCError{Code: -32001, Message: "session not found on this account"}
			}
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-acct2-stitched"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-acct2-stitched",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Continuing seamlessly on acct2."},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	origThreadID := sum.ThreadID

	// Turn 1 builds prior transcript context.
	if err := sup.SendPrompt(ctx, origThreadID, "Inspect auth.go", nil); err != nil {
		t.Fatalf("SendPrompt turn 1: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "turn 1 done", func(ev SessionEvent) bool {
		return ev.ThreadID == origThreadID && ev.Kind == EventTurnDone
	})

	// Turn 2 hits quota error before any tool call -> auto-swap -> load fails -> clean-summary -> 1 auto-retry.
	if err := sup.SendPrompt(ctx, origThreadID, "Now write the rate limiter", nil); err != nil {
		t.Fatalf("SendPrompt turn 2: %v", err)
	}

	// Wait for the retried response on acct2 and its turn_done.
	events.WaitFor(t, 5*time.Second, "swapped notice clean-summary", func(ev SessionEvent) bool {
		return ev.ThreadID == origThreadID && ev.Kind == EventSwapNotice &&
			strings.Contains(string(ev.Payload), "clean-summary") &&
			strings.Contains(string(ev.Payload), "acct2@example.com")
	})
	events.WaitFor(t, 5*time.Second, "retried text on acct2", func(ev SessionEvent) bool {
		return ev.ThreadID == origThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Continuing seamlessly on acct2.")
	})
	events.WaitFor(t, 5*time.Second, "turn 2 done after auto-retry", func(ev SessionEvent) bool {
		return ev.ThreadID == origThreadID && ev.Kind == EventTurnDone && ev.SessionID == "conv-acct2-stitched"
	})

	if swapper.NextCalls() != 1 {
		t.Fatalf("swapper.Next() calls = %d, want 1", swapper.NextCalls())
	}

	workers := factory.Workers()
	if len(workers) != 2 {
		t.Fatalf("spawned %d workers, want 2", len(workers))
	}
	if len(workers[1].LoadCalls()) != 1 || workers[1].LoadCalls()[0] != "conv-acct1" {
		t.Fatalf("worker #2 loadCalls = %v, want [conv-acct1]", workers[1].LoadCalls())
	}
	if workers[1].PromptCount() != 1 {
		t.Fatalf("worker #2 prompt count = %d, want exactly 1 auto-retry", workers[1].PromptCount())
	}

	retried := workers[1].Prompts()[0]
	if retried.SessionID != "conv-acct2-stitched" {
		t.Fatalf("retried sessionId = %q, want conv-acct2-stitched", retried.SessionID)
	}
	fullText := promptAllText(retried.Prompt)
	if !strings.Contains(fullText, "Now write the rate limiter") {
		t.Fatalf("retried prompt missing original user text: %q", fullText)
	}
	if !strings.Contains(fullText, "Inspect auth.go") || !strings.Contains(fullText, "Reviewed auth.go") {
		t.Fatalf("retried prompt missing clean-summary context from prior turn: %q", fullText)
	}

	// Verify ThreadID stayed identical while ConversationID and BoundAccount updated.
	updated, ok := sup.GetSession(origThreadID)
	if !ok {
		t.Fatalf("thread %q disappeared after stitch", origThreadID)
	}
	if updated.ThreadID != origThreadID {
		t.Fatalf("ThreadID changed: got %q want %q", updated.ThreadID, origThreadID)
	}
	if updated.ConversationID != "conv-acct2-stitched" {
		t.Fatalf("ConversationID = %q, want conv-acct2-stitched", updated.ConversationID)
	}
	if updated.BoundAccount != "acct2@example.com" {
		t.Fatalf("BoundAccount = %q, want acct2@example.com", updated.BoundAccount)
	}
}

// -----------------------------------------------------------------------------
// Required Test 3: Quota Error After Side-Effect Tool -> Pauses For User Confirm
// -----------------------------------------------------------------------------

func TestQuotaErrorAfterSideEffectToolPausesForUserConfirm(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-tool-1"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-tool-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-bash-1",
							"title":         "Bash: rm -rf build && make",
							"kind":          "execute",
							"status":        "completed",
						},
					})
					return nil, &RPCError{Code: 429, Message: "quota exhausted mid-turn"}
				}
				return
			}

			// Worker #2 on acct2: cross-account load fails, session/new succeeds.
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return nil, &RPCError{Code: -32001, Message: "cross-account load denied"}
			}
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-tool-2"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-tool-2",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Continued after user confirmation."},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := sup.SendPrompt(ctx, sum.ThreadID, "Rebuild project", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	confirmEv := events.WaitFor(t, 5*time.Second, "swap_retry_confirm", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventSwapRetryConfirm
	})
	if !strings.Contains(string(confirmEv.Payload), "acct2@example.com") {
		t.Fatalf("swap_retry_confirm payload missing new account: %s", string(confirmEv.Payload))
	}

	if swapper.NextCalls() != 1 {
		t.Fatalf("swapper.Next() calls = %d, want 1", swapper.NextCalls())
	}

	workers := factory.Workers()
	if len(workers) != 2 {
		t.Fatalf("spawned %d workers, want 2", len(workers))
	}
	// CRITICAL: Worker #2 must NOT have received any prompt before user confirms!
	if workers[1].PromptCount() != 0 {
		t.Fatalf("worker #2 received %d prompts before ConfirmSwapRetry, want 0", workers[1].PromptCount())
	}

	cur, ok := sup.GetSession(sum.ThreadID)
	if !ok || cur.Status != StatusWaitingSwapConfirm {
		t.Fatalf("status = %q, want %q", cur.Status, StatusWaitingSwapConfirm)
	}

	// Confirm continuation -> worker #2 now receives exactly 1 continuation prompt.
	if err := sup.ConfirmSwapRetry(ctx, sum.ThreadID, true); err != nil {
		t.Fatalf("ConfirmSwapRetry: %v", err)
	}

	events.WaitFor(t, 5*time.Second, "continued text after confirm", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Continued after user confirmation.")
	})
	events.WaitFor(t, 5*time.Second, "turn_done after confirm", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone && ev.SessionID == "conv-tool-2"
	})

	if workers[1].PromptCount() != 1 {
		t.Fatalf("worker #2 prompt count = %d, want 1 after confirmation", workers[1].PromptCount())
	}
}

// -----------------------------------------------------------------------------
// Required Test 4: Manual Swap Does Not Kill Other Running Session Mid-Turn
// -----------------------------------------------------------------------------

func TestManualSwapDoesNotKillOtherRunningSessionMidTurn(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	sessionATurnStarted := make(chan struct{})
	releaseSessionATurn := make(chan struct{})

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			switch idx {
			case 0:
				// Worker 0: Session A on acct1 (blocks in turn until released)
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-A"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					close(sessionATurnStarted)
					<-releaseSessionATurn
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-A",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Session A finished on acct1"},
						},
					})
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			case 1:
				// Worker 1: Session B on acct1 (idle)
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-B"}, nil
				}
			case 2:
				// Worker 2: Session B restarted immediately on acct2
				proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{}, nil
				}
			case 3:
				// Worker 3: Session A reloaded on acct2 on its next turn
				proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-A",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Session A next turn on acct2"},
						},
					})
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sessA, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	sessB, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}

	// Put Session A mid-turn; leave Session B idle.
	if err := sup.SendPrompt(ctx, sessA.ThreadID, "Long turn A", nil); err != nil {
		t.Fatalf("SendPrompt A turn 1: %v", err)
	}
	select {
	case <-sessionATurnStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Session A turn to start")
	}

	// Trigger manual swap to acct2 while A is running and B is idle.
	if err := sup.ManualSwapAccount(ctx, "acct2"); err != nil {
		t.Fatalf("ManualSwapAccount: %v", err)
	}

	workers := factory.Workers()
	if len(workers) != 3 {
		t.Fatalf("after ManualSwapAccount spawned %d workers, want 3 (A untouched, B restarted)", len(workers))
	}
	if workers[0].IsClosed() {
		t.Fatalf("Session A worker was killed mid-turn!")
	}
	if !workers[1].IsClosed() {
		t.Fatalf("Session B old worker should be closed after immediate reload")
	}
	if workers[2].account != "acct2" {
		t.Fatalf("Session B new worker account = %q, want acct2", workers[2].account)
	}

	sumB, _ := sup.GetSession(sessB.ThreadID)
	if sumB.BoundAccount != "acct2" {
		t.Fatalf("Session B BoundAccount = %q, want acct2", sumB.BoundAccount)
	}
	sumA, _ := sup.GetSession(sessA.ThreadID)
	if sumA.BoundAccount != "acct1@example.com" {
		t.Fatalf("Session A BoundAccount while still mid-turn = %q, want acct1@example.com", sumA.BoundAccount)
	}

	// Let Session A finish its active turn undisturbed on acct1.
	close(releaseSessionATurn)
	events.WaitFor(t, 3*time.Second, "Session A turn 1 text", func(ev SessionEvent) bool {
		return ev.ThreadID == sessA.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Session A finished on acct1")
	})
	events.WaitFor(t, 3*time.Second, "Session A turn 1 done", func(ev SessionEvent) bool {
		return ev.ThreadID == sessA.ThreadID && ev.Kind == EventTurnDone
	})

	// Now send Session A's next prompt -> Session A reloads onto acct2 before running it.
	if err := sup.SendPrompt(ctx, sessA.ThreadID, "Next turn A", nil); err != nil {
		t.Fatalf("SendPrompt A turn 2: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "Session A turn 2 text on acct2", func(ev SessionEvent) bool {
		return ev.ThreadID == sessA.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Session A next turn on acct2")
	})

	workers = factory.Workers()
	if len(workers) != 4 {
		t.Fatalf("spawned %d workers total, want 4", len(workers))
	}
	if !workers[0].IsClosed() {
		t.Fatalf("Session A old worker should be closed once reloaded on next turn")
	}
	if workers[3].account != "acct2" {
		t.Fatalf("Session A reloaded worker account = %q, want acct2", workers[3].account)
	}
	sumAAfter, _ := sup.GetSession(sessA.ThreadID)
	if sumAAfter.BoundAccount != "acct2" {
		t.Fatalf("Session A BoundAccount after reload = %q, want acct2", sumAAfter.BoundAccount)
	}
}

// -----------------------------------------------------------------------------
// Required Test 5: Ring Buffer Replays Missed Events After EventID
// -----------------------------------------------------------------------------

func TestRingBufferReplaysMissedEventsAfterEventID(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-ring-1"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				// Emit 49 text_delta notifications + 1 turn_done = 50 total events (EventID 1..50).
				for i := 1; i <= 49; i++ {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-ring-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "chunk"},
						},
					})
				}
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Stream 50 events", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	events.WaitCount(t, 3*time.Second, 50)

	replayed := sup.ReplayEvents(sum.ThreadID, 35)
	if len(replayed) != 15 {
		t.Fatalf("ReplayEvents(35) returned %d events, want 15 (36..50)", len(replayed))
	}
	for i, ev := range replayed {
		wantID := uint64(36 + i)
		if ev.EventID != wantID {
			t.Fatalf("replayed[%d].EventID = %d, want %d", i, ev.EventID, wantID)
		}
		if ev.ThreadID != sum.ThreadID {
			t.Fatalf("replayed[%d].ThreadID = %q, want %q", i, ev.ThreadID, sum.ThreadID)
		}
	}
	if replayed[len(replayed)-1].Kind != EventTurnDone {
		t.Fatalf("last replayed event kind = %q, want %q", replayed[len(replayed)-1].Kind, EventTurnDone)
	}

	// Also verify ring buffer caps at 500 events when >500 are emitted.
	rb := newEventRingBuffer(500)
	for i := 1; i <= 620; i++ {
		rb.Append(SessionEvent{ThreadID: "thr-cap", Kind: EventTextDelta})
	}
	all := rb.Replay(0)
	if len(all) != 500 {
		t.Fatalf("ring buffer len = %d, want 500", len(all))
	}
	if all[0].EventID != 121 || all[499].EventID != 620 {
		t.Fatalf("ring buffer range = %d..%d, want 121..620", all[0].EventID, all[499].EventID)
	}
}

// -----------------------------------------------------------------------------
// Additional Tests: Question/Elicitation, Config, Steering, Rename/Delete,
// Circuit-Breaker Safety, Workspace Guards, Live `agy acp` Initialize Smoke
// -----------------------------------------------------------------------------

func TestElicitationConfigOptionsRenameDeleteAndWorkspaceValidation(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	outsideDir := t.TempDir()
	ws, err := workspace.NewService([]string{projDir}, filepath.Join(t.TempDir(), "attach"), 1024)
	if err != nil {
		t.Fatalf("workspace.NewService: %v", err)
	}
	swapper := newFakeSwapper("pro1@example.com")
	events := newEventCollector()

	var questionAns atomic.Value

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{
					"sessionId": "conv-extra-1",
					"configOptions": []map[string]any{
						{"id": "model", "name": "Model", "category": "model", "currentValue": "gemini-2.5-pro"},
						{"id": "thinking_level", "name": "Effort", "category": "thought_level", "currentValue": "medium"},
						{"id": "mode", "name": "Mode", "category": "mode", "currentValue": "auto"},
					},
				}, nil
			}
			proc.onSetConfigOption = func(_ *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
				var p struct {
					ConfigID string `json:"configId"`
					Value    string `json:"value"`
				}
				_ = json.Unmarshal(params, &p)
				return map[string]any{
					"configOptions": []map[string]any{
						{"id": p.ConfigID, "currentValue": p.Value},
					},
				}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				res, _, err := p.SendRequest("q-9", "elicitation/create", map[string]any{
					"sessionId": "conv-extra-1",
					"message":   "Which environment?",
					"requestedSchema": map[string]any{
						"type": "object",
					},
				})
				if err != nil {
					return nil, &RPCError{Code: -32000, Message: err.Error()}
				}
				questionAns.Store(string(res))
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, ws, events.Sink)
	defer sup.Close(ctx)

	// Path outside workspace must be rejected before spawning any worker.
	if _, err := sup.CreateSession(ctx, outsideDir, "", "", ""); !errors.Is(err, workspace.ErrPathOutsideWorkspace) {
		t.Fatalf("CreateSession outside workspace err = %v, want ErrPathOutsideWorkspace", err)
	}
	if len(factory.Workers()) != 0 {
		t.Fatalf("worker spawned for rejected workspace path")
	}

	sum, err := sup.CreateSession(ctx, projDir, "gemini-2.5-pro", "high", "plan")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Attachment exceeding workspace cap must fail immediately.
	oversized := make([]byte, 2048)
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Check image", []PromptAttachment{{
		Kind:     "image",
		Name:     "big.png",
		MimeType: "image/png",
		Data:     oversized,
	}}); !errors.Is(err, workspace.ErrAttachmentTooLarge) {
		t.Fatalf("oversized attachment err = %v, want ErrAttachmentTooLarge", err)
	}

	// SetConfigOption updates tracked model/effort/mode.
	if err := sup.SetConfigOption(ctx, sum.ThreadID, "effort", "max"); err != nil {
		t.Fatalf("SetConfigOption: %v", err)
	}
	gotSum, _ := sup.GetSession(sum.ThreadID)
	if gotSum.Effort != "max" {
		t.Fatalf("Effort = %q, want max", gotSum.Effort)
	}

	// Question / elicitation roundtrip.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Deploy", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	qEv := events.WaitFor(t, 3*time.Second, "question_request", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventQuestionReq
	})
	var qp struct {
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(qEv.Payload, &qp)
	if err := sup.RespondQuestion(ctx, sum.ThreadID, qp.RequestID, json.RawMessage(`{"env":"staging"}`)); err != nil {
		t.Fatalf("RespondQuestion: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "turn_done after question", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone
	})
	if ans, _ := questionAns.Load().(string); !strings.Contains(ans, "staging") {
		t.Fatalf("elicitation answer = %q, want staging", ans)
	}

	// RenameSession and DeleteSession.
	renamed, err := sup.RenameSession(sum.ThreadID, "Staging Deploy")
	if err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	if renamed.Title != "Staging Deploy" {
		t.Fatalf("Title = %q, want Staging Deploy", renamed.Title)
	}
	events.WaitFor(t, 3*time.Second, "title_updated", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTitleUpdated
	})

	if err := sup.DeleteSession(ctx, sum.ThreadID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, ok := sup.GetSession(sum.ThreadID); ok {
		t.Fatalf("thread still tracked after DeleteSession")
	}
	workers := factory.Workers()
	if !workers[0].IsClosed() {
		t.Fatalf("worker still open after DeleteSession")
	}
}

func TestQuotaErrorRespectsOpenCircuitBreakerWithoutSwapping(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	swapper.autoSwap.CircuitOpen = true
	swapper.autoSwap.CircuitReason = "max_swaps_per_hour reached"
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-cb-1"}, nil
			}
			proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED"}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Hello", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	errEv := events.WaitFor(t, 3*time.Second, "turn_error on circuit open", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnError
	})
	if !strings.Contains(string(errEv.Payload), "max_swaps_per_hour") {
		t.Fatalf("turn_error payload = %s, want circuit reason", string(errEv.Payload))
	}
	if swapper.NextCalls() != 0 {
		t.Fatalf("swapper.Next() called %d times when circuit open, want 0", swapper.NextCalls())
	}
}

func TestMidTurnSteeringQueuesOrDeliversPromptWhileRunning(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	turn1Started := make(chan struct{})
	releaseTurn1 := make(chan struct{})
	var steerSeen atomic.Bool

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-steer-1"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
				var pp recordedPrompt
				_ = json.Unmarshal(params, &pp)
				txt := promptAllText(pp.Prompt)
				if strings.Contains(txt, "Initial task") {
					close(turn1Started)
					<-releaseTurn1
					return map[string]any{"stopReason": "end_turn"}, nil
				}
				if strings.Contains(txt, "Focus only on crypto") {
					steerSeen.Store(true)
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-steer-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Steered to crypto."},
						},
					})
				}
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Initial task", nil); err != nil {
		t.Fatalf("SendPrompt initial: %v", err)
	}
	<-turn1Started

	// Send steering prompt while initial turn is still running.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Focus only on crypto", nil); err != nil {
		t.Fatalf("SendPrompt steer: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "steered text_delta", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Steered to crypto.")
	})
	close(releaseTurn1)
	events.WaitFor(t, 3*time.Second, "turn_done after steering", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone
	})
	if !steerSeen.Load() {
		t.Fatalf("steering prompt was not delivered")
	}
}

func TestProcessWorkerFactoryLiveInitialize(t *testing.T) {
	bin := resolveAgyBinaryPath("")
	if _, err := exec.LookPath(bin); err != nil {
		if _, statErr := os.Stat(bin); statErr != nil {
			t.Skipf("agy binary not installed (%s): skipping live smoke test", bin)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	factory := NewProcessWorkerFactory(bin)
	proc, err := factory.Spawn(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Spawn live agy acp: %v", err)
	}

	worker := newWorker(proc, nil, nil, nil)
	defer worker.Close()

	initRes, err := worker.Initialize(ctx)
	if err != nil {
		t.Fatalf("live agy acp initialize: %v", err)
	}
	if initRes.ProtocolVersion != 1 {
		t.Fatalf("live protocolVersion = %d, want 1", initRes.ProtocolVersion)
	}
	if initRes.AgentInfo.Name == "" {
		t.Fatalf("live agentInfo.name is empty")
	}
	if !initRes.AgentCapabilities.SupportsLoad() {
		t.Fatalf("expected live agy acp to advertise loadSession capability")
	}
}

func TestListSessionsColdBootAndResumeSession(t *testing.T) {
	ctx := context.Background()
	allowedRoot := t.TempDir()
	validProj := filepath.Join(allowedRoot, "demo-app")
	if err := os.MkdirAll(validProj, 0o755); err != nil {
		t.Fatalf("mkdir validProj: %v", err)
	}
	outsideProj := t.TempDir()

	ws, err := workspace.NewService([]string{allowedRoot}, filepath.Join(t.TempDir(), "attach"), 0)
	if err != nil {
		t.Fatalf("workspace.NewService: %v", err)
	}
	swapper := newFakeSwapper("pro1@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionList = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{
					"sessions": []map[string]any{
						{"sessionId": "hist-valid", "cwd": validProj, "title": "Auth Refactor", "updatedAt": "2026-12-08T18:00:00Z"},
						{"sessionId": "hist-outside", "cwd": outsideProj, "title": "Secret Outside", "updatedAt": "2026-12-08T19:00:00Z"},
					},
				}, nil
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
				var lp struct {
					SessionID string `json:"sessionId"`
				}
				_ = json.Unmarshal(params, &lp)
				if lp.SessionID != "hist-valid" {
					return nil, &RPCError{Code: -32001, Message: "not found"}
				}
				return map[string]any{}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-valid",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Resumed successfully."},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, ws, events.Sink)
	defer sup.Close(ctx)

	listed, err := sup.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 1 || listed[0].ConversationID != "hist-valid" {
		t.Fatalf("ListSessions = %+v, want only hist-valid (outside path filtered)", listed)
	}

	resumed, err := sup.ResumeSession(ctx, "hist-valid", validProj)
	if err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}
	if resumed.ConversationID != "hist-valid" {
		t.Fatalf("resumed ConversationID = %q, want hist-valid", resumed.ConversationID)
	}

	if err := sup.SendPrompt(ctx, resumed.ThreadID, "Continue work", nil); err != nil {
		t.Fatalf("SendPrompt after resume: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "resumed text", func(ev SessionEvent) bool {
		return ev.ThreadID == resumed.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Resumed successfully.")
	})
}

func TestMidTurnSteeringQueuedWhenServerReportsBusy(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	turn1Started := make(chan struct{})
	releaseTurn1 := make(chan struct{})
	busyRejected := make(chan struct{}, 1)
	var busyActive atomic.Bool
	var steerExecuted atomic.Bool

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-busy-1"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
				var pp recordedPrompt
				_ = json.Unmarshal(params, &pp)
				txt := promptAllText(pp.Prompt)
				if !busyActive.CompareAndSwap(false, true) {
					select {
					case busyRejected <- struct{}{}:
					default:
					}
					return nil, &RPCError{Code: -32002, Message: "session is busy: turn in progress"}
				}
				defer busyActive.Store(false)

				if strings.Contains(txt, "First task") {
					close(turn1Started)
					<-releaseTurn1
					return map[string]any{"stopReason": "end_turn"}, nil
				}
				if strings.Contains(txt, "Queued steer") {
					steerExecuted.Store(true)
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-busy-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Ran queued steer."},
						},
					})
				}
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "First task", nil); err != nil {
		t.Fatalf("SendPrompt 1: %v", err)
	}
	<-turn1Started

	if err := sup.SendPrompt(ctx, sum.ThreadID, "Queued steer", nil); err != nil {
		t.Fatalf("SendPrompt steer: %v", err)
	}
	select {
	case <-busyRejected:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for server busy rejection")
	}
	close(releaseTurn1)

	events.WaitFor(t, 3*time.Second, "queued steer text", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Ran queued steer.")
	})
	events.WaitFor(t, 3*time.Second, "turn_done after queued steer", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone
	})
	if !steerExecuted.Load() {
		t.Fatalf("queued steer prompt was never executed")
	}
}

func TestConfirmSwapRetryDeclineReturnsToIdleWithoutRetrying(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-dec-1"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-dec-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-edit",
							"title":         "Edit main.go",
							"kind":          "edit",
						},
					})
					return nil, &RPCError{Code: 429, Message: "rate limit exceeded"}
				}
				return
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Edit file", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "swap_retry_confirm", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventSwapRetryConfirm
	})

	// Declining should return to idle without sending any prompt to worker #2.
	if err := sup.ConfirmSwapRetry(ctx, sum.ThreadID, false); err != nil {
		t.Fatalf("ConfirmSwapRetry(false): %v", err)
	}
	events.WaitFor(t, 3*time.Second, "declined turn_done", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone &&
			strings.Contains(string(ev.Payload), "swap_retry_declined")
	})

	cur, _ := sup.GetSession(sum.ThreadID)
	if cur.Status != StatusIdle {
		t.Fatalf("status after decline = %q, want %q", cur.Status, StatusIdle)
	}
	if factory.Workers()[1].PromptCount() != 0 {
		t.Fatalf("worker #2 received prompts despite decline")
	}
}

func TestEventTranslationDiffThoughtSlashCommandsAndQuotaClassifier(t *testing.T) {
	// Quota classifier positive and negative boundary checks.
	if !IsQuotaError(&RPCError{Code: 429, Message: "too many requests"}) {
		t.Fatalf("expected 429 RPCError to match IsQuotaError")
	}
	if !IsQuotaError(errors.New("upstream returned RESOURCE_EXHAUSTED")) {
		t.Fatalf("expected RESOURCE_EXHAUSTED to match IsQuotaError")
	}
	if !IsQuotaError(errors.New("HTTP 429")) {
		t.Fatalf("expected HTTP 429 to match IsQuotaError")
	}
	if IsQuotaError(errors.New("dial tcp 127.0.0.1:44290: connection refused")) {
		t.Fatalf("port 44290 must NOT false-positive as HTTP 429 quota error")
	}
	if IsQuotaError(context.Canceled) || IsQuotaError(ErrWorkerClosed) {
		t.Fatalf("cancellation/worker-closed must NOT match IsQuotaError")
	}

	ctx := context.Background()
	projDir := t.TempDir()
	events := newEventCollector()

	factory := &fakeFactory{
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-events-1"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-events-1",
					"update": map[string]any{
						"sessionUpdate": "agent_thought_chunk",
						"content":       map[string]any{"type": "text", "text": "Thinking through options"},
					},
				})
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-events-1",
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "tc-diff-1",
						"title":         "Edit auth.go",
						"kind":          "edit",
						"content": []map[string]any{
							{"type": "diff", "path": "auth.go", "oldText": "a", "newText": "b"},
						},
					},
				})
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-events-1",
					"update": map[string]any{
						"sessionUpdate":     "available_commands_update",
						"availableCommands": []map[string]any{{"name": "/compact", "description": "Compact context"}},
					},
				})
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-events-1",
					"update": map[string]any{
						"sessionUpdate": "session_info_update",
						"title":         "Auth Patch",
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, nil, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Patch auth.go", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	events.WaitFor(t, 3*time.Second, "thought_delta", func(ev SessionEvent) bool {
		return ev.Kind == EventThoughtDelta && strings.Contains(string(ev.Payload), "Thinking through options")
	})
	events.WaitFor(t, 3*time.Second, "diff_inline", func(ev SessionEvent) bool {
		return ev.Kind == EventDiffInline && strings.Contains(string(ev.Payload), "auth.go")
	})
	events.WaitFor(t, 3*time.Second, "slash_commands", func(ev SessionEvent) bool {
		return ev.Kind == EventSlashCommands && strings.Contains(string(ev.Payload), "/compact")
	})
	events.WaitFor(t, 3*time.Second, "title_updated", func(ev SessionEvent) bool {
		return ev.Kind == EventTitleUpdated && strings.Contains(string(ev.Payload), "Auth Patch")
	})
	events.WaitFor(t, 3*time.Second, "turn_done", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone
	})
}

func TestUnexpectedWorkerCrashRespawnsCleanlyOnNextPrompt(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	events := newEventCollector()

	factory := &fakeFactory{
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-crash-1"}, nil
				}
				return
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-crash-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Recovered from crash."},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, nil, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Simulate unexpected subprocess death while idle and wait until worker observes EOF.
	tStateCrash, _ := sup.getThread(sum.ThreadID)
	tStateCrash.mu.Lock()
	crashDone := tStateCrash.worker.doneCh
	tStateCrash.mu.Unlock()
	_ = factory.Workers()[0].Close()
	<-crashDone

	// Next prompt should transparently respawn worker #2 and succeed.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Still there?", nil); err != nil {
		t.Fatalf("SendPrompt after crash: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "recovered text", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Recovered from crash.")
	})
	if len(factory.Workers()) != 2 {
		t.Fatalf("spawned %d workers, want 2", len(factory.Workers()))
	}
}

// -----------------------------------------------------------------------------
// Review Hardening Tests (Covering Findings #1 through #9)
// -----------------------------------------------------------------------------

// TestHelperProcessQuickExit acts as a real OS subprocess spawned by
// TestProcessWorkerFinalErrorBeforeImmediateExit: it responds to initialize,
// writes a final JSON-RPC 429 quota error on session/prompt, and exits immediately.
func TestHelperProcessQuickExit(t *testing.T) {
	if os.Getenv("GO_WANT_ACP_HELPER") != "1" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if jErr := json.Unmarshal(line, &req); jErr == nil {
				switch req.Method {
				case "initialize":
					_, _ = io.WriteString(os.Stdout, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{"protocolVersion":1,"agentInfo":{"name":"Helper","version":"1.0"},"agentCapabilities":{"loadSession":true}}}`+"\n")
				case "session/prompt":
					_, _ = io.WriteString(os.Stdout, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"error":{"code":429,"message":"RESOURCE_EXHAUSTED: final error before immediate exit"}}`+"\n")
					os.Exit(1)
				}
			}
		}
		if err != nil {
			os.Exit(0)
		}
	}
}

func TestProcessWorkerFinalErrorBeforeImmediateExit(t *testing.T) {
	ctx := context.Background()
	factory := &ProcessWorkerFactory{
		BinPath: os.Args[0],
		Args:    []string{"-test.run=^TestHelperProcessQuickExit$"},
		Env:     []string{"GO_WANT_ACP_HELPER=1"},
	}

	for iter := 0; iter < 20; iter++ {
		proc, err := factory.Spawn(ctx, t.TempDir())
		if err != nil {
			t.Fatalf("iter %d: Spawn: %v", iter, err)
		}
		w := newWorker(proc, nil, nil, nil)

		if _, err := w.Initialize(ctx); err != nil {
			_ = w.Close()
			t.Fatalf("iter %d: Initialize: %v", iter, err)
		}
		_, err = w.SessionPrompt(ctx, "conv-quick-exit", []ContentBlock{{Type: "text", Text: "trigger"}})
		_ = w.Close()

		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("iter %d: got err %v (%T), want *RPCError 429 (must not drop final error into ErrWorkerClosed)", iter, err, err)
		}
		if rpcErr.Code != 429 || !IsQuotaError(err) {
			t.Fatalf("iter %d: got rpcErr=%v, want code 429 quota error", iter, rpcErr)
		}
	}
}

func TestWorkerCallPrefersBufferedResponseOverClose(t *testing.T) {
	ctx := context.Background()
	for iter := 0; iter < 50; iter++ {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		proc := &pipeOnlyProcess{stdin: inW, stdout: outR, stdinR: inR, stdoutW: outW}

		go func() {
			r := bufio.NewReader(inR)
			_, _ = r.ReadBytes('\n')
			_, _ = io.WriteString(outW, `{"jsonrpc":"2.0","id":1,"error":{"code":429,"message":"quota exhausted"}}`+"\n")
			_ = outW.Close()
			_ = inR.Close()
		}()

		w := newWorker(proc, nil, nil, nil)
		err := w.Call(ctx, "session/prompt", map[string]any{}, nil)
		_ = w.Close()

		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != 429 {
			t.Fatalf("iter %d: err = %v, want *RPCError 429", iter, err)
		}
	}
}

type pipeOnlyProcess struct {
	stdin   *io.PipeWriter
	stdout  *io.PipeReader
	stdinR  *io.PipeReader
	stdoutW *io.PipeWriter
	once    sync.Once
}

func (p *pipeOnlyProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *pipeOnlyProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *pipeOnlyProcess) Close() error {
	p.once.Do(func() {
		_ = p.stdin.Close()
		_ = p.stdinR.Close()
		_ = p.stdoutW.Close()
		_ = p.stdout.Close()
	})
	return nil
}

func TestSendPromptAndCloseConcurrentNoWaitGroupRace(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()

	for iter := 0; iter < 40; iter++ {
		swapper := newFakeSwapper("acct1@example.com")
		factory := &fakeFactory{
			swapper: swapper,
			setup: func(_ int, proc *fakeACPProcess) {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-wg"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					select {
					case <-p.doneCh:
						return nil, &RPCError{Code: -32000, Message: "closed"}
					case <-time.After(2 * time.Millisecond):
						return map[string]any{"stopReason": "end_turn"}, nil
					}
				}
			},
		}

		sup := NewSupervisor(factory, swapper, nil, nil)
		sum, err := sup.CreateSession(ctx, projDir, "", "", "")
		if err != nil {
			t.Fatalf("iter %d: CreateSession: %v", iter, err)
		}

		var wg sync.WaitGroup
		start := make(chan struct{})
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err := sup.SendPrompt(ctx, sum.ThreadID, "race test", nil)
				if err != nil && !errors.Is(err, ErrSupervisorClosed) && !errors.Is(err, ErrSessionNotFound) {
					t.Errorf("unexpected SendPrompt err: %v", err)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_ = sup.Close(ctx)
		}()

		close(start)
		wg.Wait()
	}
}

func TestSessionLoadHistoryReplayDuringReloadDoesNotCorruptState(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct3@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			switch idx {
			case 0:
				// Worker 0 on acct1: Turn 1 runs a tool_call and succeeds.
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-replay-1"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-replay-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-hist-1",
							"title":         "Bash: make build",
							"kind":          "execute",
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-replay-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Build succeeded."},
						},
					})
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			case 1:
				// Worker 1 on acct2: session/load replays prior history including tool_call,
				// then Turn 2 hits quota BEFORE any new tool call.
				proc.onSessionLoad = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-replay-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-hist-1",
							"title":         "Bash: make build",
							"kind":          "execute",
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-replay-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Build succeeded."},
						},
					})
					return map[string]any{}, nil
				}
				proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED"}
				}
			case 2:
				// Worker 2 on acct3: cross-account load fails, session/new succeeds, auto-retry succeeds.
				proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return nil, &RPCError{Code: -32001, Message: "not found on acct3"}
				}
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-replay-3"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-replay-3",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Auto-retried on acct3."},
						},
					})
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Turn 1: emits 1 tool_call + 1 text_delta + 1 turn_done.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Build app", nil); err != nil {
		t.Fatalf("SendPrompt 1: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "turn 1 done", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone
	})

	// Manual swap reloads idle worker via session/load which replays history.
	if err := sup.ManualSwapAccount(ctx, "acct2@example.com"); err != nil {
		t.Fatalf("ManualSwapAccount: %v", err)
	}

	// Verify NO duplicate tool_call or text_delta leaked from session/load replay.
	replayed := sup.ReplayEvents(sum.ThreadID, 0)
	toolCount, textCount := 0, 0
	for _, ev := range replayed {
		if ev.Kind == EventToolCall {
			toolCount++
		}
		if ev.Kind == EventTextDelta && strings.Contains(string(ev.Payload), "Build succeeded.") {
			textCount++
		}
	}
	if toolCount != 1 || textCount != 1 {
		t.Fatalf("after reload history replay got toolCount=%d textCount=%d, want 1 and 1", toolCount, textCount)
	}

	// Turn 2 hits quota with ZERO new tools -> MUST auto-retry on acct3 (not pause for swap_retry_confirm!).
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Summarize build", nil); err != nil {
		t.Fatalf("SendPrompt 2: %v", err)
	}
	events.WaitFor(t, 5*time.Second, "auto-retried text on acct3", func(ev SessionEvent) bool {
		return ev.Kind == EventTextDelta && strings.Contains(string(ev.Payload), "Auto-retried on acct3.")
	})
	events.WaitFor(t, 5*time.Second, "turn 2 done on acct3", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone && ev.SessionID == "conv-replay-3"
	})

	for _, ev := range sup.ReplayEvents(sum.ThreadID, 0) {
		if ev.Kind == EventSwapRetryConfirm {
			t.Fatalf("unexpected swap_retry_confirm: replayed history polluted hadSideEffectTools")
		}
	}

	// Verify stale worker notifications and permission requests are rejected cleanly
	// without mutating thread state or emitting events.
	staleProc := newFakeACPProcess(99, projDir, "stale@example.com")
	defer staleProc.Close()
	tState, _ := sup.getThread(sum.ThreadID)
	var staleW *worker
	staleW = newWorker(
		staleProc,
		func(method string, params json.RawMessage) {
			sup.handleWorkerNotification(tState, staleW, method, params)
		},
		func(id json.RawMessage, method string, params json.RawMessage) {
			sup.handleWorkerRequest(tState, staleW, id, method, params)
		},
		nil,
	)
	defer staleW.Close()

	beforeStale := len(sup.ReplayEvents(sum.ThreadID, 0))
	_ = staleProc.SendNotification("session/update", map[string]any{
		"sessionId": "conv-replay-3",
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "tc-stale",
			"title":         "Bash: stale",
		},
	})
	staleResp, staleRPCErr, staleErr := staleProc.SendRequest(999, "session/request_permission", map[string]any{
		"sessionId": "conv-replay-3",
		"toolCall":  map[string]any{"toolCallId": "tc-stale", "title": "Bash: stale"},
	})
	if staleErr != nil || staleRPCErr != nil {
		t.Fatalf("stale permission request err=%v rpcErr=%v", staleErr, staleRPCErr)
	}
	if !strings.Contains(string(staleResp), "cancelled") {
		t.Fatalf("stale permission response = %s, want cancelled", string(staleResp))
	}
	if got := len(sup.ReplayEvents(sum.ThreadID, 0)); got != beforeStale {
		t.Fatalf("stale worker mutated ring buffer: got %d events, want %d", got, beforeStale)
	}
	tState.mu.Lock()
	stalePolluted := tState.hadSideEffectTools
	tState.mu.Unlock()
	if stalePolluted {
		t.Fatalf("stale worker polluted hadSideEffectTools")
	}

	if err := sup.DeleteSession(ctx, sum.ThreadID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
}

func TestSteerDuringReloadIsQueuedAndCarriesOwnAttachments(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	ws, err := workspace.NewService([]string{projDir}, filepath.Join(t.TempDir(), "attach"), 0)
	if err != nil {
		t.Fatalf("workspace.NewService: %v", err)
	}
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	turn1Started := make(chan struct{})
	releaseTurn1 := make(chan struct{})
	reloadInProgress := make(chan struct{})
	releaseReload := make(chan struct{})

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			switch idx {
			case 0:
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-steer-reload"}, nil
				}
				proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					close(turn1Started)
					<-releaseTurn1
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			case 1:
				// Reload worker pauses inside session/load while t.worker == nil.
				proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					close(reloadInProgress)
					<-releaseReload
					return map[string]any{}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
					var pp recordedPrompt
					_ = json.Unmarshal(params, &pp)
					txt := promptAllText(pp.Prompt)
					if strings.Contains(txt, "Steer with file") {
						hasResource := false
						for _, blk := range pp.Prompt {
							if blk.Type == "resource" && blk.Resource != nil && strings.Contains(blk.Resource.Text, "steer-payload") {
								hasResource = true
							}
						}
						if !hasResource {
							return nil, &RPCError{Code: -32000, Message: "missing steer attachment"}
						}
						_ = p.SendNotification("session/update", map[string]any{
							"sessionId": "conv-steer-reload",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "Steer with attachment succeeded."},
							},
						})
					}
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, ws, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Start turn 1 and defer a swap onto acct2.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Turn 1", nil); err != nil {
		t.Fatalf("SendPrompt 1: %v", err)
	}
	<-turn1Started
	if err := sup.ManualSwapAccount(ctx, "acct2@example.com"); err != nil {
		t.Fatalf("ManualSwapAccount: %v", err)
	}
	close(releaseTurn1)
	events.WaitFor(t, 3*time.Second, "turn 1 done", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone
	})

	// Turn 2 triggers deferred reload onto acct2; pause mid-reload so t.worker == nil.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Turn 2 after swap", nil); err != nil {
		t.Fatalf("SendPrompt 2: %v", err)
	}
	<-reloadInProgress

	// Send mid-turn steering prompt WITH attachment while worker is nil during reload!
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Steer with file", []PromptAttachment{{
		Kind:     "file",
		Name:     "steer.txt",
		MimeType: "text/plain",
		Data:     []byte("steer-payload"),
	}}); err != nil {
		t.Fatalf("SendPrompt steer during reload: %v", err)
	}

	close(releaseReload)

	events.WaitFor(t, 3*time.Second, "steer with attachment response", func(ev SessionEvent) bool {
		return ev.Kind == EventTextDelta && strings.Contains(string(ev.Payload), "Steer with attachment succeeded.")
	})
	events.WaitFor(t, 3*time.Second, "final turn_done", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone && ev.EventID > 2
	})
}

func TestPendingSteersClearedOnTurnErrorAndSwapConfirm(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	turn1Started := make(chan struct{})
	releaseTurn1 := make(chan struct{})
	busyRejected := make(chan struct{}, 1)
	var busyActive atomic.Bool
	var leakedSteer atomic.Bool

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-clear-steer"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
					if !busyActive.CompareAndSwap(false, true) {
						select {
						case busyRejected <- struct{}{}:
						default:
						}
						return nil, &RPCError{Code: -32002, Message: "session is busy"}
					}
					defer busyActive.Store(false)
					close(turn1Started)
					<-releaseTurn1
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-clear-steer",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-1",
							"title":         "Edit file",
							"kind":          "edit",
						},
					})
					return nil, &RPCError{Code: 429, Message: "quota exhausted"}
				}
				return
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{}, nil
			}
			proc.onSessionPrompt = func(_ *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
				var pp recordedPrompt
				_ = json.Unmarshal(params, &pp)
				if strings.Contains(promptAllText(pp.Prompt), "Stale steer") {
					leakedSteer.Store(true)
				}
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Edit something", nil); err != nil {
		t.Fatalf("SendPrompt 1: %v", err)
	}
	<-turn1Started

	// Queue a steer while busy.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Stale steer", nil); err != nil {
		t.Fatalf("SendPrompt steer: %v", err)
	}
	<-busyRejected
	close(releaseTurn1)

	events.WaitFor(t, 3*time.Second, "swap_retry_confirm", func(ev SessionEvent) bool {
		return ev.Kind == EventSwapRetryConfirm
	})
	if err := sup.ConfirmSwapRetry(ctx, sum.ThreadID, false); err != nil {
		t.Fatalf("ConfirmSwapRetry(false): %v", err)
	}
	events.WaitFor(t, 3*time.Second, "declined turn_done", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone && strings.Contains(string(ev.Payload), "swap_retry_declined")
	})

	// Next unrelated turn must NOT execute the discarded stale steer.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Fresh unrelated prompt", nil); err != nil {
		t.Fatalf("SendPrompt fresh: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "fresh turn_done", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone && strings.Contains(string(ev.Payload), "end_turn")
	})
	if leakedSteer.Load() {
		t.Fatalf("stale queued steer leaked into a later unrelated turn")
	}
}

func TestResumeSessionConcurrentDeduplicatesAndPreservesRingBufferOnDeadWorker(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	loadEntered := make(chan struct{}, 1)
	releaseLoad := make(chan struct{})

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				if idx == 0 {
					select {
					case loadEntered <- struct{}{}:
					default:
					}
					<-releaseLoad
				}
				return map[string]any{}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-dedup",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Preserved history event."},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	// Fire 6 concurrent ResumeSession calls for the same conversationID.
	const callers = 6
	results := make([]SessionSummary, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = sup.ResumeSession(ctx, "hist-dedup", projDir)
		}(i)
	}

	<-loadEntered
	close(releaseLoad)
	wg.Wait()

	if len(factory.Workers()) != 1 {
		t.Fatalf("concurrent ResumeSession spawned %d workers, want exactly 1", len(factory.Workers()))
	}
	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d ResumeSession err: %v", i, errs[i])
		}
		if results[i].ThreadID != results[0].ThreadID {
			t.Fatalf("caller %d ThreadID = %q, want %q", i, results[i].ThreadID, results[0].ThreadID)
		}
	}

	// Emit events into the thread's ring buffer, kill worker #1, then re-resume.
	if err := sup.SendPrompt(ctx, results[0].ThreadID, "Populate ring buffer", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "turn_done before crash", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone
	})
	beforeCount := len(sup.ReplayEvents(results[0].ThreadID, 0))
	if beforeCount < 2 {
		t.Fatalf("expected >= 2 events in ring buffer before crash, got %d", beforeCount)
	}

	// Kill worker #1 to simulate unexpected death, wait until worker observes EOF, then call ResumeSession again.
	tStateDedup, _ := sup.getThread(results[0].ThreadID)
	tStateDedup.mu.Lock()
	dedupDone := tStateDedup.worker.doneCh
	tStateDedup.mu.Unlock()
	_ = factory.Workers()[0].Close()
	<-dedupDone

	reResumed, err := sup.ResumeSession(ctx, "hist-dedup", projDir)
	if err != nil {
		t.Fatalf("re-ResumeSession after crash: %v", err)
	}
	if reResumed.ThreadID != results[0].ThreadID {
		t.Fatalf("re-resumed ThreadID = %q, want %q", reResumed.ThreadID, results[0].ThreadID)
	}
	if len(factory.Workers()) != 2 {
		t.Fatalf("expected 2 total workers after dead-worker re-resume, got %d", len(factory.Workers()))
	}
	afterEvents := sup.ReplayEvents(results[0].ThreadID, 0)
	if len(afterEvents) != beforeCount {
		t.Fatalf("ring buffer events after dead-worker re-resume = %d, want preserved %d", len(afterEvents), beforeCount)
	}
}

func TestRecoverFromQuotaErrorSnapshotFailureDoesNotCallNext(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-snap-fail"}, nil
			}
			proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED"}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Inject GetSnapshot failure before triggering quota error.
	swapper.mu.Lock()
	swapper.snapshotErr = errors.New("agy-swap status unreadable")
	swapper.mu.Unlock()

	if err := sup.SendPrompt(ctx, sum.ThreadID, "Trigger quota", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	errEv := events.WaitFor(t, 3*time.Second, "turn_error on snapshot failure", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnError
	})
	if !strings.Contains(string(errEv.Payload), "agy-swap status unreadable") {
		t.Fatalf("turn_error = %s, want snapshot error detail", string(errEv.Payload))
	}
	if swapper.NextCalls() != 0 {
		t.Fatalf("swapper.Next() called %d times when GetSnapshot failed, want 0", swapper.NextCalls())
	}
}

func TestRecoverFromQuotaErrorReusesAlreadySwappedAccountEvenIfCircuitOpen(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-reuse-1"}, nil
				}
				proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED"}
				}
				return
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "conv-reuse-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Reused acct2 cleanly."},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Simulate another process/thread having already switched to acct2 AND tripped circuit breaker afterwards.
	swapper.mu.Lock()
	swapper.activeEmail = "acct2@example.com"
	swapper.autoSwap.CircuitOpen = true
	swapper.autoSwap.CircuitReason = "dwell active"
	swapper.mu.Unlock()

	if err := sup.SendPrompt(ctx, sum.ThreadID, "Retry on already active acct2", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "reused acct2 text", func(ev SessionEvent) bool {
		return ev.Kind == EventTextDelta && strings.Contains(string(ev.Payload), "Reused acct2 cleanly.")
	})
	if swapper.NextCalls() != 0 {
		t.Fatalf("swapper.Next() called %d times, want 0 when already on acct2", swapper.NextCalls())
	}
	got, _ := sup.GetSession(sum.ThreadID)
	if got.BoundAccount != "acct2@example.com" {
		t.Fatalf("BoundAccount = %q, want acct2@example.com", got.BoundAccount)
	}
}

func TestRecoverFromQuotaErrorRespectsCancelDuringSwap(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	inNext := make(chan struct{})
	releaseNext := make(chan struct{})
	swapper.onNext = func() {
		close(inNext)
		<-releaseNext
	}

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-cancel-swap"}, nil
				}
				proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return nil, &RPCError{Code: 429, Message: "quota exhausted"}
				}
				return
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Cancel me during swap", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	// Cancel turn while swapper.Next() is in progress.
	<-inNext
	if err := sup.CancelTurn(ctx, sum.ThreadID); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	close(releaseNext)

	events.WaitFor(t, 3*time.Second, "cancelled turn_done", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone && strings.Contains(string(ev.Payload), "cancelled")
	})

	// Must NOT auto-retry or spawn a retry prompt after CancelTurn.
	for _, w := range factory.Workers()[1:] {
		if w.PromptCount() != 0 {
			t.Fatalf("cancelled turn auto-retried on new worker")
		}
	}
	cur, _ := sup.GetSession(sum.ThreadID)
	if cur.Status != StatusIdle {
		t.Fatalf("status = %q, want idle", cur.Status)
	}
}

func TestRecoverFromQuotaErrorReloadsIdleSiblingAndLeavesRunningSibling(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	runningStarted := make(chan struct{})
	releaseRunning := make(chan struct{})

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			switch idx {
			case 0:
				// Session A: hits quota on Turn 1.
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-sib-A"}, nil
				}
				proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED"}
				}
			case 1:
				// Session B: running mid-turn on acct1.
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-sib-B"}, nil
				}
				proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					close(runningStarted)
					<-releaseRunning
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			case 2:
				// Session C: idle on acct1.
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-sib-C"}, nil
				}
			default:
				// Reloaded workers on acct2.
				proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "conv-sib-A",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "A recovered on acct2"},
						},
					})
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sessA, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	sessB, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	sessC, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession C: %v", err)
	}

	// Put Session B mid-turn, keep Session C idle.
	if err := sup.SendPrompt(ctx, sessB.ThreadID, "Long B", nil); err != nil {
		t.Fatalf("SendPrompt B: %v", err)
	}
	<-runningStarted

	// Trigger quota error on Session A.
	if err := sup.SendPrompt(ctx, sessA.ThreadID, "Trigger A quota", nil); err != nil {
		t.Fatalf("SendPrompt A: %v", err)
	}

	events.WaitFor(t, 5*time.Second, "A recovered on acct2", func(ev SessionEvent) bool {
		return ev.ThreadID == sessA.ThreadID && ev.Kind == EventTurnDone
	})
	events.WaitFor(t, 5*time.Second, "idle sibling C reloaded immediately", func(ev SessionEvent) bool {
		return ev.ThreadID == sessC.ThreadID && ev.Kind == EventSwapNotice &&
			strings.Contains(string(ev.Payload), `"status":"swapped"`)
	})

	// Running sibling B must NOT have been killed mid-turn; idle sibling C MUST already be on acct2!
	workers := factory.Workers()
	if workers[1].IsClosed() {
		t.Fatalf("running sibling B worker was killed during A's quota swap!")
	}
	if !workers[2].IsClosed() {
		t.Fatalf("idle sibling C old worker was not immediately reloaded during auto-swap")
	}
	sumC, _ := sup.GetSession(sessC.ThreadID)
	if sumC.BoundAccount != "acct2@example.com" {
		t.Fatalf("idle sibling C BoundAccount = %q, want acct2@example.com", sumC.BoundAccount)
	}
	sumB, _ := sup.GetSession(sessB.ThreadID)
	if sumB.BoundAccount != "acct1@example.com" {
		t.Fatalf("running sibling B BoundAccount while mid-turn = %q, want acct1@example.com", sumB.BoundAccount)
	}

	close(releaseRunning)
	events.WaitFor(t, 3*time.Second, "B turn done", func(ev SessionEvent) bool {
		return ev.ThreadID == sessB.ThreadID && ev.Kind == EventTurnDone
	})
}

func TestEventSinkReentrantCallsNeverDeadlock(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")

	var sup *Supervisor
	var reenteredSwap atomic.Bool
	var reenteredDelete atomic.Bool
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{
					"sessionId": "conv-reent",
					"configOptions": []map[string]any{
						{"id": "model", "category": "model", "currentValue": "gemini-2.5-pro"},
					},
				}, nil
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{
					"configOptions": []map[string]any{
						{"id": "model", "category": "model", "currentValue": "gemini-2.5-pro"},
					},
				}, nil
			}
			proc.onSetConfigOption = func(_ *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
				return map[string]any{
					"configOptions": []map[string]any{
						{"id": "model", "category": "model", "currentValue": "gemini-2.5-pro"},
					},
				}, nil
			}
		},
	}

	sink := func(ev SessionEvent) {
		events.Sink(ev)
		if sup == nil {
			return
		}
		// Re-enter Supervisor synchronously from EventSink: would deadlock if swapMu or opMu were held!
		_, _ = sup.GetSession(ev.ThreadID)
		_ = sup.ReplayEvents(ev.ThreadID, 0)
		if ev.Kind == EventSwapNotice && reenteredSwap.CompareAndSwap(false, true) {
			_ = sup.ManualSwapAccount(ctx, "acct3@example.com")
		}
		if ev.Kind == EventConfigOptions && strings.Contains(string(ev.Payload), "gemini-2.5-pro") &&
			reenteredSwap.Load() && reenteredDelete.CompareAndSwap(false, true) {
			_ = sup.DeleteSession(ctx, ev.ThreadID)
		}
	}

	sup = NewSupervisor(factory, swapper, nil, sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "gemini-2.5-pro", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- sup.ManualSwapAccount(ctx, "acct2@example.com")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ManualSwapAccount with reentrant sink: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("DEADLOCK: re-entrant EventSink blocked ManualSwapAccount/DeleteSession")
	}

	if !reenteredSwap.Load() {
		t.Fatalf("expected re-entrant ManualSwapAccount to run from EventSink")
	}
	if _, ok := sup.GetSession(sum.ThreadID); ok && reenteredDelete.Load() {
		t.Fatalf("expected re-entrant DeleteSession to remove thread")
	}
}

func TestRespondQuestionInvalidJSONPreservesPendingQuestion(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	events := newEventCollector()
	var gotAnswer atomic.Value

	factory := &fakeFactory{
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-q-valid"}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				res, _, err := p.SendRequest("q-invalid-test", "elicitation/create", map[string]any{
					"sessionId": "conv-q-valid",
					"message":   "Confirm target?",
				})
				if err != nil {
					return nil, &RPCError{Code: -32000, Message: err.Error()}
				}
				gotAnswer.Store(string(res))
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, nil, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Ask question", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	qEv := events.WaitFor(t, 3*time.Second, "question_request", func(ev SessionEvent) bool {
		return ev.Kind == EventQuestionReq
	})
	var qp struct {
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(qEv.Payload, &qp)

	// Malformed JSON must return ErrInvalidAnswer WITHOUT deleting the pending question!
	if err := sup.RespondQuestion(ctx, sum.ThreadID, qp.RequestID, json.RawMessage(`{bad json`)); !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("RespondQuestion malformed err = %v, want ErrInvalidAnswer", err)
	}
	cur, _ := sup.GetSession(sum.ThreadID)
	if cur.Status != StatusWaitingQuestion {
		t.Fatalf("status after invalid answer = %q, want %q", cur.Status, StatusWaitingQuestion)
	}

	// Retry with valid JSON succeeds and unblocks the turn cleanly.
	if err := sup.RespondQuestion(ctx, sum.ThreadID, qp.RequestID, json.RawMessage(`{"target":"prod"}`)); err != nil {
		t.Fatalf("RespondQuestion valid retry: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "turn_done after valid question retry", func(ev SessionEvent) bool {
		return ev.Kind == EventTurnDone
	})
	if ans, _ := gotAnswer.Load().(string); !strings.Contains(ans, "prod") {
		t.Fatalf("answer = %q, want prod", ans)
	}
}

func TestRelativeAttachmentPathInsideProjectAcceptedAndTraversalRejected(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	projDir := filepath.Join(rootDir, "proj-a")
	otherProjDir := filepath.Join(rootDir, "proj-b")
	if err := os.MkdirAll(filepath.Join(projDir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir proj-a: %v", err)
	}
	if err := os.MkdirAll(otherProjDir, 0o755); err != nil {
		t.Fatalf("mkdir proj-b: %v", err)
	}
	targetFile := filepath.Join(projDir, "sub", "app.go")
	if err := os.WriteFile(targetFile, []byte("package sub\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	outsideFile := filepath.Join(otherProjDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret\n"), 0o644); err != nil {
		t.Fatalf("write secret.txt: %v", err)
	}

	wsSvc, err := workspace.NewService([]string{rootDir}, t.TempDir(), workspace.DefaultMaxAttachBytes)
	if err != nil {
		t.Fatalf("workspace.NewService: %v", err)
	}

	var capturedPrompt atomic.Value
	events := newEventCollector()
	factory := &fakeFactory{
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"sessionId": "conv-rel-attach"}, nil
			}
			proc.onSessionPrompt = func(_ *fakeACPProcess, params json.RawMessage) (any, *RPCError) {
				capturedPrompt.Store(string(params))
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, nil, wsSvc, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Relative path inside projectPath (as returned by workspace.files.search) must succeed.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Check @sub/app.go", []PromptAttachment{
		{Kind: "file", Name: "app.go", Path: "sub/app.go"},
	}); err != nil {
		t.Fatalf("SendPrompt relative path inside projectPath: %v", err)
	}
	events.WaitFor(t, 3*time.Second, "turn_done for relative attachment", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone
	})
	rawPrompt, _ := capturedPrompt.Load().(string)
	resolvedProj, _ := wsSvc.ValidatePath(projDir)
	expectedURI := "file://" + filepath.Join(resolvedProj, "sub", "app.go")
	if !strings.Contains(rawPrompt, expectedURI) {
		t.Fatalf("prompt params = %s, want resource_link URI %q", rawPrompt, expectedURI)
	}

	// Traversal outside projectPath (even into a sibling project inside allowedRoots or ../../outside) must fail.
	for _, badRel := range []string{"../proj-b/secret.txt", "../../outside.txt"} {
		err := sup.SendPrompt(ctx, sum.ThreadID, "Read "+badRel, []PromptAttachment{
			{Kind: "file", Name: "bad", Path: badRel},
		})
		if !errors.Is(err, workspace.ErrPathOutsideWorkspace) {
			t.Fatalf("SendPrompt(%q) err = %v, want ErrPathOutsideWorkspace", badRel, err)
		}
	}
}

func TestManualSwapNextReloadsIdleAndDefersBusyAndInvokesOnSwapUpdated(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	var (
		swapUpdatedMu sync.Mutex
		swapUpdated   []swap.Snapshot
	)

	sessionATurnStarted := make(chan struct{})
	releaseSessionATurn := make(chan struct{})

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			switch idx {
			case 0:
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-next-A"}, nil
				}
				proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					close(sessionATurnStarted)
					<-releaseSessionATurn
					return map[string]any{"stopReason": "end_turn"}, nil
				}
			case 1:
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-next-B"}, nil
				}
			case 2:
				proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{}, nil
				}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)
	sup.SetOnSwapUpdated(func(snap swap.Snapshot) {
		swapUpdatedMu.Lock()
		swapUpdated = append(swapUpdated, snap)
		swapUpdatedMu.Unlock()
	})

	sessA, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	sessB, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}

	if err := sup.SendPrompt(ctx, sessA.ThreadID, "Busy turn A", nil); err != nil {
		t.Fatalf("SendPrompt A: %v", err)
	}
	select {
	case <-sessionATurnStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Session A turn start")
	}

	snap, err := sup.ManualSwapNext(ctx)
	if err != nil {
		t.Fatalf("ManualSwapNext: %v", err)
	}
	if snap.ActiveEmail != "acct2@example.com" {
		t.Fatalf("ManualSwapNext snapshot ActiveEmail = %q, want acct2@example.com", snap.ActiveEmail)
	}

	workers := factory.Workers()
	if len(workers) != 3 {
		t.Fatalf("workers = %d, want 3 (A untouched, B reloaded)", len(workers))
	}
	if workers[0].IsClosed() {
		t.Fatalf("Session A worker must not be killed mid-turn")
	}
	if workers[2].account != "acct2@example.com" {
		t.Fatalf("Session B reloaded worker account = %q, want acct2@example.com", workers[2].account)
	}
	sumB, _ := sup.GetSession(sessB.ThreadID)
	if sumB.BoundAccount != "acct2@example.com" {
		t.Fatalf("Session B BoundAccount = %q, want acct2@example.com", sumB.BoundAccount)
	}

	swapUpdatedMu.Lock()
	gotUpdates := append([]swap.Snapshot(nil), swapUpdated...)
	swapUpdatedMu.Unlock()
	if len(gotUpdates) != 1 || gotUpdates[0].ActiveEmail != "acct2@example.com" {
		t.Fatalf("OnSwapUpdated calls = %+v, want 1 call with acct2@example.com", gotUpdates)
	}

	close(releaseSessionATurn)
	events.WaitFor(t, 3*time.Second, "Session A turn done", func(ev SessionEvent) bool {
		return ev.ThreadID == sessA.ThreadID && ev.Kind == EventTurnDone
	})
}

func TestQuotaRecoveryInvokesOnSwapUpdated(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	var (
		mu          sync.Mutex
		gotUpdated  []swap.Snapshot
	)

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-q-1"}, nil
				}
				proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED: quota exceeded"}
				}
				return
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{}, nil
			}
			proc.onSessionPrompt = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)
	sup.SetOnSwapUpdated(func(snap swap.Snapshot) {
		mu.Lock()
		gotUpdated = append(gotUpdated, snap)
		mu.Unlock()
	})

	sum, err := sup.CreateSession(ctx, projDir, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Trigger quota", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	events.WaitFor(t, 5*time.Second, "turn_done after auto swap", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone
	})

	mu.Lock()
	defer mu.Unlock()
	if len(gotUpdated) == 0 || gotUpdated[len(gotUpdated)-1].ActiveEmail != "acct2@example.com" {
		t.Fatalf("expected OnSwapUpdated with acct2@example.com after quota recovery, got %+v", gotUpdated)
	}
}

func TestColdResumeCapturesCoalescedHistoryWithoutSideEffectsOrLiveSink(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com", "acct2@example.com")
	events := newEventCollector()

	giantOutput := strings.Repeat("Z", 8192)
	promptCalls := 0

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			proc.onSessionLoad = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				if idx == 0 {
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "hist-rich-1",
						"update": map[string]any{
							"sessionUpdate": "user_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Inspect "},
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "hist-rich-1",
						"update": map[string]any{
							"sessionUpdate": "user_message_chunk",
							"content":       map[string]any{"type": "text", "text": "auth.go"},
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "hist-rich-1",
						"update": map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]any{"type": "text", "text": "Thinking "},
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "hist-rich-1",
						"update": map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]any{"type": "text", "text": "step 1."},
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "hist-rich-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-hist-1",
							"name":          "read_file",
							"kind":          "read",
							"status":        "completed",
							"args":          map[string]any{"path": "auth.go"},
							"rawOutput":     giantOutput,
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "hist-rich-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Found "},
						},
					})
					_ = p.SendNotification("session/update", map[string]any{
						"sessionId": "hist-rich-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "no issues."},
						},
					})
				}
				return map[string]any{}, nil
			}
			proc.onSessionPrompt = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				promptCalls++
				if idx == 0 {
					// If historical tool_call wrongly set hadSideEffectTools=true, this 429 would pause for confirmation instead of auto-retrying.
					return nil, &RPCError{Code: 429, Message: "RESOURCE_EXHAUSTED"}
				}
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-rich-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Auto-retried cleanly."},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.ResumeSession(ctx, "hist-rich-1", projDir)
	if err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}

	// No live historical events should have been pushed to sink during ResumeSession.
	for _, ev := range events.Snapshot() {
		if ev.Kind == EventUserMessage || ev.Kind == EventThoughtDelta || ev.Kind == EventToolCall || ev.Kind == EventToolResult || ev.Kind == EventTextDelta || ev.Kind == EventTurnDone {
			t.Fatalf("unexpected live sink event during cold ResumeSession: %+v", ev)
		}
	}

	replayed := sup.ReplayEvents(sum.ThreadID, 0)
	// Expected coalesced sequence: user_message, thought_delta, tool_call, tool_result, text_delta, turn_done(historical)
	if len(replayed) != 6 {
		t.Fatalf("ReplayEvents len = %d, want 6; events=%+v", len(replayed), replayed)
	}
	if replayed[0].Kind != EventUserMessage || !strings.Contains(string(replayed[0].Payload), "Inspect auth.go") {
		t.Fatalf("replayed[0] = %s %s, want coalesced user_message 'Inspect auth.go'", replayed[0].Kind, replayed[0].Payload)
	}
	if replayed[1].Kind != EventThoughtDelta || !strings.Contains(string(replayed[1].Payload), "Thinking step 1.") {
		t.Fatalf("replayed[1] = %s %s, want coalesced thought_delta", replayed[1].Kind, replayed[1].Payload)
	}
	if replayed[2].Kind != EventToolCall {
		t.Fatalf("replayed[2] = %s, want tool_call", replayed[2].Kind)
	}
	var tcMap map[string]any
	_ = json.Unmarshal(replayed[2].Payload, &tcMap)
	if tcMap["title"] != "read_file" {
		t.Fatalf("tool_call title fallback failed: %v", tcMap)
	}
	if tcMap["rawInput"] == nil && tcMap["input"] == nil {
		t.Fatalf("tool_call input/args fallback failed: %v", tcMap)
	}

	if replayed[3].Kind != EventToolResult {
		t.Fatalf("replayed[3] = %s, want tool_result", replayed[3].Kind)
	}
	var trMap map[string]any
	_ = json.Unmarshal(replayed[3].Payload, &trMap)
	if trMap["tool_call_id"] != "tc-hist-1" || trMap["status"] != "completed" {
		t.Fatalf("tool_result fields mismatch: %v", trMap)
	}
	outStr, _ := trMap["output"].(string)
	if len(outStr) > 4096 || len(outStr) == 0 {
		t.Fatalf("tool_result output len = %d, want 1..4096", len(outStr))
	}

	if replayed[4].Kind != EventTextDelta || !strings.Contains(string(replayed[4].Payload), "Found no issues.") {
		t.Fatalf("replayed[4] = %s %s, want coalesced text_delta", replayed[4].Kind, replayed[4].Payload)
	}
	if replayed[5].Kind != EventTurnDone || !strings.Contains(string(replayed[5].Payload), `"historical":true`) {
		t.Fatalf("replayed[5] = %s %s, want turn_done historical=true", replayed[5].Kind, replayed[5].Payload)
	}

	// Verify hadSideEffectTools was NOT polluted by historical tool_call:
	// sending a prompt that hits 429 must auto-retry without pausing in StatusWaitingSwapConfirm.
	if err := sup.SendPrompt(ctx, sum.ThreadID, "Continue", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	events.WaitFor(t, 5*time.Second, "auto-retry text after historical resume", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTextDelta &&
			strings.Contains(string(ev.Payload), "Auto-retried cleanly.")
	})
	events.WaitFor(t, 5*time.Second, "turn_done after auto-retry", func(ev SessionEvent) bool {
		return ev.ThreadID == sum.ThreadID && ev.Kind == EventTurnDone
	})
}

func TestListSessionsSpawnsDiscoveryWithClosedOrNonListThreadAndFiltersMissingDirs(t *testing.T) {
	ctx := context.Background()
	allowedRoot := t.TempDir()
	existingProj := filepath.Join(allowedRoot, "existing-proj")
	if err := os.MkdirAll(existingProj, 0o755); err != nil {
		t.Fatalf("mkdir existingProj: %v", err)
	}
	deletedProj := filepath.Join(allowedRoot, "deleted-proj")

	ws, err := workspace.NewService([]string{allowedRoot}, filepath.Join(t.TempDir(), "attach"), 0)
	if err != nil {
		t.Fatalf("workspace.NewService: %v", err)
	}
	swapper := newFakeSwapper("acct1@example.com")

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				// First worker (used for tracked thread) does NOT advertise session/list!
				proc.onInitialize = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "no-list", "version": "1.0"},
						"agentCapabilities": map[string]any{
							"loadSession": true,
						},
					}, nil
				}
				proc.onSessionNew = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{"sessionId": "conv-tracked-1"}, nil
				}
				return
			}
			// Discovery worker advertises session/list and returns valid + deleted + >50 sessions.
			proc.onSessionList = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				sessions := make([]map[string]any, 0, 56)
				sessions = append(sessions, map[string]any{
					"sessionId": "hist-deleted-dir",
					"cwd":       deletedProj,
					"title":     "Deleted Project",
					"updatedAt": "2026-12-09T12:00:00Z",
				})
				base := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
				for i := 0; i < 55; i++ {
					sessions = append(sessions, map[string]any{
						"sessionId": fmt.Sprintf("hist-%02d", i),
						"cwd":       existingProj,
						"title":     fmt.Sprintf("Hist %02d", i),
						"updatedAt": base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
					})
				}
				return map[string]any{"sessions": sessions}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, ws, nil)
	defer sup.Close(ctx)

	// Create a tracked thread whose worker does not support session/list (and even close it).
	tracked, err := sup.CreateSession(ctx, existingProj, "", "", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_ = factory.Workers()[0].Close()

	listed, err := sup.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}

	// Expect 1 tracked + 50 capped discovered sessions = 51, with deleted-dir excluded.
	if len(listed) != 51 {
		t.Fatalf("ListSessions len = %d, want 51 (1 tracked + 50 capped discovered)", len(listed))
	}
	foundTracked := false
	for _, s := range listed {
		if s.ConversationID == "hist-deleted-dir" {
			t.Fatalf("ListSessions included non-existent directory session: %+v", s)
		}
		if s.ConversationID == "hist-00" {
			t.Fatalf("oldest discovered session hist-00 should have been trimmed by cap 50")
		}
		if s.ThreadID == tracked.ThreadID {
			foundTracked = true
		}
	}
	if !foundTracked {
		t.Fatalf("tracked session missing from ListSessions")
	}
}

func TestLoadOrResumeOnWorkerRespectsCapabilitiesAndWrapsErrors(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")

	var loadCalled atomic.Bool
	var resumeCalled atomic.Bool

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			if idx == 0 {
				// Advertises ONLY sessionCapabilities.resume (no loadSession) -> must call session/resume directly.
				proc.onInitialize = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					return map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "resume-only", "version": "1.0"},
						"agentCapabilities": map[string]any{
							"loadSession":         false,
							"sessionCapabilities": map[string]any{"resume": map[string]any{}},
						},
					}, nil
				}
				proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					loadCalled.Store(true)
					return map[string]any{}, nil
				}
				proc.onSessionResume = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
					resumeCalled.Store(true)
					return map[string]any{"sessionId": "hist-resume-only"}, nil
				}
				return
			}
			// idx == 1: advertises both load and resume, and both fail -> error wraps both.
			proc.onInitialize = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "both-fail", "version": "1.0"},
					"agentCapabilities": map[string]any{
						"loadSession":         true,
						"sessionCapabilities": map[string]any{"resume": map[string]any{}},
					},
				}, nil
			}
			proc.onSessionLoad = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return nil, &RPCError{Code: -32001, Message: "load boom"}
			}
			proc.onSessionResume = func(_ *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				return nil, &RPCError{Code: -32002, Message: "resume boom"}
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, nil)
	defer sup.Close(ctx)

	sum, err := sup.ResumeSession(ctx, "hist-resume-only", projDir)
	if err != nil {
		t.Fatalf("ResumeSession (resume-only): %v", err)
	}
	if sum.ConversationID != "hist-resume-only" {
		t.Fatalf("ConversationID = %q, want hist-resume-only", sum.ConversationID)
	}
	if loadCalled.Load() || !resumeCalled.Load() {
		t.Fatalf("expected loadCalled=false resumeCalled=true, got load=%v resume=%v", loadCalled.Load(), resumeCalled.Load())
	}

	_, err = sup.ResumeSession(ctx, "hist-both-fail", projDir)
	if err == nil || !strings.Contains(err.Error(), "load boom") || !strings.Contains(err.Error(), "resume boom") {
		t.Fatalf("expected wrapped load+resume error, got %v", err)
	}
}

func TestReloadNonEmptyThreadSuppressesDuplicateSessionLoadReplay(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(idx int, proc *fakeACPProcess) {
			proc.onSessionLoad = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-nonempty",
					"update": map[string]any{
						"sessionUpdate": "user_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Initial historical prompt"},
					},
				})
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-nonempty",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Initial historical reply"},
					},
				})
				return map[string]any{}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.ResumeSession(ctx, "hist-nonempty", projDir)
	if err != nil {
		t.Fatalf("initial ResumeSession: %v", err)
	}
	before := sup.ReplayEvents(sum.ThreadID, 0)
	if len(before) != 3 {
		t.Fatalf("expected 3 captured events on cold resume, got %d", len(before))
	}

	// Kill worker 0 and re-resume: t.ring already has events (>0), so replay from worker 1 must be suppressed.
	tState, _ := sup.getThread(sum.ThreadID)
	tState.mu.Lock()
	doneCh := tState.worker.doneCh
	tState.mu.Unlock()
	_ = factory.Workers()[0].Close()
	<-doneCh

	if _, err := sup.ResumeSession(ctx, "hist-nonempty", projDir); err != nil {
		t.Fatalf("re-ResumeSession: %v", err)
	}
	after := sup.ReplayEvents(sum.ThreadID, 0)
	if len(after) != len(before) {
		t.Fatalf("reloading non-empty ring duplicated events: got %d, want %d", len(after), len(before))
	}
}

func TestResumeSessionRecordsConfigOptionsWithoutRacingReplayAndExtractsNestedContent(t *testing.T) {
	ctx := context.Background()
	projDir := t.TempDir()
	swapper := newFakeSwapper("acct1@example.com")
	events := newEventCollector()

	factory := &fakeFactory{
		swapper: swapper,
		setup: func(_ int, proc *fakeACPProcess) {
			proc.onSessionLoad = func(p *fakeACPProcess, _ json.RawMessage) (any, *RPCError) {
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-cfg-race",
					"update": map[string]any{
						"sessionUpdate": "user_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Read main.go"},
					},
				})
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-cfg-race",
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "tc-nested-1",
						"title":         "Read main.go",
						"kind":          "read",
						"status":        "completed",
						"content": []map[string]any{
							{
								"type": "content",
								"content": map[string]any{
									"type": "text",
									"text": "package main",
								},
							},
						},
					},
				})
				_ = p.SendNotification("session/update", map[string]any{
					"sessionId": "hist-cfg-race",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Done reading"},
					},
				})
				return map[string]any{
					"sessionId": "hist-cfg-race",
					"configOptions": []map[string]any{
						{
							"id":           "model",
							"name":         "Model",
							"category":     "model",
							"currentValue": "gemini-2.5-pro",
						},
					},
				}, nil
			}
		},
	}

	sup := NewSupervisor(factory, swapper, nil, events.Sink)
	defer sup.Close(ctx)

	sum, err := sup.ResumeSession(ctx, "hist-cfg-race", projDir)
	if err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}

	// Cold historical resume must NOT emit live config_options ahead of client replay(0).
	if live := events.Snapshot(); len(live) != 0 {
		t.Fatalf("expected 0 live sink events during cold historical resume, got %d (%+v)", len(live), live)
	}

	replayed := sup.ReplayEvents(sum.ThreadID, 0)
	if len(replayed) != 6 {
		t.Fatalf("expected 6 replayed events (user, tool_call, tool_result, text, turn_done, config_options), got %d", len(replayed))
	}
	if replayed[0].Kind != EventUserMessage || replayed[1].Kind != EventToolCall ||
		replayed[2].Kind != EventToolResult || replayed[3].Kind != EventTextDelta ||
		replayed[4].Kind != EventTurnDone || replayed[5].Kind != EventConfigOptions {
		t.Fatalf("unexpected replay order: %s, %s, %s, %s, %s, %s",
			replayed[0].Kind, replayed[1].Kind, replayed[2].Kind,
			replayed[3].Kind, replayed[4].Kind, replayed[5].Kind)
	}
	if !strings.Contains(string(replayed[2].Payload), "package main") {
		t.Fatalf("expected nested content text in historical tool_result payload, got %s", string(replayed[2].Payload))
	}
}
