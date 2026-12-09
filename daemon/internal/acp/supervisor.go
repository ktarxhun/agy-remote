package acp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"agyremote/daemon/internal/swap"
	"agyremote/daemon/internal/workspace"
)

const (
	workerInitTimeout            = 15 * time.Second
	workerCloseTimeout           = 3 * time.Second
	maxInlineTextBytes           = 256 * 1024
	maxDiscoveredSessions        = 50
	maxHistoricalToolOutputBytes = 4096
)

type pendingPermission struct {
	requestID string
	rpcID     json.RawMessage
	worker    *worker
	options   []PermissionOption
}

type pendingQuestion struct {
	requestID string
	rpcID     json.RawMessage
	method    string
	worker    *worker
}

type pendingSwapRetry struct {
	account     string
	handoff     string
	origPrompt  string
	attachments []PromptAttachment
}

type queuedPrompt struct {
	text        string
	attachments []PromptAttachment
	blocks      []ContentBlock
}

type resumeInflight struct {
	done    chan struct{}
	summary SessionSummary
	err     error
}

type threadState struct {
	// opMu serializes worker spawn, reload, and deletion transitions for this thread.
	opMu sync.Mutex

	mu                    sync.Mutex
	threadID              string
	conversationID        string
	projectPath           string
	title                 string
	status                string
	boundAccount          string
	model                 string
	effort                string
	mode                  string
	updatedAt             time.Time
	worker                *worker
	loadingWorker         *worker
	replayingHistory      bool
	capturingHistory      bool
	configOptions         []ConfigOption
	activePrompts         int
	hadSideEffectTools    bool
	turnCancelled         bool
	reloadBeforeNextTurn  bool
	targetAccount         string
	pendingHandoffSummary string
	pendingPerms          map[string]*pendingPermission
	pendingQuestions      map[string]*pendingQuestion
	pendingSwapRetry      *pendingSwapRetry
	pendingSteers         []queuedPrompt

	ring       *eventRingBuffer
	transcript *transcriptBuffer
}

func (t *threadState) summaryLocked() SessionSummary {
	return SessionSummary{
		ThreadID:       t.threadID,
		ConversationID: t.conversationID,
		ProjectPath:    t.projectPath,
		Title:          t.title,
		Status:         t.status,
		BoundAccount:   t.boundAccount,
		Model:          t.model,
		Effort:         t.effort,
		Mode:           t.mode,
		UpdatedAt:      t.updatedAt,
	}
}

// Supervisor manages per-thread `agy acp` stdio workers, per-thread 500-event ring buffers,
// interactive permission/question workflows, and safe quota-recovery account swaps.
type Supervisor struct {
	factory WorkerFactory
	swapper Swapper
	ws      *workspace.Service
	sink    EventSink

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup

	// Lock order: swapMu -> thread.opMu -> mu -> thread.mu -> leaf locks.
	// Neither swapMu, thread.opMu, mu, nor thread.mu is ever held across EventSink calls.
	swapMu sync.Mutex

	mu            sync.RWMutex
	closed        atomic.Bool
	activeAccount string
	threads       map[string]*threadState
	resuming      map[string]*resumeInflight
	onSwapUpdated func(swap.Snapshot)

	reqSeq atomic.Uint64
}

// SetOnSwapUpdated registers an optional callback invoked with zero locks held
// whenever an account swap succeeds with a new quota snapshot.
func (s *Supervisor) SetOnSwapUpdated(fn func(swap.Snapshot)) {
	s.mu.Lock()
	s.onSwapUpdated = fn
	s.mu.Unlock()
}

func (s *Supervisor) notifySwapUpdated(snap swap.Snapshot) {
	s.mu.RLock()
	fn := s.onSwapUpdated
	s.mu.RUnlock()
	if fn != nil {
		fn(snap)
	}
}

// NewSupervisor constructs an ACP Supervisor.
// When factory is nil, it defaults to NewProcessWorkerFactory("").
func NewSupervisor(factory WorkerFactory, swapper Swapper, ws *workspace.Service, sink EventSink) *Supervisor {
	if factory == nil {
		factory = NewProcessWorkerFactory("")
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Supervisor{
		factory:    factory,
		swapper:    swapper,
		ws:         ws,
		sink:       sink,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
		threads:    make(map[string]*threadState),
		resuming:   make(map[string]*resumeInflight),
	}
}

// Close cleanly terminates all managed ACP workers and waits for active turn goroutines.
func (s *Supervisor) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		return nil
	}
	s.closed.Store(true)
	threads := make([]*threadState, 0, len(s.threads))
	for _, t := range s.threads {
		threads = append(threads, t)
	}
	s.mu.Unlock()

	s.baseCancel()

	var workersToClose []*worker
	for _, t := range threads {
		t.mu.Lock()
		t.status = StatusClosed
		t.turnCancelled = true
		if t.worker != nil {
			workersToClose = append(workersToClose, t.worker)
			t.worker = nil
		}
		t.pendingPerms = make(map[string]*pendingPermission)
		t.pendingQuestions = make(map[string]*pendingQuestion)
		t.pendingSwapRetry = nil
		t.pendingSteers = nil
		t.mu.Unlock()
	}

	var firstErr error
	for _, w := range workersToClose {
		if err := w.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return firstErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CreateSession validates projectPath, spawns and initializes an `agy acp` worker,
// creates a new ACP session, applies initial config options, and starts tracking the thread.
func (s *Supervisor) CreateSession(ctx context.Context, projectPath, model, effort, mode string) (SessionSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isClosed() {
		return SessionSummary{}, ErrSupervisorClosed
	}

	resolvedPath, err := s.validateProjectPath(projectPath)
	if err != nil {
		return SessionSummary{}, err
	}

	account := s.resolveActiveAccount(ctx)
	threadID := newThreadID()
	t := s.newThreadState(threadID, "", resolvedPath, account, model, effort, mode)

	w, err := s.spawnAndInitWorker(ctx, t)
	if err != nil {
		return SessionSummary{}, err
	}

	newRes, err := w.SessionNew(ctx, resolvedPath)
	if err != nil {
		_ = w.Close()
		return SessionSummary{}, fmt.Errorf("acp: session/new: %w", err)
	}
	if strings.TrimSpace(newRes.SessionID) == "" {
		_ = w.Close()
		return SessionSummary{}, errors.New("acp: session/new returned empty sessionId")
	}

	t.mu.Lock()
	t.worker = w
	t.conversationID = newRes.SessionID
	t.updatedAt = time.Now().UTC()
	if len(newRes.ConfigOptions) > 0 {
		t.applyConfigOptionsLocked(newRes.ConfigOptions)
	}
	if model != "" {
		t.model = model
	}
	if effort != "" {
		t.effort = effort
	}
	if mode != "" {
		t.mode = mode
	}
	t.mu.Unlock()

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		_ = w.Close()
		return SessionSummary{}, ErrSupervisorClosed
	}
	s.threads[threadID] = t
	s.mu.Unlock()

	if len(newRes.ConfigOptions) > 0 {
		s.emitJSON(t, EventConfigOptions, map[string]any{"config_options": newRes.ConfigOptions})
	}

	if updatedOpts := s.applyInitialConfigNoEmit(ctx, t, model, effort, mode); len(updatedOpts) > 0 {
		s.emitJSON(t, EventConfigOptions, map[string]any{"config_options": updatedOpts})
	}

	t.mu.Lock()
	summary := t.summaryLocked()
	t.mu.Unlock()
	return summary, nil
}

// GetSession returns the current summary for one tracked threadID.
func (s *Supervisor) GetSession(threadID string) (SessionSummary, bool) {
	t, ok := s.getThread(threadID)
	if !ok {
		return SessionSummary{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.summaryLocked(), true
}

// ListSessions returns all tracked sessions sorted by UpdatedAt descending, enriched
// best-effort with historical sessions discovered via ACP `session/list`.
func (s *Supervisor) ListSessions(ctx context.Context) ([]SessionSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isClosed() {
		return nil, ErrSupervisorClosed
	}

	s.mu.RLock()
	threads := make([]*threadState, 0, len(s.threads))
	for _, t := range s.threads {
		threads = append(threads, t)
	}
	activeAcct := s.activeAccount
	s.mu.RUnlock()

	results := make([]SessionSummary, 0, len(threads))
	seenConv := make(map[string]struct{}, len(threads))
	var listWorker *worker

	for _, t := range threads {
		t.mu.Lock()
		sum := t.summaryLocked()
		if listWorker == nil && t.worker != nil && !t.worker.IsClosed() && t.worker.Capabilities().SupportsList() {
			listWorker = t.worker
		}
		t.mu.Unlock()
		results = append(results, sum)
		if sum.ConversationID != "" {
			seenConv[sum.ConversationID] = struct{}{}
		}
	}

	// Best-effort remote session discovery via an existing live worker that supports
	// session/list, or a short-lived discovery worker whenever none is available.
	var tempDiscovery *worker
	if listWorker == nil && s.factory != nil {
		if dw, dErr := s.spawnDiscoveryWorker(ctx); dErr == nil {
			tempDiscovery = dw
			if dw.Capabilities().SupportsList() {
				listWorker = dw
			}
		}
	}
	if tempDiscovery != nil {
		defer tempDiscovery.Close()
	}

	if listWorker != nil {
		if remote, err := listWorker.SessionList(ctx, ""); err == nil {
			discovered := make([]SessionSummary, 0, len(remote.Sessions))
			for _, rs := range remote.Sessions {
				if rs.SessionID == "" {
					continue
				}
				if _, exists := seenConv[rs.SessionID]; exists {
					continue
				}
				validated, vErr := s.validateProjectPath(rs.CWD)
				if vErr != nil {
					continue
				}
				info, statErr := os.Stat(validated)
				if statErr != nil || !info.IsDir() {
					continue
				}
				updatedAt := time.Now().UTC()
				if parsed, pErr := time.Parse(time.RFC3339Nano, rs.UpdatedAt); pErr == nil {
					updatedAt = parsed.UTC()
				} else if parsed, pErr := time.Parse(time.RFC3339, rs.UpdatedAt); pErr == nil {
					updatedAt = parsed.UTC()
				}
				discovered = append(discovered, SessionSummary{
					ThreadID:       rs.SessionID,
					ConversationID: rs.SessionID,
					ProjectPath:    validated,
					Title:          rs.Title,
					Status:         StatusIdle,
					BoundAccount:   activeAcct,
					UpdatedAt:      updatedAt,
				})
				seenConv[rs.SessionID] = struct{}{}
			}
			sort.Slice(discovered, func(i, j int) bool {
				if discovered[i].UpdatedAt.Equal(discovered[j].UpdatedAt) {
					return discovered[i].ThreadID < discovered[j].ThreadID
				}
				return discovered[i].UpdatedAt.After(discovered[j].UpdatedAt)
			})
			if len(discovered) > maxDiscoveredSessions {
				discovered = discovered[:maxDiscoveredSessions]
			}
			results = append(results, discovered...)
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].UpdatedAt.Equal(results[j].UpdatedAt) {
			return results[i].ThreadID < results[j].ThreadID
		}
		return results[i].UpdatedAt.After(results[j].UpdatedAt)
	})
	return results, nil
}

// ResumeSession loads or resumes an existing ACP conversation into a managed thread.
// Concurrent calls for the same conversationID are deduplicated, and re-resuming an
// existing thread whose worker exited reloads its worker in place while preserving its
// event ring buffer and transcript.
func (s *Supervisor) ResumeSession(ctx context.Context, conversationID, projectPath string) (SessionSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isClosed() {
		return SessionSummary{}, ErrSupervisorClosed
	}

	convID := strings.TrimSpace(conversationID)
	if convID == "" {
		return SessionSummary{}, ErrInvalidConversationID
	}

	resolvedPath, err := s.validateProjectPath(projectPath)
	if err != nil {
		return SessionSummary{}, err
	}

	// Singleflight deduplication per conversationID.
	var inflight *resumeInflight
	var existing *threadState
	for {
		s.mu.Lock()
		if s.closed.Load() {
			s.mu.Unlock()
			return SessionSummary{}, ErrSupervisorClosed
		}
		if cur, busy := s.resuming[convID]; busy {
			s.mu.Unlock()
			select {
			case <-cur.done:
				return cur.summary, cur.err
			case <-ctx.Done():
				return SessionSummary{}, ctx.Err()
			}
		}
		existing = s.findThreadByConversationOrIDLocked(convID)
		inflight = &resumeInflight{done: make(chan struct{})}
		s.resuming[convID] = inflight
		s.mu.Unlock()
		break
	}

	finish := func(sum SessionSummary, err error) (SessionSummary, error) {
		inflight.summary = sum
		inflight.err = err
		s.mu.Lock()
		if s.resuming[convID] == inflight {
			delete(s.resuming, convID)
		}
		s.mu.Unlock()
		close(inflight.done)
		return sum, err
	}

	// If this conversation is already tracked, reuse the existing threadState in place.
	if existing != nil {
		existing.opMu.Lock()
		existing.mu.Lock()
		if existing.status != StatusClosed {
			if existing.worker != nil && !existing.worker.IsClosed() {
				sum := existing.summaryLocked()
				existing.mu.Unlock()
				existing.opMu.Unlock()
				return finish(sum, nil)
			}

			// Existing thread has a dead/nil worker: reload in place. If the ring is still
			// empty, capture historical updates; otherwise suppress duplicate replay.
			oldWorker := existing.worker
			targetConvID := existing.conversationID
			if targetConvID == "" {
				targetConvID = convID
			}
			targetPath := existing.projectPath
			if targetPath == "" {
				targetPath = resolvedPath
			}
			captureHistory := existing.ring.Len() == 0
			existing.worker = nil
			existing.loadingWorker = nil
			existing.capturingHistory = captureHistory
			existing.replayingHistory = !captureHistory
			existing.mu.Unlock()

			if oldWorker != nil {
				_ = oldWorker.Close()
			}

			w, err := s.spawnAndInitWorker(ctx, existing)
			if err != nil {
				existing.mu.Lock()
				existing.replayingHistory = false
				existing.capturingHistory = false
				existing.loadingWorker = nil
				existing.mu.Unlock()
				existing.opMu.Unlock()
				return finish(SessionSummary{}, err)
			}

			existing.mu.Lock()
			if captureHistory {
				existing.loadingWorker = w
			}
			existing.mu.Unlock()

			loadRes, err := s.loadOrResumeOnWorker(ctx, w, targetConvID, targetPath)
			if err != nil {
				_ = w.Close()
				existing.mu.Lock()
				existing.replayingHistory = false
				existing.capturingHistory = false
				existing.loadingWorker = nil
				existing.mu.Unlock()
				existing.opMu.Unlock()
				return finish(SessionSummary{}, fmt.Errorf("acp: resume session %s: %w", convID, err))
			}

			account := s.resolveActiveAccount(ctx)
			existing.mu.Lock()
			if existing.status == StatusClosed || s.isClosed() {
				existing.replayingHistory = false
				existing.capturingHistory = false
				existing.loadingWorker = nil
				existing.mu.Unlock()
				existing.opMu.Unlock()
				_ = w.Close()
				return finish(SessionSummary{}, ErrSupervisorClosed)
			}
			existing.worker = w
			existing.replayingHistory = false
			existing.capturingHistory = false
			existing.loadingWorker = nil
			if loadRes.SessionID != "" {
				existing.conversationID = loadRes.SessionID
			}
			if account != "" {
				existing.boundAccount = account
			}
			existing.reloadBeforeNextTurn = false
			existing.targetAccount = ""
			existing.updatedAt = time.Now().UTC()
			if len(loadRes.ConfigOptions) > 0 {
				existing.applyConfigOptionsLocked(loadRes.ConfigOptions)
			}
			sum := existing.summaryLocked()
			existing.mu.Unlock()
			existing.opMu.Unlock()

			if captureHistory {
				existing.transcript.FlushAssistant()
				if existing.ring.Len() > 0 {
					s.recordJSON(existing, true, EventTurnDone, map[string]any{
						"stop_reason": "history_replay",
						"historical":  true,
					})
				}
			}

			if len(loadRes.ConfigOptions) > 0 {
				s.recordJSON(existing, captureHistory, EventConfigOptions, map[string]any{"config_options": loadRes.ConfigOptions})
			}
			return finish(sum, nil)
		}
		existing.mu.Unlock()
		existing.opMu.Unlock()
	}

	account := s.resolveActiveAccount(ctx)
	t := s.newThreadState(convID, convID, resolvedPath, account, "", "", "")

	w, err := s.spawnAndInitWorker(ctx, t)
	if err != nil {
		return finish(SessionSummary{}, err)
	}

	t.mu.Lock()
	t.capturingHistory = true
	t.replayingHistory = false
	t.loadingWorker = w
	t.mu.Unlock()

	loadRes, err := s.loadOrResumeOnWorker(ctx, w, convID, resolvedPath)
	if err != nil {
		t.mu.Lock()
		t.capturingHistory = false
		t.replayingHistory = false
		t.loadingWorker = nil
		t.mu.Unlock()
		_ = w.Close()
		return finish(SessionSummary{}, fmt.Errorf("acp: resume session %s: %w", convID, err))
	}

	t.mu.Lock()
	t.worker = w
	t.capturingHistory = false
	t.replayingHistory = false
	t.loadingWorker = nil
	if loadRes.SessionID != "" {
		t.conversationID = loadRes.SessionID
	}
	t.updatedAt = time.Now().UTC()
	if len(loadRes.ConfigOptions) > 0 {
		t.applyConfigOptionsLocked(loadRes.ConfigOptions)
	}
	summary := t.summaryLocked()
	t.mu.Unlock()

	t.transcript.FlushAssistant()
	if t.ring.Len() > 0 {
		s.recordJSON(t, true, EventTurnDone, map[string]any{
			"stop_reason": "history_replay",
			"historical":  true,
		})
	}

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		_ = w.Close()
		return finish(SessionSummary{}, ErrSupervisorClosed)
	}
	s.threads[t.threadID] = t
	s.mu.Unlock()

	if len(loadRes.ConfigOptions) > 0 {
		s.recordJSON(t, true, EventConfigOptions, map[string]any{"config_options": loadRes.ConfigOptions})
	}

	return finish(summary, nil)
}

// RenameSession updates a thread's title and emits a `title_updated` event.
func (s *Supervisor) RenameSession(threadID, title string) (SessionSummary, error) {
	t, ok := s.getThread(threadID)
	if !ok {
		return SessionSummary{}, ErrSessionNotFound
	}
	trimmed := strings.TrimSpace(title)
	t.mu.Lock()
	if t.status == StatusClosed {
		t.mu.Unlock()
		return SessionSummary{}, ErrSessionNotFound
	}
	t.title = trimmed
	t.updatedAt = time.Now().UTC()
	sum := t.summaryLocked()
	t.mu.Unlock()

	s.emitJSON(t, EventTitleUpdated, map[string]any{"title": trimmed})
	return sum, nil
}

// DeleteSession closes the ACP session (best-effort), terminates its worker, and removes the thread.
func (s *Supervisor) DeleteSession(ctx context.Context, threadID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	t, ok := s.getThread(threadID)
	if !ok {
		return ErrSessionNotFound
	}

	t.opMu.Lock()
	defer t.opMu.Unlock()

	s.mu.Lock()
	delete(s.threads, threadID)
	s.mu.Unlock()

	t.mu.Lock()
	w := t.worker
	convID := t.conversationID
	t.worker = nil
	t.status = StatusClosed
	t.turnCancelled = true
	t.pendingPerms = make(map[string]*pendingPermission)
	t.pendingQuestions = make(map[string]*pendingQuestion)
	t.pendingSwapRetry = nil
	t.pendingSteers = nil
	t.mu.Unlock()

	if w != nil {
		if convID != "" && w.Capabilities().SupportsClose() {
			closeCtx, cancel := context.WithTimeout(ctx, workerCloseTimeout)
			_ = w.SessionClose(closeCtx, convID)
			cancel()
		}
		_ = w.Close()
	}
	return nil
}

// SendPrompt validates prompt/attachments and dispatches a turn asynchronously.
// When a turn is already running on threadID, SendPrompt performs mid-turn steering.
func (s *Supervisor) SendPrompt(ctx context.Context, threadID, text string, attachments []PromptAttachment) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isClosed() {
		return ErrSupervisorClosed
	}
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		return ErrEmptyPrompt
	}

	// Quick existence check before writing attachments to disk.
	t, ok := s.getThread(threadID)
	if !ok {
		return ErrSessionNotFound
	}
	t.mu.Lock()
	projectPath := t.projectPath
	t.mu.Unlock()

	// Validate and persist attachments before acquiring supervisor/thread locks.
	attBlocks, err := s.prepareAttachmentBlocks(threadID, projectPath, attachments)
	if err != nil {
		return err
	}

	// Hold s.mu.RLock while checking s.closed and calling s.wg.Add(1) so Close()
	// can never race s.wg.Wait() against a concurrent s.wg.Add(1).
	s.mu.RLock()
	if s.closed.Load() {
		s.mu.RUnlock()
		return ErrSupervisorClosed
	}
	t, ok = s.threads[threadID]
	if !ok {
		s.mu.RUnlock()
		return ErrSessionNotFound
	}

	t.mu.Lock()
	if t.status == StatusClosed {
		t.mu.Unlock()
		s.mu.RUnlock()
		return ErrSessionNotFound
	}
	if t.status == StatusWaitingSwapConfirm {
		t.mu.Unlock()
		s.mu.RUnlock()
		return ErrWaitingSwapConfirm
	}

	isMidTurn := t.activePrompts > 0
	if isMidTurn && (t.worker == nil || t.worker.IsClosed() || t.reloadBeforeNextTurn) {
		// Worker is currently reloading; queue steer so runTurn executes it cleanly with its own attachments.
		t.pendingSteers = append(t.pendingSteers, queuedPrompt{
			text:        text,
			attachments: attachments,
			blocks:      attBlocks,
		})
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()
		s.mu.RUnlock()
		t.transcript.RecordUser(text)
		return nil
	}

	t.activePrompts++
	t.status = StatusRunning
	t.updatedAt = time.Now().UTC()
	if !isMidTurn {
		t.hadSideEffectTools = false
		t.turnCancelled = false
		t.pendingSteers = nil
	}
	s.wg.Add(1)
	t.mu.Unlock()
	s.mu.RUnlock()

	t.transcript.RecordUser(text)

	if isMidTurn {
		go func() {
			defer s.wg.Done()
			s.runSteerPrompt(t, text, attachments, attBlocks)
		}()
		return nil
	}

	go func() {
		defer s.wg.Done()
		s.runTurn(t, text, attachments, attBlocks, 0)
	}()
	return nil
}

// CancelTurn sends ACP `session/cancel` for the running turn and unblocks any pending
// permission, question, or swap-retry wait without terminating the worker process.
func (s *Supervisor) CancelTurn(ctx context.Context, threadID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	t, ok := s.getThread(threadID)
	if !ok {
		return ErrSessionNotFound
	}

	t.mu.Lock()
	if t.status == StatusClosed {
		t.mu.Unlock()
		return ErrSessionNotFound
	}
	t.turnCancelled = true
	t.pendingSteers = nil

	if t.pendingSwapRetry != nil {
		t.pendingSwapRetry = nil
		t.status = StatusIdle
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()
		s.emitJSON(t, EventTurnDone, map[string]any{"stop_reason": "cancelled"})
		return nil
	}

	perms := make([]*pendingPermission, 0, len(t.pendingPerms))
	for k, p := range t.pendingPerms {
		perms = append(perms, p)
		delete(t.pendingPerms, k)
	}
	questions := make([]*pendingQuestion, 0, len(t.pendingQuestions))
	for k, q := range t.pendingQuestions {
		questions = append(questions, q)
		delete(t.pendingQuestions, k)
	}
	w := t.worker
	convID := t.conversationID
	t.mu.Unlock()

	// Unblock any pending agent -> client requests so the worker can process session/cancel.
	for _, p := range perms {
		_ = p.worker.SendResponse(p.rpcID, map[string]any{
			"outcome": map[string]any{"outcome": "cancelled"},
		}, nil)
	}
	for _, q := range questions {
		if q.method == "elicitation/create" {
			_ = q.worker.SendResponse(q.rpcID, map[string]any{"action": "cancel"}, nil)
		} else {
			_ = q.worker.SendResponse(q.rpcID, nil, &RPCError{Code: -32800, Message: "cancelled"})
		}
	}

	if w != nil && convID != "" && !w.IsClosed() {
		if err := w.SessionCancel(convID); err != nil {
			return fmt.Errorf("acp: session/cancel: %w", err)
		}
	}
	return nil
}

// RespondPermission answers an incoming `session/request_permission` prompt from the agent.
func (s *Supervisor) RespondPermission(ctx context.Context, threadID, requestID, decision string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	switch decision {
	case PermissionAllowOnce, PermissionAllowSession, PermissionDeny:
	default:
		return ErrInvalidDecision
	}

	t, ok := s.getThread(threadID)
	if !ok {
		return ErrSessionNotFound
	}

	t.mu.Lock()
	pending, exists := t.pendingPerms[requestID]
	if !exists {
		t.mu.Unlock()
		return ErrPermissionNotFound
	}
	delete(t.pendingPerms, requestID)
	if len(t.pendingPerms) == 0 && len(t.pendingQuestions) == 0 && t.activePrompts > 0 {
		t.status = StatusRunning
	}
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	outcome := buildPermissionOutcome(decision, pending.options)
	if err := pending.worker.SendResponse(pending.rpcID, map[string]any{"outcome": outcome}, nil); err != nil {
		return fmt.Errorf("acp: respond permission: %w", err)
	}
	return nil
}

// RespondQuestion answers an incoming agent elicitation / question request.
func (s *Supervisor) RespondQuestion(ctx context.Context, threadID, requestID string, answer json.RawMessage) error {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := bytes.TrimSpace(answer)
	if len(trimmed) > 0 && !json.Valid(trimmed) {
		return ErrInvalidAnswer
	}

	t, ok := s.getThread(threadID)
	if !ok {
		return ErrSessionNotFound
	}

	t.mu.Lock()
	pending, exists := t.pendingQuestions[requestID]
	if !exists {
		t.mu.Unlock()
		return ErrQuestionNotFound
	}
	delete(t.pendingQuestions, requestID)
	if len(t.pendingPerms) == 0 && len(t.pendingQuestions) == 0 && t.activePrompts > 0 {
		t.status = StatusRunning
	}
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	payload := buildQuestionResponse(pending.method, trimmed)
	if err := pending.worker.SendResponse(pending.rpcID, payload, nil); err != nil {
		return fmt.Errorf("acp: respond question: %w", err)
	}
	return nil
}

// SetConfigOption updates a session configuration option (model, effort/thinking level, or mode).
func (s *Supervisor) SetConfigOption(ctx context.Context, threadID, optionID, value string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	t, ok := s.getThread(threadID)
	if !ok {
		return ErrSessionNotFound
	}

	opts, err := s.setConfigOptionNoEmit(ctx, t, optionID, value)
	if err != nil {
		return err
	}
	if len(opts) > 0 {
		s.emitJSON(t, EventConfigOptions, map[string]any{"config_options": opts})
	}
	return nil
}

func (s *Supervisor) setConfigOptionNoEmit(ctx context.Context, t *threadState, optionID, value string) ([]ConfigOption, error) {
	t.mu.Lock()
	w := t.worker
	convID := t.conversationID
	resolvedID := resolveConfigOptionID(t.configOptions, optionID)
	t.mu.Unlock()

	if w == nil || w.IsClosed() {
		return nil, ErrWorkerClosed
	}

	res, err := w.SetConfigOption(ctx, convID, resolvedID, value)
	if err != nil {
		return nil, fmt.Errorf("acp: set_config_option %s: %w", resolvedID, err)
	}

	t.mu.Lock()
	if len(res.ConfigOptions) > 0 {
		t.applyConfigOptionsLocked(res.ConfigOptions)
	}
	t.applySingleOptionLocked(optionID, resolvedID, value)
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	return res.ConfigOptions, nil
}

// ConfirmSwapRetry confirms or declines continuing a turn that hit quota after a side-effecting tool ran.
func (s *Supervisor) ConfirmSwapRetry(ctx context.Context, threadID string, proceed bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isClosed() {
		return ErrSupervisorClosed
	}

	t, ok := s.getThread(threadID)
	if !ok {
		return ErrSessionNotFound
	}

	if !proceed {
		t.mu.Lock()
		if t.pendingSwapRetry == nil {
			t.mu.Unlock()
			return ErrNoPendingSwapRetry
		}
		t.pendingSwapRetry = nil
		t.pendingSteers = nil
		t.status = StatusIdle
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()
		s.emitJSON(t, EventTurnDone, map[string]any{
			"stop_reason": "cancelled",
			"reason":      "swap_retry_declined",
		})
		return nil
	}

	// Snapshot pending attachments to prepare outside locks.
	t.mu.Lock()
	pendingSnap := t.pendingSwapRetry
	if pendingSnap == nil {
		t.mu.Unlock()
		return ErrNoPendingSwapRetry
	}
	projectPath := t.projectPath
	attachmentsCopy := append([]PromptAttachment(nil), pendingSnap.attachments...)
	t.mu.Unlock()

	attBlocks, err := s.prepareAttachmentBlocks(threadID, projectPath, attachmentsCopy)
	if err != nil {
		return err
	}

	// Atomically verify !s.closed, consume pendingSwapRetry, and call s.wg.Add(1) under s.mu.RLock.
	s.mu.RLock()
	if s.closed.Load() {
		s.mu.RUnlock()
		return ErrSupervisorClosed
	}
	t, ok = s.threads[threadID]
	if !ok {
		s.mu.RUnlock()
		return ErrSessionNotFound
	}
	t.mu.Lock()
	if t.status == StatusClosed {
		t.mu.Unlock()
		s.mu.RUnlock()
		return ErrSessionNotFound
	}
	pending := t.pendingSwapRetry
	if pending == nil {
		t.mu.Unlock()
		s.mu.RUnlock()
		return ErrNoPendingSwapRetry
	}
	t.pendingSwapRetry = nil
	t.pendingSteers = nil
	t.activePrompts++
	t.status = StatusRunning
	t.hadSideEffectTools = false
	t.turnCancelled = false
	t.updatedAt = time.Now().UTC()
	s.wg.Add(1)
	t.mu.Unlock()
	s.mu.RUnlock()

	continuation := buildContinuationPrompt(pending.origPrompt)
	go func() {
		defer s.wg.Done()
		s.runTurn(t, continuation, pending.attachments, attBlocks, 1)
	}()
	return nil
}

// ManualSwapAccount switches the active account via `agy-swap switch`, immediately reloads
// all idle workers onto the new account, and marks busy workers for reload at their next turn boundary
// without ever killing a running turn mid-flight.
func (s *Supervisor) ManualSwapAccount(ctx context.Context, targetAccount string) error {
	_, err := s.manualSwap(ctx, "manual swap", targetAccount, func(c context.Context) (swap.Snapshot, error) {
		return s.swapper.Switch(c, targetAccount)
	})
	return err
}

// ManualSwapNext rotates to the next eligible account via `agy-swap next`, immediately reloads
// all idle workers onto the new account, and marks busy workers for reload at their next turn boundary
// without ever killing a running turn mid-flight.
func (s *Supervisor) ManualSwapNext(ctx context.Context) (swap.Snapshot, error) {
	return s.manualSwap(ctx, "manual swap next", "", func(c context.Context) (swap.Snapshot, error) {
		return s.swapper.Next(c)
	})
}

func (s *Supervisor) manualSwap(ctx context.Context, opName, fallbackAccount string, swapFn func(context.Context) (swap.Snapshot, error)) (swap.Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isClosed() {
		return swap.Snapshot{}, ErrSupervisorClosed
	}
	if s.swapper == nil {
		return swap.Snapshot{}, ErrSwapperUnavailable
	}

	// Hold swapMu strictly around the agy-swap call and thread snapshot,
	// releasing swapMu BEFORE multi-worker RPC reloads and EventSink invocations.
	s.swapMu.Lock()
	snap, err := swapFn(ctx)
	if err != nil {
		s.swapMu.Unlock()
		return swap.Snapshot{}, fmt.Errorf("acp: %s: %w", opName, err)
	}
	newAccount := strings.TrimSpace(snap.ActiveEmail)
	if newAccount == "" {
		newAccount = strings.TrimSpace(fallbackAccount)
	}

	s.mu.Lock()
	if newAccount != "" {
		s.activeAccount = newAccount
	}
	threads := make([]*threadState, 0, len(s.threads))
	for _, t := range s.threads {
		threads = append(threads, t)
	}
	s.mu.Unlock()
	s.swapMu.Unlock()

	if propErr := s.propagateAccountSwap(ctx, threads, newAccount, "manual_swap"); propErr != nil {
		return snap, propErr
	}
	s.notifySwapUpdated(snap)
	return snap, nil
}

// propagateAccountSwap applies an account switch across threads WITHOUT holding s.swapMu:
// busy threads are marked for next-turn reload and left undisturbed; idle threads reload
// immediately onto the latest active account. All EventSink calls happen with zero locks held.
func (s *Supervisor) propagateAccountSwap(ctx context.Context, threads []*threadState, newAccount, reason string) error {
	var firstReloadErr error
	for _, t := range threads {
		t.mu.Lock()
		if t.status == StatusClosed {
			t.mu.Unlock()
			continue
		}
		busy := t.activePrompts > 0 || t.status != StatusIdle
		if busy {
			t.reloadBeforeNextTurn = true
			t.targetAccount = newAccount
			t.mu.Unlock()
			s.emitJSON(t, EventSwapNotice, map[string]any{
				"status":  "deferred",
				"reason":  reason,
				"account": newAccount,
				"message": swapDeferredMessage,
			})
			continue
		}
		t.mu.Unlock()

		// Idle thread: acquire opMu and re-verify idleness before reloading immediately.
		t.opMu.Lock()
		s.mu.RLock()
		latestAccount := s.activeAccount
		supClosed := s.closed.Load()
		s.mu.RUnlock()

		effectiveAccount := newAccount
		if latestAccount != "" {
			effectiveAccount = latestAccount
		}

		t.mu.Lock()
		if supClosed || t.status == StatusClosed {
			t.mu.Unlock()
			t.opMu.Unlock()
			continue
		}
		if t.activePrompts > 0 || t.status != StatusIdle {
			t.reloadBeforeNextTurn = true
			t.targetAccount = effectiveAccount
			t.mu.Unlock()
			t.opMu.Unlock()
			s.emitJSON(t, EventSwapNotice, map[string]any{
				"status":  "deferred",
				"reason":  reason,
				"account": effectiveAccount,
				"message": swapDeferredMessage,
			})
			continue
		}
		oldAccount := t.boundAccount
		if oldAccount == effectiveAccount && !t.reloadBeforeNextTurn && t.worker != nil && !t.worker.IsClosed() {
			t.mu.Unlock()
			t.opMu.Unlock()
			continue
		}
		t.mu.Unlock()

		handoff, cfgOpts, reloadErr := s.reloadThreadWorkerLocked(ctx, t, effectiveAccount)
		t.opMu.Unlock()

		if reloadErr != nil {
			if firstReloadErr == nil {
				firstReloadErr = reloadErr
			}
			t.mu.Lock()
			if t.status != StatusClosed {
				t.reloadBeforeNextTurn = true
				t.targetAccount = effectiveAccount
			}
			t.mu.Unlock()
			continue
		}

		if len(cfgOpts) > 0 {
			s.emitJSON(t, EventConfigOptions, map[string]any{"config_options": cfgOpts})
		}

		t.mu.Lock()
		convID := t.conversationID
		t.mu.Unlock()

		s.emitJSON(t, EventSwapNotice, map[string]any{
			"status":          "swapped",
			"reason":          reason,
			"from_account":    oldAccount,
			"account":         effectiveAccount,
			"handoff":         handoff,
			"thread_id":       t.threadID,
			"conversation_id": convID,
		})
	}
	return firstReloadErr
}

// ReplayEvents returns all retained events for threadID with EventID > afterEventID in order.
func (s *Supervisor) ReplayEvents(threadID string, afterEventID uint64) []SessionEvent {
	t, ok := s.getThread(threadID)
	if !ok {
		return make([]SessionEvent, 0)
	}
	return t.ring.Replay(afterEventID)
}

// -----------------------------------------------------------------------------
// Turn Execution & Swap Recovery
// -----------------------------------------------------------------------------

func (s *Supervisor) runTurn(t *threadState, text string, rawAttachments []PromptAttachment, attBlocks []ContentBlock, retryCount int) {
	ctx := s.baseCtx
	curText := text
	curRawAttachments := rawAttachments
	curAttBlocks := attBlocks
	curRetry := retryCount

	for {
		// Ensure worker is live and honors any deferred account reload before starting the turn.
		t.opMu.Lock()
		t.mu.Lock()
		needReload := t.reloadBeforeNextTurn || t.worker == nil || t.worker.IsClosed()
		targetAcct := t.targetAccount
		oldAcct := t.boundAccount
		t.mu.Unlock()

		if needReload {
			if targetAcct == "" {
				targetAcct = s.resolveActiveAccount(ctx)
			}
			handoff, cfgOpts, err := s.reloadThreadWorkerLocked(ctx, t, targetAcct)
			t.opMu.Unlock()
			if err != nil {
				s.finishTurnError(t, fmt.Errorf("acp: reload worker on %s: %w", targetAcct, err))
				return
			}
			if len(cfgOpts) > 0 {
				s.emitJSON(t, EventConfigOptions, map[string]any{"config_options": cfgOpts})
			}
			t.mu.Lock()
			convID := t.conversationID
			t.mu.Unlock()
			if targetAcct != "" && targetAcct != oldAcct {
				s.emitJSON(t, EventSwapNotice, map[string]any{
					"status":          "swapped",
					"reason":          "deferred_swap",
					"from_account":    oldAcct,
					"account":         targetAcct,
					"handoff":         handoff,
					"thread_id":       t.threadID,
					"conversation_id": convID,
				})
			}
		} else {
			t.opMu.Unlock()
		}

		t.mu.Lock()
		if t.turnCancelled || s.isClosed() {
			t.mu.Unlock()
			s.finishTurnSuccess(t, "cancelled")
			return
		}
		w := t.worker
		convID := t.conversationID
		summaryBlock := t.pendingHandoffSummary
		t.pendingHandoffSummary = ""
		// Always start each prompt cleanly with zero prior side-effect tools recorded.
		t.hadSideEffectTools = false
		t.mu.Unlock()

		if w == nil || w.IsClosed() {
			s.finishTurnError(t, ErrWorkerClosed)
			return
		}

		blocks := assemblePromptBlocks(summaryBlock, curText, curAttBlocks)
		res, err := w.SessionPrompt(ctx, convID, blocks)
		if err == nil {
			t.transcript.FlushAssistant()

			// Atomically drain any queued steering prompt or finish the turn.
			stopReason := res.StopReason
			if stopReason == "" {
				stopReason = "end_turn"
			}
			t.mu.Lock()
			if len(t.pendingSteers) > 0 && !t.turnCancelled {
				next := t.pendingSteers[0]
				t.pendingSteers = t.pendingSteers[1:]
				t.hadSideEffectTools = false
				t.turnCancelled = false
				t.mu.Unlock()
				curText = next.text
				curRawAttachments = next.attachments
				curAttBlocks = next.blocks
				curRetry = 0
				continue
			}
			if t.activePrompts > 0 {
				t.activePrompts--
			}
			remaining := t.activePrompts
			if remaining == 0 && t.status != StatusClosed && t.status != StatusWaitingSwapConfirm {
				t.status = StatusIdle
			}
			t.updatedAt = time.Now().UTC()
			t.mu.Unlock()

			if remaining == 0 {
				s.emitJSON(t, EventTurnDone, map[string]any{"stop_reason": stopReason})
			}
			return
		}

		// Prompt failed: inspect cancellation and quota recovery eligibility.
		t.mu.Lock()
		cancelled := t.turnCancelled || errors.Is(err, context.Canceled) || s.isClosed()
		hadSideEffect := t.hadSideEffectTools
		t.mu.Unlock()

		if cancelled {
			s.finishTurnSuccess(t, "cancelled")
			return
		}

		if IsQuotaError(err) && s.swapper != nil && curRetry == 0 {
			shouldRetry, wasCancelled, recoveryErr := s.recoverFromQuotaError(ctx, t, curText, curRawAttachments, hadSideEffect)
			if wasCancelled {
				s.finishTurnSuccess(t, "cancelled")
				return
			}
			if recoveryErr != nil {
				s.finishTurnError(t, recoveryErr)
				return
			}
			if shouldRetry {
				curRetry = 1
				continue
			}
			// Paused awaiting ConfirmSwapRetry; status and event already emitted.
			return
		}

		s.finishTurnError(t, err)
		return
	}
}

func (s *Supervisor) runSteerPrompt(t *threadState, text string, rawAttachments []PromptAttachment, attBlocks []ContentBlock) {
	ctx := s.baseCtx

	t.mu.Lock()
	w := t.worker
	convID := t.conversationID
	if w == nil || w.IsClosed() {
		remaining := t.activePrompts - 1
		if remaining > 0 {
			t.pendingSteers = append(t.pendingSteers, queuedPrompt{
				text:        text,
				attachments: rawAttachments,
				blocks:      attBlocks,
			})
			t.activePrompts = remaining
			t.mu.Unlock()
			return
		}
		t.hadSideEffectTools = false
		t.turnCancelled = false
		t.mu.Unlock()
		s.runTurn(t, text, rawAttachments, attBlocks, 0)
		return
	}
	t.mu.Unlock()

	blocks := assemblePromptBlocks("", text, attBlocks)
	res, err := w.SessionPrompt(ctx, convID, blocks)
	if err != nil {
		if isConcurrentBusyError(err) {
			t.mu.Lock()
			remaining := t.activePrompts - 1
			if remaining > 0 {
				t.pendingSteers = append(t.pendingSteers, queuedPrompt{
					text:        text,
					attachments: rawAttachments,
					blocks:      attBlocks,
				})
				t.activePrompts = remaining
				t.mu.Unlock()
				return
			}
			t.hadSideEffectTools = false
			t.turnCancelled = false
			t.mu.Unlock()
			s.runTurn(t, text, rawAttachments, attBlocks, 0)
			return
		}

		t.mu.Lock()
		cancelled := t.turnCancelled || errors.Is(err, context.Canceled) || s.isClosed()
		t.mu.Unlock()
		if cancelled {
			s.finishTurnSuccess(t, "cancelled")
			return
		}
		s.finishTurnError(t, err)
		return
	}

	t.transcript.FlushAssistant()

	stopReason := res.StopReason
	if stopReason == "" {
		stopReason = "end_turn"
	}
	t.mu.Lock()
	if t.activePrompts == 1 && len(t.pendingSteers) > 0 && !t.turnCancelled {
		next := t.pendingSteers[0]
		t.pendingSteers = t.pendingSteers[1:]
		t.hadSideEffectTools = false
		t.turnCancelled = false
		t.mu.Unlock()
		s.runTurn(t, next.text, next.attachments, next.blocks, 0)
		return
	}
	if t.activePrompts > 0 {
		t.activePrompts--
	}
	remaining := t.activePrompts
	if remaining == 0 && t.status != StatusClosed && t.status != StatusWaitingSwapConfirm {
		t.status = StatusIdle
	}
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	if remaining == 0 {
		s.emitJSON(t, EventTurnDone, map[string]any{"stop_reason": stopReason})
	}
}

func (s *Supervisor) finishTurnSuccess(t *threadState, stopReason string) {
	if stopReason == "" {
		stopReason = "end_turn"
	}
	t.mu.Lock()
	if t.activePrompts > 0 {
		t.activePrompts--
	}
	remaining := t.activePrompts
	closed := t.status == StatusClosed
	if remaining == 0 && !closed && t.status != StatusWaitingSwapConfirm {
		t.status = StatusIdle
	}
	if stopReason == "cancelled" {
		t.pendingSteers = nil
	}
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	if remaining == 0 && !closed && !s.isClosed() {
		s.emitJSON(t, EventTurnDone, map[string]any{"stop_reason": stopReason})
	}
}

func (s *Supervisor) finishTurnError(t *threadState, err error) {
	t.mu.Lock()
	if t.activePrompts > 0 {
		t.activePrompts--
	}
	remaining := t.activePrompts
	closed := t.status == StatusClosed
	if remaining == 0 {
		t.pendingSteers = nil
		if !closed {
			t.status = StatusIdle
		}
	}
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	if !closed && !s.isClosed() {
		s.emitJSON(t, EventTurnError, map[string]any{"error": err.Error()})
	}
}

// recoverFromQuotaError coordinates agy-swap rotation, reloads the affected worker (plus
// idle siblings outside s.swapMu while leaving running siblings undisturbed), attempts
// session/load with clean-summary fallback, and decides between automatic single retry
// (zero tools) vs pausing for user confirmation.
func (s *Supervisor) recoverFromQuotaError(
	ctx context.Context,
	t *threadState,
	origPrompt string,
	origAttachments []PromptAttachment,
	hadSideEffect bool,
) (shouldAutoRetry bool, cancelled bool, err error) {
	t.transcript.FlushAssistant()

	t.mu.Lock()
	oldAccount := t.boundAccount
	if t.turnCancelled || s.isClosed() {
		t.mu.Unlock()
		return false, true, nil
	}
	t.mu.Unlock()

	// Hold swapMu strictly for policy check + agy-swap rotation + marking sibling threads.
	// Never invoke EventSink or worker reloads while holding swapMu.
	s.swapMu.Lock()
	s.mu.RLock()
	currentActive := s.activeAccount
	s.mu.RUnlock()

	var (
		newAccount string
		latestSnap *swap.Snapshot
	)
	if currentActive != "" && oldAccount != "" && currentActive != oldAccount {
		// Another concurrent thread already rotated accounts; reuse without calling Next or tripping circuit breaker.
		newAccount = currentActive
	} else {
		snap, snapErr := s.swapper.GetSnapshot(ctx)
		if snapErr != nil {
			s.swapMu.Unlock()
			return false, false, fmt.Errorf("acp: quota exhausted and agy-swap snapshot failed: %w", snapErr)
		}
		snapActive := strings.TrimSpace(snap.ActiveEmail)
		if snapActive != "" && oldAccount != "" && snapActive != oldAccount {
			// Active account already moved away from oldAccount; reuse without checking CircuitOpen or calling Next.
			newAccount = snapActive
			snapCopy := snap
			latestSnap = &snapCopy
		} else {
			if snap.AutoSwap.CircuitOpen {
				s.swapMu.Unlock()
				reason := strings.TrimSpace(snap.AutoSwap.CircuitReason)
				if reason == "" {
					reason = "circuit breaker open"
				}
				return false, false, fmt.Errorf("acp: quota exhausted and agy-swap circuit open (%s)", reason)
			}
			if snap.AutoSwap.Mode != "" && !snap.AutoSwap.Enabled {
				s.swapMu.Unlock()
				return false, false, errors.New("acp: quota exhausted and agy-swap auto-swap is disabled")
			}

			nextSnap, nextErr := s.swapper.Next(ctx)
			if nextErr != nil {
				s.swapMu.Unlock()
				return false, false, fmt.Errorf("acp: quota exhausted and swapper.Next failed: %w", nextErr)
			}
			newAccount = strings.TrimSpace(nextSnap.ActiveEmail)
			snapCopy := nextSnap
			latestSnap = &snapCopy
		}
	}

	s.mu.Lock()
	if newAccount != "" {
		s.activeAccount = newAccount
	}
	siblings := make([]*threadState, 0, len(s.threads))
	for _, other := range s.threads {
		if other != t {
			siblings = append(siblings, other)
		}
	}
	s.mu.Unlock()

	for _, other := range siblings {
		other.mu.Lock()
		if other.status != StatusClosed {
			other.reloadBeforeNextTurn = true
			other.targetAccount = newAccount
		}
		other.mu.Unlock()
	}
	s.swapMu.Unlock()

	// Re-check cancellation after swap rotation before reloading or emitting notices.
	t.mu.Lock()
	if t.turnCancelled || s.isClosed() {
		t.mu.Unlock()
		return false, true, nil
	}
	t.mu.Unlock()

	s.emitJSON(t, EventSwapNotice, map[string]any{
		"status":       "swapping",
		"reason":       "quota_exhausted",
		"from_account": oldAccount,
	})

	// Restart the affected thread's worker on the new account.
	t.opMu.Lock()
	handoff, cfgOpts, reloadErr := s.reloadThreadWorkerLocked(ctx, t, newAccount)
	t.opMu.Unlock()

	// Propagate swap to siblings (reload idle siblings immediately, keep running siblings deferred).
	if len(siblings) > 0 && !s.isClosed() {
		_ = s.propagateAccountSwap(ctx, siblings, newAccount, "quota_exhausted")
	}

	if reloadErr != nil {
		t.mu.Lock()
		isCancelled := t.turnCancelled || s.isClosed()
		t.mu.Unlock()
		if isCancelled {
			return false, true, nil
		}
		return false, false, fmt.Errorf("acp: restart worker after swap to %s: %w", newAccount, reloadErr)
	}

	if len(cfgOpts) > 0 {
		s.emitJSON(t, EventConfigOptions, map[string]any{"config_options": cfgOpts})
	}

	t.mu.Lock()
	newConvID := t.conversationID
	t.mu.Unlock()

	s.emitJSON(t, EventSwapNotice, map[string]any{
		"status":          "swapped",
		"reason":          "quota_exhausted",
		"from_account":    oldAccount,
		"account":         newAccount,
		"handoff":         handoff,
		"thread_id":       t.threadID,
		"conversation_id": newConvID,
	})
	if latestSnap != nil {
		s.notifySwapUpdated(*latestSnap)
	}

	// Re-check cancellation right before auto-retry or pausing for confirmation.
	t.mu.Lock()
	if t.turnCancelled || s.isClosed() {
		t.mu.Unlock()
		return false, true, nil
	}
	if !hadSideEffect {
		t.hadSideEffectTools = false
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()
		return true, false, nil
	}

	// Side-effecting tool already ran in the failed turn: clear stale steers and pause for user confirmation.
	if t.activePrompts > 0 {
		t.activePrompts--
	}
	t.pendingSteers = nil
	t.status = StatusWaitingSwapConfirm
	t.pendingSwapRetry = &pendingSwapRetry{
		account:     newAccount,
		handoff:     handoff,
		origPrompt:  origPrompt,
		attachments: origAttachments,
	}
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	s.emitJSON(t, EventSwapRetryConfirm, map[string]any{
		"account": newAccount,
		"handoff": handoff,
		"prompt":  origPrompt,
		"message": swapRetryConfirmMessage,
	})
	return false, false, nil
}

// reloadThreadWorkerLocked closes t's current worker, spawns a fresh worker for newAccount,
// tries session/load (and session/resume if advertised) while suppressing historical replay
// side effects, and falls back to session/new + clean-summary handoff stitched under the same
// ThreadID when cross-account load fails. Caller must hold t.opMu; EventSink is never called here.
func (s *Supervisor) reloadThreadWorkerLocked(ctx context.Context, t *threadState, newAccount string) (string, []ConfigOption, error) {
	t.mu.Lock()
	oldWorker := t.worker
	oldConvID := t.conversationID
	projPath := t.projectPath
	model := t.model
	effort := t.effort
	mode := t.mode
	t.worker = nil
	t.replayingHistory = true
	t.mu.Unlock()

	defer func() {
		t.mu.Lock()
		t.replayingHistory = false
		t.mu.Unlock()
	}()

	if oldWorker != nil {
		_ = oldWorker.Close()
	}

	newWorker, err := s.spawnAndInitWorker(ctx, t)
	if err != nil {
		return "", nil, err
	}

	handoff := "resumed"
	newConvID := oldConvID
	var configOpts []ConfigOption

	if oldConvID != "" {
		loadRes, loadErr := s.loadOrResumeOnWorker(ctx, newWorker, oldConvID, projPath)
		if loadErr == nil {
			if loadRes.SessionID != "" {
				newConvID = loadRes.SessionID
			}
			configOpts = loadRes.ConfigOptions
		} else {
			// Cross-account session/load failed: stitch a fresh ACP conversation under the same ThreadID.
			newRes, newErr := newWorker.SessionNew(ctx, projPath)
			if newErr != nil {
				_ = newWorker.Close()
				return "", nil, fmt.Errorf("acp: fallback session/new after load failure (%v): %w", loadErr, newErr)
			}
			if strings.TrimSpace(newRes.SessionID) == "" {
				_ = newWorker.Close()
				return "", nil, errors.New("acp: fallback session/new returned empty sessionId")
			}
			newConvID = newRes.SessionID
			configOpts = newRes.ConfigOptions
			handoff = "clean-summary"
		}
	} else {
		newRes, newErr := newWorker.SessionNew(ctx, projPath)
		if newErr != nil {
			_ = newWorker.Close()
			return "", nil, fmt.Errorf("acp: session/new on reload: %w", newErr)
		}
		newConvID = newRes.SessionID
		configOpts = newRes.ConfigOptions
		handoff = "clean-summary"
	}

	var summary string
	if handoff == "clean-summary" {
		summary = t.transcript.BuildCleanSummary(defaultCleanMaxChars)
	}

	t.mu.Lock()
	if t.status == StatusClosed || s.isClosed() {
		t.replayingHistory = false
		t.mu.Unlock()
		_ = newWorker.Close()
		return "", nil, ErrSupervisorClosed
	}
	t.worker = newWorker
	t.replayingHistory = false
	t.conversationID = newConvID
	if newAccount != "" {
		t.boundAccount = newAccount
	}
	t.reloadBeforeNextTurn = false
	t.targetAccount = ""
	if summary != "" {
		t.pendingHandoffSummary = summary
	}
	if len(configOpts) > 0 {
		t.applyConfigOptionsLocked(configOpts)
	}
	t.updatedAt = time.Now().UTC()
	t.mu.Unlock()

	if updatedOpts := s.applyInitialConfigNoEmit(ctx, t, model, effort, mode); len(updatedOpts) > 0 {
		configOpts = updatedOpts
	}
	return handoff, configOpts, nil
}

// -----------------------------------------------------------------------------
// Worker Setup & Incoming Protocol Translation
// -----------------------------------------------------------------------------

func (s *Supervisor) spawnAndInitWorker(ctx context.Context, t *threadState) (*worker, error) {
	initCtx, cancel := context.WithTimeout(ctx, workerInitTimeout)
	defer cancel()

	proc, err := s.factory.Spawn(initCtx, t.projectPath)
	if err != nil {
		return nil, fmt.Errorf("acp: spawn worker: %w", err)
	}

	var w *worker
	w = newWorker(
		proc,
		func(method string, params json.RawMessage) {
			s.handleWorkerNotification(t, w, method, params)
		},
		func(id json.RawMessage, method string, params json.RawMessage) {
			s.handleWorkerRequest(t, w, id, method, params)
		},
		func(_ error) {
			s.handleWorkerExit(t, w)
		},
	)

	initRes, err := w.Initialize(initCtx)
	if err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("acp: initialize: %w", err)
	}

	if methodID := selectAuthMethod(initRes.AuthMethods); methodID != "" {
		if authErr := w.Authenticate(initCtx, methodID); authErr != nil && !IsMethodNotFound(authErr) {
			_ = w.Close()
			return nil, fmt.Errorf("acp: authenticate (%s): %w", methodID, authErr)
		}
	}

	return w, nil
}

func (s *Supervisor) spawnDiscoveryWorker(ctx context.Context) (*worker, error) {
	initCtx, cancel := context.WithTimeout(ctx, workerInitTimeout)
	defer cancel()

	proc, err := s.factory.Spawn(initCtx, "")
	if err != nil {
		return nil, err
	}
	w := newWorker(proc, nil, nil, nil)
	initRes, err := w.Initialize(initCtx)
	if err != nil {
		_ = w.Close()
		return nil, err
	}
	if methodID := selectAuthMethod(initRes.AuthMethods); methodID != "" {
		if authErr := w.Authenticate(initCtx, methodID); authErr != nil && !IsMethodNotFound(authErr) {
			_ = w.Close()
			return nil, authErr
		}
	}
	return w, nil
}

func (s *Supervisor) handleWorkerExit(t *threadState, exited *worker) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, p := range t.pendingPerms {
		if p.worker == exited {
			delete(t.pendingPerms, id)
		}
	}
	for id, q := range t.pendingQuestions {
		if q.worker == exited {
			delete(t.pendingQuestions, id)
		}
	}
}

func (s *Supervisor) loadOrResumeOnWorker(ctx context.Context, w *worker, convID, projectPath string) (SessionLoadResult, error) {
	caps := w.Capabilities()
	var loadErr error
	if caps.SupportsLoad() {
		var loadRes SessionLoadResult
		loadRes, loadErr = w.SessionLoad(ctx, convID, projectPath)
		if loadErr == nil {
			return loadRes, nil
		}
	}
	if caps.SupportsResume() {
		resRes, resErr := w.SessionResume(ctx, convID, projectPath)
		if resErr == nil {
			return resRes, nil
		}
		if loadErr != nil {
			return SessionLoadResult{}, fmt.Errorf("session/load (%v) and session/resume (%w) failed", loadErr, resErr)
		}
		return SessionLoadResult{}, fmt.Errorf("session/resume failed: %w", resErr)
	}
	if loadErr != nil {
		return SessionLoadResult{}, loadErr
	}
	return SessionLoadResult{}, errors.New("acp: agent supports neither session/load nor session/resume")
}

func (t *threadState) acceptsNotificationLocked(w *worker) (capturing bool, ok bool) {
	if t.status == StatusClosed || t.replayingHistory {
		return false, false
	}
	if t.capturingHistory {
		return true, t.loadingWorker == w
	}
	return false, t.worker == w
}

func (s *Supervisor) handleWorkerNotification(t *threadState, w *worker, method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	// Ignore notifications from closed threads, suppressed reloads, or unattached workers.
	t.mu.Lock()
	capturing, ok := t.acceptsNotificationLocked(w)
	t.mu.Unlock()
	if !ok {
		return
	}

	var updParams SessionUpdateParams
	if err := json.Unmarshal(params, &updParams); err != nil {
		return
	}
	if len(updParams.Update) == 0 {
		return
	}

	var envelope struct {
		SessionUpdate     string          `json:"sessionUpdate"`
		Type              string          `json:"type"`
		Text              string          `json:"text"`
		Delta             string          `json:"delta"`
		Title             string          `json:"title"`
		Name              string          `json:"name"`
		Kind              string          `json:"kind"`
		ToolCallID        string          `json:"toolCallId"`
		ToolCallIDSnake   string          `json:"tool_call_id"`
		Status            string          `json:"status"`
		CurrentModeID     string          `json:"currentModeId"`
		Content           json.RawMessage `json:"content"`
		RawInput          json.RawMessage `json:"rawInput"`
		Input             json.RawMessage `json:"input"`
		Args              json.RawMessage `json:"args"`
		RawOutput         json.RawMessage `json:"rawOutput"`
		Output            json.RawMessage `json:"output"`
		ConfigOptions     []ConfigOption  `json:"configOptions"`
		AvailableCommands json.RawMessage `json:"availableCommands"`
		Entries           json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(updParams.Update, &envelope); err != nil {
		return
	}

	disc := envelope.SessionUpdate
	if disc == "" {
		disc = envelope.Type
	}

	switch disc {
	case "user_message_chunk", EventUserMessage:
		txt := extractUpdateText(envelope.Content, envelope.Text, envelope.Delta)
		if txt == "" {
			return
		}
		if capturing {
			t.transcript.AppendUserDelta(txt)
		} else {
			t.transcript.RecordUser(txt)
		}
		s.recordTextEvent(t, capturing, EventUserMessage, txt)

	case "agent_message_chunk", EventTextDelta:
		txt := extractUpdateText(envelope.Content, envelope.Text, envelope.Delta)
		t.transcript.AppendAssistantDelta(txt)
		s.recordTextEvent(t, capturing, EventTextDelta, txt)

	case "agent_thought_chunk", EventThoughtDelta:
		txt := extractUpdateText(envelope.Content, envelope.Text, envelope.Delta)
		s.recordTextEvent(t, capturing, EventThoughtDelta, txt)

	case "tool_call":
		t.mu.Lock()
		capturing, ok = t.acceptsNotificationLocked(w)
		if !ok {
			t.mu.Unlock()
			return
		}
		if !capturing {
			t.hadSideEffectTools = true
		}
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()

		title := strings.TrimSpace(envelope.Title)
		if title == "" {
			title = strings.TrimSpace(envelope.Name)
		}
		t.transcript.RecordTool(title, envelope.Kind)

		toolCallID := strings.TrimSpace(envelope.ToolCallID)
		if toolCallID == "" {
			toolCallID = strings.TrimSpace(envelope.ToolCallIDSnake)
		}
		normalizedPayload := normalizeToolCallPayload(updParams.Update, title, toolCallID, envelope.RawInput, envelope.Input, envelope.Args)
		s.recordRaw(t, capturing, EventToolCall, normalizedPayload)
		s.emitInlineDiffsFromContent(t, capturing, envelope.Content)

		if capturing && (isTerminalToolStatus(envelope.Status) || hasNonEmptyJSONValue(envelope.RawOutput) || hasNonEmptyJSONValue(envelope.Output) || hasNonEmptyJSONValue(envelope.Content)) {
			status := strings.TrimSpace(envelope.Status)
			if status == "" {
				status = "completed"
			}
			cappedOut := extractAndCapToolOutput(envelope.RawOutput, envelope.Output, envelope.Content, maxHistoricalToolOutputBytes)
			resPayload := map[string]any{
				"status": status,
				"output": cappedOut,
			}
			if toolCallID != "" {
				resPayload["tool_call_id"] = toolCallID
				resPayload["toolCallId"] = toolCallID
			}
			if cappedOut != "" {
				resPayload["rawOutput"] = cappedOut
			}
			s.recordJSON(t, true, EventToolResult, resPayload)
		}

	case "tool_call_update", EventToolResult:
		t.mu.Lock()
		capturing, ok = t.acceptsNotificationLocked(w)
		if !ok {
			t.mu.Unlock()
			return
		}
		if !capturing {
			t.hadSideEffectTools = true
		}
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()

		payload := updParams.Update
		if capturing {
			payload = capHistoricalToolResultPayload(updParams.Update, maxHistoricalToolOutputBytes)
		}
		s.recordRaw(t, capturing, EventToolResult, payload)
		s.emitInlineDiffsFromContent(t, capturing, envelope.Content)

	case "diff", EventDiffInline:
		t.mu.Lock()
		capturing, ok = t.acceptsNotificationLocked(w)
		if !ok {
			t.mu.Unlock()
			return
		}
		if !capturing {
			t.hadSideEffectTools = true
		}
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()
		s.recordRaw(t, capturing, EventDiffInline, updParams.Update)

	case "available_commands_update", EventSlashCommands:
		s.recordRaw(t, capturing, EventSlashCommands, updParams.Update)

	case "session_info_update", EventTitleUpdated:
		if trimmed := strings.TrimSpace(envelope.Title); trimmed != "" {
			t.mu.Lock()
			capturing, ok = t.acceptsNotificationLocked(w)
			if !ok {
				t.mu.Unlock()
				return
			}
			t.title = trimmed
			t.updatedAt = time.Now().UTC()
			t.mu.Unlock()
			s.recordJSON(t, capturing, EventTitleUpdated, map[string]any{"title": trimmed})
		}

	case "config_option_update", "current_mode_update", EventConfigOptions:
		t.mu.Lock()
		capturing, ok = t.acceptsNotificationLocked(w)
		if !ok {
			t.mu.Unlock()
			return
		}
		if len(envelope.ConfigOptions) > 0 {
			t.applyConfigOptionsLocked(envelope.ConfigOptions)
		}
		if envelope.CurrentModeID != "" {
			t.mode = envelope.CurrentModeID
		}
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()
		s.recordRaw(t, capturing, EventConfigOptions, updParams.Update)

	case "plan":
		s.recordJSON(t, capturing, EventThoughtDelta, map[string]any{
			"plan": envelope.Entries,
			"text": string(envelope.Entries),
		})
	}
}

func (s *Supervisor) handleWorkerRequest(t *threadState, w *worker, rpcID json.RawMessage, method string, params json.RawMessage) {
	t.mu.Lock()
	if t.status == StatusClosed || t.replayingHistory || t.capturingHistory || t.worker != w {
		t.mu.Unlock()
		replyStaleWorkerRequest(w, rpcID, method)
		return
	}
	t.mu.Unlock()

	switch method {
	case "session/request_permission":
		var req RequestPermissionParams
		if err := json.Unmarshal(params, &req); err != nil {
			_ = w.SendResponse(rpcID, nil, &RPCError{Code: -32602, Message: "invalid permission params"})
			return
		}
		reqID := fmt.Sprintf("perm-%d", s.reqSeq.Add(1))

		t.mu.Lock()
		if t.status == StatusClosed || t.replayingHistory || t.capturingHistory || t.worker != w {
			t.mu.Unlock()
			replyStaleWorkerRequest(w, rpcID, method)
			return
		}
		t.hadSideEffectTools = true
		t.status = StatusWaitingPermission
		t.pendingPerms[reqID] = &pendingPermission{
			requestID: reqID,
			rpcID:     rpcID,
			worker:    w,
			options:   req.Options,
		}
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()

		s.emitJSON(t, EventPermissionReq, map[string]any{
			"request_id": reqID,
			"tool_call":  req.ToolCall,
			"options":    req.Options,
		})

	case "elicitation/create", "session/request_question", "session/question", "session/elicitation":
		var req ElicitationRequestParams
		_ = json.Unmarshal(params, &req)
		reqID := fmt.Sprintf("q-%d", s.reqSeq.Add(1))

		t.mu.Lock()
		if t.status == StatusClosed || t.replayingHistory || t.capturingHistory || t.worker != w {
			t.mu.Unlock()
			replyStaleWorkerRequest(w, rpcID, method)
			return
		}
		t.status = StatusWaitingQuestion
		t.pendingQuestions[reqID] = &pendingQuestion{
			requestID: reqID,
			rpcID:     rpcID,
			method:    method,
			worker:    w,
		}
		t.updatedAt = time.Now().UTC()
		t.mu.Unlock()

		msg := req.Message
		if msg == "" {
			msg = req.Question
		}
		s.emitJSON(t, EventQuestionReq, map[string]any{
			"request_id":       reqID,
			"method":           method,
			"message":          msg,
			"requested_schema": req.RequestedSchema,
			"options":          req.Options,
		})

	default:
		_ = w.SendResponse(rpcID, nil, &RPCError{
			Code:    -32601,
			Message: "unsupported client method: " + method,
		})
	}
}

func replyStaleWorkerRequest(w *worker, rpcID json.RawMessage, method string) {
	switch method {
	case "session/request_permission":
		_ = w.SendResponse(rpcID, map[string]any{
			"outcome": map[string]any{"outcome": "cancelled"},
		}, nil)
	case "elicitation/create":
		_ = w.SendResponse(rpcID, map[string]any{"action": "cancel"}, nil)
	default:
		_ = w.SendResponse(rpcID, nil, &RPCError{
			Code:    -32800,
			Message: "session closed or worker replaced",
		})
	}
}

func (s *Supervisor) emitInlineDiffsFromContent(t *threadState, capturing bool, raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return
	}
	for _, item := range items {
		var hdr struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(item, &hdr); err == nil && hdr.Type == "diff" {
			s.recordRaw(t, capturing, EventDiffInline, item)
		}
	}
}

// -----------------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------------

func (s *Supervisor) newThreadState(threadID, convID, projectPath, account, model, effort, mode string) *threadState {
	return &threadState{
		threadID:         threadID,
		conversationID:   convID,
		projectPath:      projectPath,
		status:           StatusIdle,
		boundAccount:     account,
		model:            model,
		effort:           effort,
		mode:             mode,
		updatedAt:        time.Now().UTC(),
		pendingPerms:     make(map[string]*pendingPermission),
		pendingQuestions: make(map[string]*pendingQuestion),
		ring:             newEventRingBuffer(RingBufferCapacity),
		transcript:       &transcriptBuffer{},
	}
}

func (s *Supervisor) isClosed() bool {
	return s.closed.Load()
}

func (s *Supervisor) getThread(threadID string) (*threadState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.threads[threadID]
	return t, ok
}

func (s *Supervisor) findThreadByConversationOrIDLocked(id string) *threadState {
	if t, ok := s.threads[id]; ok {
		return t
	}
	for _, t := range s.threads {
		t.mu.Lock()
		match := t.conversationID == id
		t.mu.Unlock()
		if match {
			return t
		}
	}
	return nil
}

func (s *Supervisor) validateProjectPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if s.ws != nil {
		return s.ws.ValidatePath(trimmed)
	}
	if trimmed == "" {
		return "", errors.New("acp: project path must not be empty")
	}
	return filepath.Clean(trimmed), nil
}

func (s *Supervisor) resolveActiveAccount(ctx context.Context) string {
	s.mu.RLock()
	acct := s.activeAccount
	s.mu.RUnlock()
	if acct != "" || s.swapper == nil {
		return acct
	}
	snap, err := s.swapper.GetSnapshot(ctx)
	if err != nil || strings.TrimSpace(snap.ActiveEmail) == "" {
		return acct
	}
	s.mu.Lock()
	if s.activeAccount == "" {
		s.activeAccount = strings.TrimSpace(snap.ActiveEmail)
	}
	acct = s.activeAccount
	s.mu.Unlock()
	return acct
}

func (s *Supervisor) prepareAttachmentBlocks(threadID, projectPath string, attachments []PromptAttachment) ([]ContentBlock, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	blocks := make([]ContentBlock, 0, len(attachments))
	for i, att := range attachments {
		name := strings.TrimSpace(att.Name)
		if name == "" {
			name = fmt.Sprintf("attachment-%d", i+1)
		}
		mimeType := strings.TrimSpace(att.MimeType)

		if len(att.Data) > 0 {
			if mimeType == "" {
				mimeType = http.DetectContentType(att.Data)
			}
			var savedPath string
			if s.ws != nil {
				var err error
				savedPath, err = s.ws.SaveAttachment(threadID, name, att.Data)
				if err != nil {
					return nil, err
				}
			}

			isImage := strings.EqualFold(att.Kind, "image") || strings.HasPrefix(strings.ToLower(mimeType), "image/")
			if isImage {
				blocks = append(blocks, ContentBlock{
					Type:     "image",
					Data:     base64.StdEncoding.EncodeToString(att.Data),
					MimeType: mimeType,
				})
				continue
			}

			uri := "file://" + savedPath
			if savedPath == "" {
				uri = "attachment://" + name
			}
			if len(att.Data) <= maxInlineTextBytes && utf8.Valid(att.Data) && !bytes.ContainsRune(att.Data, 0) {
				blocks = append(blocks, ContentBlock{
					Type: "resource",
					Resource: &EmbeddedResource{
						URI:      uri,
						MimeType: mimeType,
						Text:     string(att.Data),
					},
				})
			} else {
				blocks = append(blocks, ContentBlock{
					Type:     "resource_link",
					URI:      uri,
					Name:     name,
					MimeType: mimeType,
				})
			}
			continue
		}

		if strings.TrimSpace(att.Path) != "" {
			rawPath := strings.TrimSpace(att.Path)
			if strings.ContainsRune(rawPath, 0) {
				return nil, workspace.ErrPathOutsideWorkspace
			}
			isRel := !filepath.IsAbs(rawPath)
			candidate := rawPath
			if isRel {
				if strings.TrimSpace(projectPath) == "" {
					return nil, workspace.ErrPathOutsideWorkspace
				}
				candidate = filepath.Join(projectPath, rawPath)
			}
			resolved := candidate
			if s.ws != nil {
				var err error
				resolved, err = s.ws.ValidatePath(candidate)
				if err != nil {
					return nil, err
				}
				if isRel {
					resolvedProj, err := s.ws.ValidatePath(projectPath)
					if err != nil {
						return nil, err
					}
					if !isWithinProject(resolvedProj, resolved) {
						return nil, workspace.ErrPathOutsideWorkspace
					}
				}
			} else if isRel {
				cleanProj := filepath.Clean(projectPath)
				cleanCand := filepath.Clean(candidate)
				if !isWithinProject(cleanProj, cleanCand) {
					return nil, workspace.ErrPathOutsideWorkspace
				}
				resolved = cleanCand
			}
			blocks = append(blocks, ContentBlock{
				Type:     "resource_link",
				URI:      "file://" + resolved,
				Name:     filepath.Base(resolved),
				MimeType: mimeType,
			})
		}
	}
	return blocks, nil
}

func isWithinProject(projectRoot, candidate string) bool {
	rel, err := filepath.Rel(projectRoot, candidate)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func assemblePromptBlocks(handoffSummary, text string, attBlocks []ContentBlock) []ContentBlock {
	blocks := make([]ContentBlock, 0, len(attBlocks)+2)
	if strings.TrimSpace(handoffSummary) != "" {
		blocks = append(blocks, ContentBlock{
			Type: "text",
			Text: handoffSummary,
		})
	}
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, ContentBlock{
			Type: "text",
			Text: text,
		})
	}
	blocks = append(blocks, attBlocks...)
	return blocks
}

func (s *Supervisor) applyInitialConfigNoEmit(ctx context.Context, t *threadState, model, effort, mode string) []ConfigOption {
	var latest []ConfigOption
	if model != "" {
		if opts, err := s.setConfigOptionNoEmit(ctx, t, "model", model); err == nil && len(opts) > 0 {
			latest = opts
		}
	}
	if effort != "" {
		if opts, err := s.setConfigOptionNoEmit(ctx, t, "effort", effort); err == nil && len(opts) > 0 {
			latest = opts
		}
	}
	if mode != "" {
		if opts, err := s.setConfigOptionNoEmit(ctx, t, "mode", mode); err == nil && len(opts) > 0 {
			latest = opts
		}
	}
	return latest
}

func (t *threadState) applyConfigOptionsLocked(opts []ConfigOption) {
	t.configOptions = append([]ConfigOption(nil), opts...)
	for _, opt := range opts {
		if opt.CurrentValue == "" {
			continue
		}
		cat := strings.ToLower(opt.Category)
		id := strings.ToLower(opt.ID)
		switch {
		case cat == "model" || id == "model":
			t.model = opt.CurrentValue
		case cat == "thought_level" || cat == "reasoning_effort" || cat == "effort" ||
			strings.Contains(id, "effort") || strings.Contains(id, "thinking") || strings.Contains(id, "thought"):
			t.effort = opt.CurrentValue
		case cat == "mode" || id == "mode":
			t.mode = opt.CurrentValue
		}
	}
}

func (t *threadState) applySingleOptionLocked(requestedID, resolvedID, value string) {
	for _, key := range []string{strings.ToLower(requestedID), strings.ToLower(resolvedID)} {
		switch {
		case key == "model" || strings.Contains(key, "model"):
			t.model = value
			return
		case key == "effort" || key == "thought_level" || strings.Contains(key, "effort") || strings.Contains(key, "thinking") || strings.Contains(key, "thought"):
			t.effort = value
			return
		case key == "mode" || strings.Contains(key, "mode"):
			t.mode = value
			return
		}
	}
}

func resolveConfigOptionID(opts []ConfigOption, requested string) string {
	reqLower := strings.ToLower(strings.TrimSpace(requested))
	for _, opt := range opts {
		if strings.ToLower(opt.ID) == reqLower {
			return opt.ID
		}
	}
	for _, opt := range opts {
		cat := strings.ToLower(opt.Category)
		id := strings.ToLower(opt.ID)
		switch reqLower {
		case "model":
			if cat == "model" || strings.Contains(id, "model") {
				return opt.ID
			}
		case "effort", "thinking", "thinking_level", "thought_level", "reasoning_effort":
			if cat == "thought_level" || cat == "reasoning_effort" || cat == "effort" ||
				strings.Contains(id, "effort") || strings.Contains(id, "thinking") || strings.Contains(id, "thought") {
				return opt.ID
			}
		case "mode":
			if cat == "mode" || strings.Contains(id, "mode") {
				return opt.ID
			}
		}
	}
	return requested
}

func selectAuthMethod(methods []AuthMethod) string {
	if len(methods) == 0 {
		return ""
	}
	for _, m := range methods {
		if m.ID == "oauth-personal" {
			return m.ID
		}
	}
	return methods[0].ID
}

func extractUpdateText(content json.RawMessage, fallbackText, fallbackDelta string) string {
	if txt := extractContentText(content); txt != "" {
		return txt
	}
	if fallbackDelta != "" {
		return fallbackDelta
	}
	return fallbackText
}

func extractContentText(content json.RawMessage) string {
	trimmed := bytes.TrimSpace(content)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	case '{':
		var blk struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &blk); err == nil && blk.Text != "" {
			return blk.Text
		}
	case '[':
		var blocks []struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(trimmed, &blocks); err == nil {
			var sb strings.Builder
			for _, b := range blocks {
				if strings.EqualFold(b.Type, "diff") {
					continue
				}
				if b.Text != "" {
					sb.WriteString(b.Text)
				} else if len(b.Content) > 0 {
					sb.WriteString(extractContentText(b.Content))
				}
			}
			return sb.String()
		}
	}
	return ""
}

func isTerminalToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "error":
		return true
	default:
		return false
	}
}

func hasNonEmptyJSONValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch string(trimmed) {
	case "null", `""`, "{}", "[]":
		return false
	default:
		return true
	}
}

func normalizeToolCallPayload(raw json.RawMessage, resolvedTitle, resolvedToolCallID string, rawInput, input, args json.RawMessage) json.RawMessage {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	changed := false
	if !hasNonEmptyJSONValue(obj["title"]) && resolvedTitle != "" {
		if encoded, err := json.Marshal(resolvedTitle); err == nil {
			obj["title"] = encoded
			changed = true
		}
	}
	if !hasNonEmptyJSONValue(obj["rawInput"]) && !hasNonEmptyJSONValue(obj["input"]) && hasNonEmptyJSONValue(args) {
		obj["rawInput"] = args
		changed = true
	}
	if !hasNonEmptyJSONValue(obj["toolCallId"]) && resolvedToolCallID != "" {
		if encoded, err := json.Marshal(resolvedToolCallID); err == nil {
			obj["toolCallId"] = encoded
			changed = true
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return encoded
}

func extractAndCapToolOutput(rawOutput, output, content json.RawMessage, maxBytes int) string {
	var out string
	for _, cand := range []json.RawMessage{rawOutput, output} {
		trimmed := bytes.TrimSpace(cand)
		if !hasNonEmptyJSONValue(trimmed) {
			continue
		}
		if trimmed[0] == '"' {
			var s string
			if err := json.Unmarshal(trimmed, &s); err == nil {
				out = s
				break
			}
		}
		out = string(trimmed)
		break
	}
	if out == "" {
		if txt := extractContentText(content); txt != "" {
			out = txt
		} else if hasNonEmptyJSONValue(content) {
			out = string(bytes.TrimSpace(content))
		}
	}
	return truncateBytesUTF8(out, maxBytes)
}

func capHistoricalToolResultPayload(raw json.RawMessage, maxBytes int) json.RawMessage {
	if len(raw) <= maxBytes {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	changed := false
	for _, key := range []string{"rawOutput", "output"} {
		if val, ok := obj[key]; ok && len(val) > maxBytes {
			capped := extractAndCapToolOutput(val, nil, nil, maxBytes)
			if encoded, err := json.Marshal(capped); err == nil {
				obj[key] = encoded
				changed = true
			}
		}
	}
	if val, ok := obj["content"]; ok && len(val) > maxBytes {
		capped := truncateBytesUTF8(extractAndCapToolOutput(nil, nil, val, maxBytes), maxBytes)
		if encoded, err := json.Marshal(capped); err == nil {
			obj["content"] = encoded
			changed = true
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return encoded
}

func truncateBytesUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		limit := maxBytes
		for limit > 0 && !utf8.RuneStart(s[limit]) {
			limit--
		}
		return s[:limit]
	}
	limit := maxBytes - len(ellipsis)
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit] + ellipsis
}

func buildPermissionOutcome(decision string, options []PermissionOption) map[string]any {
	findByKind := func(kinds ...string) (string, bool) {
		for _, want := range kinds {
			for _, opt := range options {
				if strings.EqualFold(opt.Kind, want) {
					return opt.OptionID, true
				}
			}
		}
		return "", false
	}

	switch decision {
	case PermissionAllowOnce:
		if id, ok := findByKind("allow_once"); ok {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": "selected", "optionId": "allow_once"}
	case PermissionAllowSession:
		if id, ok := findByKind("allow_always", "allow_session"); ok {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": "selected", "optionId": "allow_always"}
	case PermissionDeny:
		if id, ok := findByKind("reject_once", "reject_always", "deny"); ok {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": "cancelled"}
	default:
		return map[string]any{"outcome": "cancelled"}
	}
}

func buildQuestionResponse(method string, answer json.RawMessage) any {
	trimmed := bytes.TrimSpace(answer)
	if method == "elicitation/create" {
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(trimmed, &obj); err == nil {
				if _, hasAction := obj["action"]; hasAction {
					return json.RawMessage(trimmed)
				}
			}
		}
		if len(trimmed) == 0 {
			trimmed = json.RawMessage(`{}`)
		}
		return map[string]any{
			"action":  "accept",
			"content": json.RawMessage(trimmed),
		}
	}

	if len(trimmed) > 0 && trimmed[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			if _, hasAnswer := obj["answer"]; hasAnswer {
				return json.RawMessage(trimmed)
			}
		}
	}
	if len(trimmed) == 0 {
		trimmed = json.RawMessage(`null`)
	}
	return map[string]any{"answer": json.RawMessage(trimmed)}
}

func (s *Supervisor) emitJSON(t *threadState, kind string, payload any) {
	s.recordJSON(t, false, kind, payload)
}

func (s *Supervisor) emitRaw(t *threadState, kind string, payload json.RawMessage) {
	s.recordRaw(t, false, kind, payload)
}

func (s *Supervisor) recordJSON(t *threadState, capturing bool, kind string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.recordRaw(t, capturing, kind, raw)
}

func (s *Supervisor) recordTextEvent(t *threadState, capturing bool, kind, text string) {
	raw, err := json.Marshal(map[string]any{"delta": text, "text": text})
	if err != nil {
		return
	}
	t.mu.Lock()
	sessionID := t.conversationID
	threadID := t.threadID
	t.mu.Unlock()

	ev := SessionEvent{
		SessionID: sessionID,
		ThreadID:  threadID,
		Timestamp: time.Now().UTC(),
		Kind:      kind,
		Payload:   raw,
	}
	if capturing {
		t.ring.AppendOrCoalesceText(ev, text)
		return
	}
	stored := t.ring.Append(ev)
	if s.sink != nil {
		s.sink(stored)
	}
}

func (s *Supervisor) recordRaw(t *threadState, capturing bool, kind string, payload json.RawMessage) {
	if len(bytes.TrimSpace(payload)) == 0 {
		payload = json.RawMessage(`{}`)
	}
	t.mu.Lock()
	sessionID := t.conversationID
	threadID := t.threadID
	t.mu.Unlock()

	ev := t.ring.Append(SessionEvent{
		SessionID: sessionID,
		ThreadID:  threadID,
		Timestamp: time.Now().UTC(),
		Kind:      kind,
		Payload:   payload,
	})
	if !capturing && s.sink != nil {
		s.sink(ev)
	}
}

func newThreadID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("thr-%d", time.Now().UnixNano())
	}
	return "thr-" + hex.EncodeToString(b[:])
}
