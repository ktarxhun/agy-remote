// Package acp supervises official `agy acp` stdio subprocesses using ACP JSON-RPC v1,
// translates protocol updates into typed SessionEvents buffered in a per-thread ring buffer,
// and coordinates quota-recovery account swaps safely with agy-swap.
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"agyremote/daemon/internal/swap"
)

const (
	// ClientName identifies AgyRemote honestly during ACP initialize.
	ClientName = "AgyRemote"
	// ClientVersion is the ACP client version reported during initialize.
	ClientVersion = "1.0.0"
	// ProtocolVersion is the ACP JSON-RPC protocol version spoken by this package.
	ProtocolVersion = 1
	// RingBufferCapacity is the number of recent events retained per thread for replay.
	RingBufferCapacity = 4096
)

// Event kind constants emitted in SessionEvent.Kind.
const (
	EventUserMessage      = "user_message"
	EventTextDelta        = "text_delta"
	EventThoughtDelta     = "thought_delta"
	EventToolCall         = "tool_call"
	EventToolResult       = "tool_result"
	EventDiffInline       = "diff_inline"
	EventPermissionReq    = "permission_request"
	EventQuestionReq      = "question_request"
	EventTurnDone         = "turn_done"
	EventTurnError        = "turn_error"
	EventSwapNotice       = "swap_notice"
	EventSwapRetryConfirm = "swap_retry_confirm"
	EventSlashCommands    = "slash_commands"
	EventTitleUpdated     = "title_updated"
	EventConfigOptions    = "config_options"
)

// Session status constants reported in SessionSummary.Status.
const (
	StatusIdle               = "idle"
	StatusRunning            = "running"
	StatusWaitingPermission  = "waiting_permission"
	StatusWaitingQuestion    = "waiting_question"
	StatusWaitingSwapConfirm = "waiting_swap_confirm"
	StatusClosed             = "closed"
)

// Permission decision constants accepted by RespondPermission.
const (
	PermissionAllowOnce    = "allow_once"
	PermissionAllowSession = "allow_session"
	PermissionDeny         = "deny"
)

var (
	// ErrSessionNotFound is returned when an operation references an unknown threadID.
	ErrSessionNotFound = errors.New("acp: session not found")
	// ErrPermissionNotFound is returned when RespondPermission references an unknown requestID.
	ErrPermissionNotFound = errors.New("acp: permission request not found")
	// ErrQuestionNotFound is returned when RespondQuestion references an unknown requestID.
	ErrQuestionNotFound = errors.New("acp: question request not found")
	// ErrInvalidDecision is returned when RespondPermission receives an unsupported decision.
	ErrInvalidDecision = errors.New("acp: invalid permission decision")
	// ErrInvalidAnswer is returned when RespondQuestion receives malformed JSON.
	ErrInvalidAnswer = errors.New("acp: invalid question answer json")
	// ErrNoPendingSwapRetry is returned when ConfirmSwapRetry is called with no pending confirmation.
	ErrNoPendingSwapRetry = errors.New("acp: no pending swap retry confirmation")
	// ErrWaitingSwapConfirm is returned when SendPrompt is called while awaiting swap retry confirmation.
	ErrWaitingSwapConfirm = errors.New("acp: session is waiting for swap retry confirmation")
	// ErrSwapperUnavailable is returned when a swap is requested without a configured Swapper.
	ErrSwapperUnavailable = errors.New("acp: swapper not configured")
	// ErrWorkerClosed is returned when an RPC fails because the ACP worker process closed.
	ErrWorkerClosed = errors.New("acp: worker process closed")
	// ErrSupervisorClosed is returned when operations are attempted on a closed Supervisor.
	ErrSupervisorClosed = errors.New("acp: supervisor closed")
	// ErrEmptyPrompt is returned when SendPrompt has neither text nor attachments.
	ErrEmptyPrompt = errors.New("acp: prompt text and attachments are both empty")
	// ErrInvalidConversationID is returned when ResumeSession receives an empty conversation ID.
	ErrInvalidConversationID = errors.New("acp: conversation id must not be empty")
)

// Swapper abstracts agy-swap account snapshot and rotation operations.
// It matches *swap.Client verbatim.
type Swapper interface {
	GetSnapshot(ctx context.Context) (swap.Snapshot, error)
	Next(ctx context.Context) (swap.Snapshot, error)
	Switch(ctx context.Context, account string) (swap.Snapshot, error)
}

var (
	_ Swapper       = (*swap.Client)(nil)
	_ WorkerFactory = (*ProcessWorkerFactory)(nil)
)

// EventSink receives typed session events as they are emitted.
type EventSink func(event SessionEvent)

// WorkerProcess represents one running ACP stdio process (either a real
// `agy acp` subprocess or an in-memory pipe-backed fake ACP process in tests).
type WorkerProcess interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Close() error
}

// WorkerFactory spawns a new ACP stdio process rooted at projectPath.
type WorkerFactory interface {
	Spawn(ctx context.Context, projectPath string) (WorkerProcess, error)
}

// SessionEvent is a normalized, monotonically sequenced event emitted for a thread.
type SessionEvent struct {
	EventID   uint64          `json:"event_id"`
	SessionID string          `json:"session_id"`
	ThreadID  string          `json:"thread_id"`
	Timestamp time.Time       `json:"timestamp"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
}

// SessionSummary describes a supervised ACP thread or a historical ACP session.
type SessionSummary struct {
	ThreadID       string    `json:"thread_id"`
	ConversationID string    `json:"conversation_id"`
	ProjectPath    string    `json:"project_path"`
	Title          string    `json:"title"`
	Status         string    `json:"status"`
	BoundAccount   string    `json:"bound_account"`
	Model          string    `json:"model"`
	Effort         string    `json:"effort"`
	Mode           string    `json:"mode"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// PromptAttachment represents an image, file upload, or workspace file reference attached to a prompt.
type PromptAttachment struct {
	Kind     string `json:"kind,omitempty"`
	Name     string `json:"name,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Path     string `json:"path,omitempty"`
	Data     []byte `json:"data,omitempty"`
}

// RPCError represents a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if len(e.Data) > 0 && string(e.Data) != "null" {
		return fmt.Sprintf("acp rpc error %d: %s (%s)", e.Code, e.Message, strings.TrimSpace(string(e.Data)))
	}
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

// IsMethodNotFound reports whether err is a JSON-RPC -32601 method-not-found error.
func IsMethodNotFound(err error) bool {
	var rpcErr *RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == -32601
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// ClientInfo identifies the ACP client during initialize.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// AgentInfo identifies the ACP server returned from initialize.
type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// AuthMethod describes one authentication method advertised by initialize.
type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ClientCapabilities advertises client capabilities during initialize.
type ClientCapabilities struct {
	FS       *FSCapabilities `json:"fs,omitempty"`
	Terminal bool            `json:"terminal"`
}

// FSCapabilities describes client filesystem delegate capabilities.
type FSCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

// InitializeParams is the request body for ACP `initialize`.
type InitializeParams struct {
	ProtocolVersion    int                 `json:"protocolVersion"`
	ClientCapabilities *ClientCapabilities `json:"clientCapabilities,omitempty"`
	ClientInfo         ClientInfo          `json:"clientInfo"`
}

// PromptCapabilities describes prompt block types accepted by the ACP agent.
type PromptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

// SessionCapabilities describes optional session methods supported by the ACP agent.
type SessionCapabilities struct {
	Resume json.RawMessage `json:"resume,omitempty"`
	Close  json.RawMessage `json:"close,omitempty"`
	Load   json.RawMessage `json:"load,omitempty"`
	List   json.RawMessage `json:"list,omitempty"`
	Fork   json.RawMessage `json:"fork,omitempty"`
}

// AgentCapabilities captures both camelCase and snake_case ACP v1 capability fields
// returned by Antigravity ACP Server.
type AgentCapabilities struct {
	LoadSession         bool                 `json:"loadSession"`
	LoadSessionSnake    bool                 `json:"load_session"`
	PromptCapabilities  PromptCapabilities   `json:"promptCapabilities"`
	SessionCapabilities *SessionCapabilities `json:"sessionCapabilities,omitempty"`
	SessionCapsSnake    *SessionCapabilities `json:"session_capabilities,omitempty"`
}

// SupportsLoad reports whether the ACP agent supports `session/load`.
func (c AgentCapabilities) SupportsLoad() bool {
	if c.LoadSession || c.LoadSessionSnake {
		return true
	}
	if c.SessionCapabilities != nil && len(c.SessionCapabilities.Load) > 0 && string(c.SessionCapabilities.Load) != "null" {
		return true
	}
	if c.SessionCapsSnake != nil && len(c.SessionCapsSnake.Load) > 0 && string(c.SessionCapsSnake.Load) != "null" {
		return true
	}
	return false
}

// SupportsResume reports whether the ACP agent advertises `session/resume`.
func (c AgentCapabilities) SupportsResume() bool {
	if c.SessionCapabilities != nil && len(c.SessionCapabilities.Resume) > 0 && string(c.SessionCapabilities.Resume) != "null" {
		return true
	}
	if c.SessionCapsSnake != nil && len(c.SessionCapsSnake.Resume) > 0 && string(c.SessionCapsSnake.Resume) != "null" {
		return true
	}
	return false
}

// SupportsClose reports whether the ACP agent advertises `session/close`.
func (c AgentCapabilities) SupportsClose() bool {
	if c.SessionCapabilities != nil && len(c.SessionCapabilities.Close) > 0 && string(c.SessionCapabilities.Close) != "null" {
		return true
	}
	if c.SessionCapsSnake != nil && len(c.SessionCapsSnake.Close) > 0 && string(c.SessionCapsSnake.Close) != "null" {
		return true
	}
	return false
}

// SupportsList reports whether the ACP agent advertises `session/list`.
func (c AgentCapabilities) SupportsList() bool {
	if c.SessionCapabilities != nil && len(c.SessionCapabilities.List) > 0 && string(c.SessionCapabilities.List) != "null" {
		return true
	}
	if c.SessionCapsSnake != nil && len(c.SessionCapsSnake.List) > 0 && string(c.SessionCapsSnake.List) != "null" {
		return true
	}
	return false
}

// InitializeResult is the response body for ACP `initialize`.
type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AgentInfo         AgentInfo         `json:"agentInfo"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
}

// AuthenticateParams is the request body for ACP `authenticate`.
type AuthenticateParams struct {
	MethodID string `json:"methodId"`
}

// ConfigOptionChoice describes one selectable value inside a ConfigOption.
type ConfigOptionChoice struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ConfigOption represents an ACP session configuration option (model, effort, mode).
type ConfigOption struct {
	ID           string               `json:"id"`
	Name         string               `json:"name,omitempty"`
	Description  string               `json:"description,omitempty"`
	Category     string               `json:"category,omitempty"`
	Type         string               `json:"type,omitempty"`
	CurrentValue string               `json:"currentValue,omitempty"`
	Options      []ConfigOptionChoice `json:"options,omitempty"`
}

// SessionNewParams is the request body for ACP `session/new`.
type SessionNewParams struct {
	CWD        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

// SessionNewResult is the response body for ACP `session/new`.
type SessionNewResult struct {
	SessionID     string         `json:"sessionId"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

// SessionLoadParams is the request body for ACP `session/load` and `session/resume`.
type SessionLoadParams struct {
	SessionID  string `json:"sessionId"`
	CWD        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

// SessionLoadResult is the response body for ACP `session/load` and `session/resume`.
type SessionLoadResult struct {
	SessionID     string         `json:"sessionId,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

// SessionListParams is the request body for ACP `session/list`.
type SessionListParams struct {
	CWD    string `json:"cwd,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// RemoteSessionInfo describes one session entry returned by ACP `session/list`.
type RemoteSessionInfo struct {
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Title     string `json:"title"`
	UpdatedAt string `json:"updatedAt"`
}

// SessionListResult is the response body for ACP `session/list`.
type SessionListResult struct {
	Sessions   []RemoteSessionInfo `json:"sessions"`
	NextCursor string              `json:"nextCursor,omitempty"`
}

// SessionCloseParams is the request body for ACP `session/close`.
type SessionCloseParams struct {
	SessionID string `json:"sessionId"`
}

// EmbeddedResource carries an inline text resource inside a ContentBlock.
type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
}

// ContentBlock represents one ACP v1 prompt/update content element.
type ContentBlock struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	Data     string            `json:"data,omitempty"`
	MimeType string            `json:"mimeType,omitempty"`
	URI      string            `json:"uri,omitempty"`
	Name     string            `json:"name,omitempty"`
	Resource *EmbeddedResource `json:"resource,omitempty"`
}

// SessionPromptParams is the request body for ACP `session/prompt`.
type SessionPromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// SessionPromptResult is the response body for ACP `session/prompt`.
type SessionPromptResult struct {
	StopReason string `json:"stopReason"`
}

// SessionCancelParams is the notification body for ACP `session/cancel`.
type SessionCancelParams struct {
	SessionID string `json:"sessionId"`
}

// SetConfigOptionParams is the request body for ACP `session/set_config_option`.
type SetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

// SetConfigOptionResult is the response body for ACP `session/set_config_option`.
type SetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

// SessionUpdateParams is the notification body for ACP `session/update`.
type SessionUpdateParams struct {
	SessionID string          `json:"sessionId"`
	Update    json.RawMessage `json:"update"`
}

// PermissionOption describes one user choice inside `session/request_permission`.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionToolCall summarizes the tool awaiting user approval.
type PermissionToolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
	Content    json.RawMessage `json:"content,omitempty"`
	Locations  json.RawMessage `json:"locations,omitempty"`
}

// RequestPermissionParams is the incoming Agent -> Client payload for `session/request_permission`.
type RequestPermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  PermissionToolCall `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// ElicitationRequestParams captures incoming question / elicitation Agent -> Client requests.
type ElicitationRequestParams struct {
	SessionID       string          `json:"sessionId,omitempty"`
	Message         string          `json:"message,omitempty"`
	Question        string          `json:"question,omitempty"`
	RequestedSchema json.RawMessage `json:"requestedSchema,omitempty"`
	Options         json.RawMessage `json:"options,omitempty"`
}
