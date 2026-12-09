package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	workerReadBufSize   = 64 * 1024
	workerStderrMaxByte = 8 * 1024
	workerGraceTimeout  = 800 * time.Millisecond
	workerTermTimeout   = 500 * time.Millisecond
)

// ProcessWorkerFactory spawns real `agy acp` subprocesses communicating via stdio JSON-RPC.
type ProcessWorkerFactory struct {
	BinPath string
	Args    []string
	Env     []string
}

// NewProcessWorkerFactory constructs a ProcessWorkerFactory. When binPath is empty,
// it resolves `agy` from PATH and falls back to $HOME/.local/bin/agy.
func NewProcessWorkerFactory(binPath string) *ProcessWorkerFactory {
	return &ProcessWorkerFactory{
		BinPath: resolveAgyBinaryPath(binPath),
	}
}

func resolveAgyBinaryPath(explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if p, err := exec.LookPath("agy"); err == nil && p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".local", "bin", "agy")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return "agy"
}

// Spawn starts a real `agy acp` subprocess with working directory projectPath.
func (f *ProcessWorkerFactory) Spawn(ctx context.Context, projectPath string) (WorkerProcess, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	bin := resolveAgyBinaryPath(f.BinPath)
	args := f.Args
	if len(args) == 0 {
		args = []string{"acp"}
	}

	cmd := exec.Command(bin, args...)
	if strings.TrimSpace(projectPath) != "" {
		cmd.Dir = projectPath
	}
	if len(f.Env) > 0 {
		cmd.Env = append(os.Environ(), f.Env...)
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("acp: stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, fmt.Errorf("acp: stdout pipe: %w", err)
	}
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	stderrTail := newTailBuffer(workerStderrMaxByte)
	cmd.Stderr = stderrTail

	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("acp: start %s: %w", bin, err)
	}
	// Close child-side pipe endpoints in parent so cmd.Wait() never closes stdoutR
	// out from under worker.readLoop and EOF arrives cleanly when the child exits.
	_ = stdinR.Close()
	_ = stdoutW.Close()

	proc := &osWorkerProcess{
		cmd:      cmd,
		stdin:    stdinW,
		stdout:   stdoutR,
		stderr:   stderrTail,
		waitDone: make(chan struct{}),
	}
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.waitDone)
	}()
	return proc, nil
}

type osWorkerProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	stderr   *tailBuffer
	waitDone chan struct{}
	waitErr  error

	closeOnce sync.Once
	closeErr  error
}

func (p *osWorkerProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osWorkerProcess) Stdout() io.ReadCloser { return p.stdout }

func (p *osWorkerProcess) StderrTail() string {
	if p.stderr == nil {
		return ""
	}
	return strings.TrimSpace(p.stderr.String())
}

func (p *osWorkerProcess) Close() error {
	p.closeOnce.Do(func() {
		_ = p.stdin.Close()

		select {
		case <-p.waitDone:
		case <-time.After(workerGraceTimeout):
			if p.cmd.Process != nil {
				_ = p.cmd.Process.Signal(syscall.SIGTERM)
			}
			select {
			case <-p.waitDone:
			case <-time.After(workerTermTimeout):
				if p.cmd.Process != nil {
					_ = p.cmd.Process.Kill()
				}
				<-p.waitDone
			}
		}
		_ = p.stdout.Close()
	})
	return p.closeErr
}

type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newTailBuffer(max int) *tailBuffer {
	return &tailBuffer{max: max}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

type rpcCallResult struct {
	Result json.RawMessage
	Err    error
}

// worker speaks newline-delimited JSON-RPC 2.0 over a WorkerProcess's stdin/stdout.
type worker struct {
	proc WorkerProcess

	onNotify  func(method string, params json.RawMessage)
	onRequest func(id json.RawMessage, method string, params json.RawMessage)
	onExit    func(err error)

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[int64]chan rpcCallResult
	closed    bool
	exitErr   error

	nextID atomic.Int64
	doneCh chan struct{}

	capsMu sync.RWMutex
	caps   AgentCapabilities

	closeOnce sync.Once
}

func newWorker(
	proc WorkerProcess,
	onNotify func(method string, params json.RawMessage),
	onRequest func(id json.RawMessage, method string, params json.RawMessage),
	onExit func(err error),
) *worker {
	w := &worker{
		proc:      proc,
		onNotify:  onNotify,
		onRequest: onRequest,
		onExit:    onExit,
		pending:   make(map[int64]chan rpcCallResult),
		doneCh:    make(chan struct{}),
	}
	go w.readLoop()
	return w
}

func (w *worker) Capabilities() AgentCapabilities {
	w.capsMu.RLock()
	defer w.capsMu.RUnlock()
	return w.caps
}

func (w *worker) IsClosed() bool {
	w.pendingMu.Lock()
	defer w.pendingMu.Unlock()
	return w.closed
}

func (w *worker) Close() error {
	var err error
	w.closeOnce.Do(func() {
		w.pendingMu.Lock()
		w.closed = true
		w.pendingMu.Unlock()
		err = w.proc.Close()
		<-w.doneCh
	})
	return err
}

func (w *worker) readLoop() {
	defer close(w.doneCh)
	reader := bufio.NewReaderSize(w.proc.Stdout(), workerReadBufSize)

	var readErr error
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			w.dispatchLine(trimmed)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}

	failErr := w.buildCloseError(readErr)

	w.pendingMu.Lock()
	w.closed = true
	w.exitErr = failErr
	pending := w.pending
	w.pending = make(map[int64]chan rpcCallResult)
	w.pendingMu.Unlock()

	for _, ch := range pending {
		ch <- rpcCallResult{Err: failErr}
	}

	if w.onExit != nil {
		w.onExit(failErr)
	}
}

func (w *worker) buildCloseError(readErr error) error {
	var detail string
	if osp, ok := w.proc.(*osWorkerProcess); ok {
		detail = osp.StderrTail()
	}
	switch {
	case readErr != nil && detail != "":
		return fmt.Errorf("%w: %v (stderr: %s)", ErrWorkerClosed, readErr, detail)
	case readErr != nil:
		return fmt.Errorf("%w: %v", ErrWorkerClosed, readErr)
	case detail != "":
		return fmt.Errorf("%w (stderr: %s)", ErrWorkerClosed, detail)
	default:
		return ErrWorkerClosed
	}
}

func (w *worker) dispatchLine(line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}

	hasID := hasJSONID(msg.ID)
	switch {
	case msg.Method != "" && hasID:
		if w.onRequest != nil {
			w.onRequest(bytes.Clone(msg.ID), msg.Method, bytes.Clone(msg.Params))
		}
	case msg.Method != "":
		if w.onNotify != nil {
			w.onNotify(msg.Method, bytes.Clone(msg.Params))
		}
	case hasID:
		id, ok := parseInt64ID(msg.ID)
		if !ok {
			return
		}
		w.pendingMu.Lock()
		ch := w.pending[id]
		delete(w.pending, id)
		w.pendingMu.Unlock()
		if ch != nil {
			if msg.Error != nil {
				ch <- rpcCallResult{Err: msg.Error}
			} else {
				ch <- rpcCallResult{Result: bytes.Clone(msg.Result)}
			}
		}
	}
}

func (w *worker) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if w.IsClosed() {
		return ErrWorkerClosed
	}
	if _, err := w.proc.Stdin().Write(data); err != nil {
		return fmt.Errorf("%w: %v", ErrWorkerClosed, err)
	}
	return nil
}

// Call sends a JSON-RPC 2.0 request and awaits its correlated response.
func (w *worker) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	id := w.nextID.Add(1)
	ch := make(chan rpcCallResult, 1)

	w.pendingMu.Lock()
	if w.closed {
		exitErr := w.exitErr
		if exitErr == nil {
			exitErr = ErrWorkerClosed
		}
		w.pendingMu.Unlock()
		return exitErr
	}
	w.pending[id] = ch
	w.pendingMu.Unlock()

	if err := w.writeJSON(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}); err != nil {
		w.pendingMu.Lock()
		delete(w.pending, id)
		w.pendingMu.Unlock()
		return err
	}

	select {
	case res := <-ch:
		return decodeCallResult(method, res, out)
	case <-ctx.Done():
		w.pendingMu.Lock()
		delete(w.pending, id)
		w.pendingMu.Unlock()
		return ctx.Err()
	case <-w.doneCh:
		// Prefer a response already delivered into ch before readLoop exited.
		select {
		case res := <-ch:
			return decodeCallResult(method, res, out)
		default:
		}
		w.pendingMu.Lock()
		exitErr := w.exitErr
		w.pendingMu.Unlock()
		if exitErr == nil {
			exitErr = ErrWorkerClosed
		}
		return exitErr
	}
}

func decodeCallResult(method string, res rpcCallResult, out any) error {
	if res.Err != nil {
		return res.Err
	}
	if out != nil && len(res.Result) > 0 && !bytes.Equal(bytes.TrimSpace(res.Result), []byte("null")) {
		if err := json.Unmarshal(res.Result, out); err != nil {
			return fmt.Errorf("acp: decode %s response: %w", method, err)
		}
	}
	return nil
}

// Notify sends a JSON-RPC 2.0 notification without an ID.
func (w *worker) Notify(method string, params any) error {
	return w.writeJSON(rpcNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

// SendResponse replies to an incoming Agent -> Client JSON-RPC 2.0 request.
func (w *worker) SendResponse(id json.RawMessage, result any, rpcErr *RPCError) error {
	resp := rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
	}
	if rpcErr != nil {
		resp.Error = rpcErr
	} else {
		resp.Result = result
	}
	return w.writeJSON(resp)
}

func (w *worker) Initialize(ctx context.Context) (InitializeResult, error) {
	var res InitializeResult
	params := InitializeParams{
		ProtocolVersion: ProtocolVersion,
		ClientCapabilities: &ClientCapabilities{
			FS:       &FSCapabilities{ReadTextFile: false, WriteTextFile: false},
			Terminal: false,
		},
		ClientInfo: ClientInfo{
			Name:    ClientName,
			Version: ClientVersion,
		},
	}
	if err := w.Call(ctx, "initialize", params, &res); err != nil {
		return InitializeResult{}, err
	}
	w.capsMu.Lock()
	w.caps = res.AgentCapabilities
	w.capsMu.Unlock()
	return res, nil
}

func (w *worker) Authenticate(ctx context.Context, methodID string) error {
	return w.Call(ctx, "authenticate", AuthenticateParams{MethodID: methodID}, nil)
}

func (w *worker) SessionNew(ctx context.Context, cwd string) (SessionNewResult, error) {
	var res SessionNewResult
	err := w.Call(ctx, "session/new", SessionNewParams{
		CWD:        cwd,
		MCPServers: []any{},
	}, &res)
	return res, err
}

func (w *worker) SessionLoad(ctx context.Context, sessionID, cwd string) (SessionLoadResult, error) {
	var res SessionLoadResult
	err := w.Call(ctx, "session/load", SessionLoadParams{
		SessionID:  sessionID,
		CWD:        cwd,
		MCPServers: []any{},
	}, &res)
	return res, err
}

func (w *worker) SessionResume(ctx context.Context, sessionID, cwd string) (SessionLoadResult, error) {
	var res SessionLoadResult
	err := w.Call(ctx, "session/resume", SessionLoadParams{
		SessionID:  sessionID,
		CWD:        cwd,
		MCPServers: []any{},
	}, &res)
	return res, err
}

func (w *worker) SessionList(ctx context.Context, cwd string) (SessionListResult, error) {
	var res SessionListResult
	err := w.Call(ctx, "session/list", SessionListParams{CWD: cwd}, &res)
	return res, err
}

func (w *worker) SessionClose(ctx context.Context, sessionID string) error {
	return w.Call(ctx, "session/close", SessionCloseParams{SessionID: sessionID}, nil)
}

func (w *worker) SessionPrompt(ctx context.Context, sessionID string, blocks []ContentBlock) (SessionPromptResult, error) {
	var res SessionPromptResult
	err := w.Call(ctx, "session/prompt", SessionPromptParams{
		SessionID: sessionID,
		Prompt:    blocks,
	}, &res)
	return res, err
}

func (w *worker) SessionCancel(sessionID string) error {
	return w.Notify("session/cancel", SessionCancelParams{SessionID: sessionID})
}

func (w *worker) SetConfigOption(ctx context.Context, sessionID, configID, value string) (SetConfigOptionResult, error) {
	var res SetConfigOptionResult
	err := w.Call(ctx, "session/set_config_option", SetConfigOptionParams{
		SessionID: sessionID,
		ConfigID:  configID,
		Value:     value,
	}, &res)
	return res, err
}

func hasJSONID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func parseInt64ID(raw json.RawMessage) (int64, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return 0, false
	}
	if strings.HasPrefix(trimmed, "\"") && strings.HasSuffix(trimmed, "\"") {
		trimmed = strings.Trim(trimmed, "\"")
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
