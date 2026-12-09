package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	maxTranscriptEntries = 24
	maxEntryTextRunes    = 600
	maxAssistantRunes    = 2000
	defaultCleanMaxChars = 3500

	swapRetryConfirmMessage = "Kota doldu ve yeni hesaba geçildi. Önceki turda araç çağrıldığı için devam etmek için onaylayın."
	swapDeferredMessage     = "Hesap değiştirildi. Bu oturum mevcut tur bitince yeni hesaba geçecek."
)

// eventRingBuffer stores the most recent N SessionEvents in strictly monotonic EventID order.
type eventRingBuffer struct {
	mu       sync.Mutex
	capacity int
	buf      []SessionEvent
	head     int
	count    int
	nextID   uint64
}

func newEventRingBuffer(capacity int) *eventRingBuffer {
	if capacity <= 0 {
		capacity = RingBufferCapacity
	}
	return &eventRingBuffer{
		capacity: capacity,
		buf:      make([]SessionEvent, capacity),
	}
}

func (r *eventRingBuffer) Append(ev SessionEvent) SessionEvent {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.nextID++
	ev.EventID = r.nextID
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	stored := ev
	stored.Payload = bytes.Clone(ev.Payload)

	if r.count < r.capacity {
		idx := (r.head + r.count) % r.capacity
		r.buf[idx] = stored
		r.count++
	} else {
		r.buf[r.head] = stored
		r.head = (r.head + 1) % r.capacity
	}

	out := stored
	out.Payload = bytes.Clone(stored.Payload)
	return out
}

func (r *eventRingBuffer) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

// AppendOrCoalesceText coalesces ev into the tail ring entry when the tail entry
// has the exact same text-like Kind (user_message, text_delta, or thought_delta)
// and does not carry structured plan entries. Otherwise it appends normally.
func (r *eventRingBuffer) AppendOrCoalesceText(ev SessionEvent, deltaText string) SessionEvent {
	if ev.Kind != EventUserMessage && ev.Kind != EventTextDelta && ev.Kind != EventThoughtDelta {
		return r.Append(ev)
	}

	r.mu.Lock()
	if r.count > 0 {
		tailIdx := (r.head + r.count - 1) % r.capacity
		tail := &r.buf[tailIdx]
		if tail.Kind == ev.Kind {
			var cur struct {
				Text  string          `json:"text"`
				Delta string          `json:"delta"`
				Plan  json.RawMessage `json:"plan,omitempty"`
			}
			if err := json.Unmarshal(tail.Payload, &cur); err == nil && len(bytes.TrimSpace(cur.Plan)) == 0 {
				base := cur.Text
				if base == "" {
					base = cur.Delta
				}
				combined := base + deltaText
				if merged, mErr := json.Marshal(map[string]any{
					"text":  combined,
					"delta": combined,
				}); mErr == nil {
					tail.Payload = merged
					if !ev.Timestamp.IsZero() {
						tail.Timestamp = ev.Timestamp
					}
					out := *tail
					out.Payload = bytes.Clone(tail.Payload)
					r.mu.Unlock()
					return out
				}
			}
		}
	}
	r.mu.Unlock()

	return r.Append(ev)
}

func (r *eventRingBuffer) Replay(afterEventID uint64) []SessionEvent {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]SessionEvent, 0)
	for i := 0; i < r.count; i++ {
		ev := r.buf[(r.head+i)%r.capacity]
		if ev.EventID > afterEventID {
			cp := ev
			cp.Payload = bytes.Clone(ev.Payload)
			out = append(out, cp)
		}
	}
	return out
}

// IsQuotaError reports whether err represents an upstream quota exhaustion or
// rate-limit failure eligible for agy-swap recovery.
func IsQuotaError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrWorkerClosed) || errors.Is(err, ErrSupervisorClosed) {
		return false
	}

	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		if rpcErr.Code == 429 || rpcErr.Code == -32429 {
			return true
		}
	}

	msg := strings.ToLower(err.Error())
	quotaSignals := []string{
		"resource_exhausted",
		"resource exhausted",
		"quota",
		"rate limit",
		"rate_limit",
		"ratelimit",
		"too many requests",
		"capacity exhausted",
		"usage limit",
		"daily limit",
		"limit reached",
	}
	for _, sig := range quotaSignals {
		if strings.Contains(msg, sig) {
			return true
		}
	}
	if containsStandaloneDigits(msg, "429") {
		return true
	}
	return false
}

// containsStandaloneDigits reports whether s contains digits not immediately
// preceded or followed by another ASCII digit (so "HTTP 429" matches while "44290" does not).
func containsStandaloneDigits(s, digits string) bool {
	if digits == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(s[offset:], digits)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(digits)
		prevDigit := start > 0 && s[start-1] >= '0' && s[start-1] <= '9'
		nextDigit := end < len(s) && s[end] >= '0' && s[end] <= '9'
		if !prevDigit && !nextDigit {
			return true
		}
		offset = start + 1
	}
}

// isConcurrentBusyError detects ACP servers that reject overlapping session/prompt calls
// during mid-turn steering so the supervisor can queue the steering message instead.
func isConcurrentBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	busySignals := []string{
		"already running",
		"turn in progress",
		"prompt in progress",
		"session is busy",
		"concurrent prompt",
		"busy",
	}
	for _, sig := range busySignals {
		if strings.Contains(msg, sig) {
			return true
		}
	}
	return false
}

type transcriptEntry struct {
	Role string
	Text string
}

// transcriptBuffer keeps a bounded, compact history of user messages, assistant replies,
// and tool calls for clean-summary cross-account session handoffs.
type transcriptBuffer struct {
	mu           sync.Mutex
	entries      []transcriptEntry
	userBuf      strings.Builder
	assistantBuf strings.Builder
}

func (b *transcriptBuffer) RecordUser(text string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushUserLocked()
	b.flushAssistantLocked()
	b.pushLocked(transcriptEntry{
		Role: "User",
		Text: truncateRunes(trimmed, maxEntryTextRunes),
	})
}

func (b *transcriptBuffer) AppendUserDelta(delta string) {
	if delta == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushAssistantLocked()
	if b.userBuf.Len() < maxAssistantRunes*4 {
		b.userBuf.WriteString(delta)
	}
}

func (b *transcriptBuffer) AppendAssistantDelta(delta string) {
	if delta == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushUserLocked()
	if b.assistantBuf.Len() < maxAssistantRunes*4 {
		b.assistantBuf.WriteString(delta)
	}
}

func (b *transcriptBuffer) FlushAssistant() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushUserLocked()
	b.flushAssistantLocked()
}

func (b *transcriptBuffer) RecordTool(title, kind string) {
	label := strings.TrimSpace(title)
	if label == "" {
		label = strings.TrimSpace(kind)
	}
	if label == "" {
		label = "tool"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushUserLocked()
	b.flushAssistantLocked()
	b.pushLocked(transcriptEntry{
		Role: "Tool",
		Text: truncateRunes(label, maxEntryTextRunes),
	})
}

func (b *transcriptBuffer) flushUserLocked() {
	if b.userBuf.Len() == 0 {
		return
	}
	text := strings.TrimSpace(b.userBuf.String())
	b.userBuf.Reset()
	if text == "" {
		return
	}
	b.pushLocked(transcriptEntry{
		Role: "User",
		Text: truncateRunes(text, maxEntryTextRunes),
	})
}

func (b *transcriptBuffer) flushAssistantLocked() {
	if b.assistantBuf.Len() == 0 {
		return
	}
	text := strings.TrimSpace(b.assistantBuf.String())
	b.assistantBuf.Reset()
	if text == "" {
		return
	}
	b.pushLocked(transcriptEntry{
		Role: "Assistant",
		Text: truncateRunes(text, maxEntryTextRunes),
	})
}

func (b *transcriptBuffer) pushLocked(entry transcriptEntry) {
	b.entries = append(b.entries, entry)
	if len(b.entries) > maxTranscriptEntries {
		b.entries = append([]transcriptEntry(nil), b.entries[len(b.entries)-maxTranscriptEntries:]...)
	}
}

// BuildCleanSummary formats a bounded summary of recent transcript entries for
// cross-account handoff when session/load fails on a newly swapped account.
func (b *transcriptBuffer) BuildCleanSummary(maxChars int) string {
	if maxChars <= 0 {
		maxChars = defaultCleanMaxChars
	}
	b.mu.Lock()
	b.flushUserLocked()
	b.flushAssistantLocked()
	if len(b.entries) == 0 {
		b.mu.Unlock()
		return ""
	}
	snapshot := make([]transcriptEntry, len(b.entries))
	copy(snapshot, b.entries)
	b.mu.Unlock()

	header := "[AgyRemote session handoff summary after account switch]\nRecent conversation context:\n"
	footer := "[End of handoff summary. Continue seamlessly from this context.]"
	budget := maxChars - len(header) - len(footer)
	if budget < 200 {
		budget = 200
	}

	// Collect most recent lines within budget.
	lines := make([]string, 0, len(snapshot))
	used := 0
	for i := len(snapshot) - 1; i >= 0; i-- {
		e := snapshot[i]
		line := fmt.Sprintf("- %s: %s\n", e.Role, strings.ReplaceAll(e.Text, "\n", " "))
		if used+len(line) > budget && len(lines) > 0 {
			break
		}
		if len(line) > budget {
			line = truncateRunes(line, budget-4) + "...\n"
		}
		lines = append(lines, line)
		used += len(line)
	}

	var out strings.Builder
	out.WriteString(header)
	for i := len(lines) - 1; i >= 0; i-- {
		out.WriteString(lines[i])
	}
	out.WriteString(footer)
	return out.String()
}

func buildContinuationPrompt(origPrompt string) string {
	trimmed := strings.TrimSpace(origPrompt)
	if trimmed == "" {
		return "[Account switched after quota limit. Continue the previous interrupted request carefully without repeating already-completed side effects.]"
	}
	return fmt.Sprintf(
		"[Account switched after quota limit. Continue the previous interrupted request carefully without repeating already-completed side effects.]\n\nOriginal request:\n%s",
		trimmed,
	)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
