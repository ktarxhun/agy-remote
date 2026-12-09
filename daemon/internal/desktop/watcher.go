// Package desktop provides a strictly read-only fsnotify watcher and parser
// for Antigravity 2.0 desktop conversation transcripts under ~/.gemini/antigravity/brain.
package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	defaultMaxTitleRunes        = 80
	activeWindow                = 2 * time.Minute
	maxInitialTranscriptBytes   = 4 * 1024 * 1024
	maxInitialTranscriptEntries = 400
)

// DesktopConversation summarizes one local Antigravity desktop conversation.
type DesktopConversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updated_at"`
	Active    bool      `json:"active"`
	StepCount int       `json:"step_count"`
}

// TranscriptEntry represents one parsed JSONL line from transcript.jsonl.
type TranscriptEntry struct {
	StepIndex       int               `json:"step_index"`
	Source          string            `json:"source"`
	Type            string            `json:"type"`
	Status          string            `json:"status"`
	CreatedAt       string            `json:"created_at"`
	Content         string            `json:"content,omitempty"`
	Thinking        string            `json:"thinking,omitempty"`
	Model           string            `json:"model,omitempty"`
	ToolCalls       []json.RawMessage `json:"tool_calls,omitempty"`
	TruncatedFields []string          `json:"truncated_fields,omitempty"`
}

// Watcher tails local Antigravity desktop transcript.jsonl files read-only.
type Watcher struct {
	brainDir string
	onUpdate func(convID string, entry TranscriptEntry, turnFinished bool)

	mu      sync.Mutex
	started bool
	fsw     *fsnotify.Watcher
	watched map[string]struct{}
	offsets map[string]int64
	doneCh  chan struct{}
}

// NewWatcher constructs a read-only desktop transcript Watcher rooted at brainDir.
// When brainDir is empty, it defaults to ~/.gemini/antigravity/brain.
func NewWatcher(brainDir string, onUpdate func(convID string, entry TranscriptEntry, turnFinished bool)) (*Watcher, error) {
	resolved := strings.TrimSpace(brainDir)
	if resolved == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil, fmt.Errorf("desktop: resolve home dir: %w", err)
		}
		resolved = filepath.Join(home, ".gemini", "antigravity", "brain")
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return nil, fmt.Errorf("desktop: resolve brain dir: %w", err)
	}
	return &Watcher{
		brainDir: abs,
		onUpdate: onUpdate,
		watched:  make(map[string]struct{}),
		offsets:  make(map[string]int64),
	}, nil
}

// Start attaches read-only fsnotify watches to brainDir and starts streaming
// newly appended transcript lines until ctx is cancelled.
func (w *Watcher) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	w.mu.Lock()
	if w.started {
		w.mu.Unlock()
		return nil
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		w.mu.Unlock()
		return fmt.Errorf("desktop: create fsnotify watcher: %w", err)
	}

	if err := fsw.Add(w.brainDir); err != nil {
		_ = fsw.Close()
		w.mu.Unlock()
		return fmt.Errorf("desktop: watch brain dir %q: %w", w.brainDir, err)
	}

	w.fsw = fsw
	w.watched[w.brainDir] = struct{}{}
	w.started = true
	doneCh := make(chan struct{})
	w.doneCh = doneCh

	// Attach watches and record end offsets for pre-existing transcripts so
	// startup never replays historical lines as new live updates.
	w.scanInitialLocked()
	w.mu.Unlock()

	go w.loop(ctx, fsw, doneCh)
	return nil
}

func (w *Watcher) scanInitialLocked() {
	entries, err := os.ReadDir(w.brainDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.IsDir() {
			continue
		}
		convDir := filepath.Join(w.brainDir, name)
		w.watchConvTreeLocked(convDir, false)
	}
}

func (w *Watcher) watchDirLocked(dir string) {
	if _, ok := w.watched[dir]; ok {
		return
	}
	if w.fsw == nil {
		return
	}
	if err := w.fsw.Add(dir); err == nil {
		w.watched[dir] = struct{}{}
	}
}

// watchConvTreeLocked watches convDir, .system_generated, and logs if present.
// When emitExisting is true (new conversation created after Start), any lines
// already present in transcript.jsonl are tailed from offset 0.
func (w *Watcher) watchConvTreeLocked(convDir string, emitExisting bool) {
	info, err := os.Stat(convDir)
	if err != nil || !info.IsDir() {
		return
	}
	w.watchDirLocked(convDir)

	sysDir := filepath.Join(convDir, ".system_generated")
	if sInfo, err := os.Stat(sysDir); err == nil && sInfo.IsDir() {
		w.watchDirLocked(sysDir)
	}

	logsDir := filepath.Join(sysDir, "logs")
	if lInfo, err := os.Stat(logsDir); err == nil && lInfo.IsDir() {
		w.watchDirLocked(logsDir)
	}

	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	if tInfo, err := os.Stat(transcriptPath); err == nil && !tInfo.IsDir() {
		if !emitExisting {
			if _, seen := w.offsets[transcriptPath]; !seen {
				w.offsets[transcriptPath] = tInfo.Size()
			}
		} else {
			if _, seen := w.offsets[transcriptPath]; !seen {
				w.offsets[transcriptPath] = 0
			}
		}
	}
}

func (w *Watcher) loop(ctx context.Context, fsw *fsnotify.Watcher, doneCh chan struct{}) {
	defer close(doneCh)
	defer func() {
		_ = fsw.Close()
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-fsw.Events:
			if !ok {
				return
			}
			w.handleEvent(ev)
		case _, ok := <-fsw.Errors:
			if !ok {
				return
			}
		}
	}
}

func (w *Watcher) handleEvent(ev fsnotify.Event) {
	cleanPath := filepath.Clean(ev.Name)
	convID, kind := w.classifyPath(cleanPath)
	if convID == "" {
		return
	}

	if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
		if kind == pathTranscript {
			w.mu.Lock()
			delete(w.offsets, cleanPath)
			w.mu.Unlock()
		}
		return
	}

	if ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write) {
		convDir := filepath.Join(w.brainDir, convID)
		transcriptPath := filepath.Join(convDir, ".system_generated", "logs", "transcript.jsonl")

		w.mu.Lock()
		if kind != pathTranscript {
			w.watchConvTreeLocked(convDir, true)
		}
		if _, err := os.Stat(transcriptPath); err != nil {
			w.mu.Unlock()
			return
		}
		updates := w.readNewLinesLocked(transcriptPath)
		w.mu.Unlock()

		if w.onUpdate != nil {
			for _, u := range updates {
				w.onUpdate(convID, u, isTurnFinished(u))
			}
		}
	}
}

type pathKind int

const (
	pathOther pathKind = iota
	pathConvDir
	pathSysDir
	pathLogsDir
	pathTranscript
)

func (w *Watcher) classifyPath(p string) (string, pathKind) {
	rel, err := filepath.Rel(w.brainDir, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", pathOther
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) == 0 || parts[0] == "" || strings.HasPrefix(parts[0], ".") {
		return "", pathOther
	}
	convID := parts[0]
	switch len(parts) {
	case 1:
		return convID, pathConvDir
	case 2:
		if parts[1] == ".system_generated" {
			return convID, pathSysDir
		}
	case 3:
		if parts[1] == ".system_generated" && parts[2] == "logs" {
			return convID, pathLogsDir
		}
	case 4:
		if parts[1] == ".system_generated" && parts[2] == "logs" && parts[3] == "transcript.jsonl" {
			return convID, pathTranscript
		}
	}
	return "", pathOther
}

func (w *Watcher) readNewLinesLocked(transcriptPath string) []TranscriptEntry {
	info, err := os.Stat(transcriptPath)
	if err != nil || info.IsDir() {
		return nil
	}

	offset := w.offsets[transcriptPath]
	if info.Size() < offset {
		offset = 0
	}
	if info.Size() == offset {
		return nil
	}

	f, err := os.Open(transcriptPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil
		}
	}

	data, err := io.ReadAll(f)
	if err != nil || len(data) == 0 {
		return nil
	}

	lastNL := bytes.LastIndexByte(data, '\n')
	if lastNL < 0 {
		// Incomplete line still being written; wait for newline.
		return nil
	}

	complete := data[:lastNL+1]
	w.offsets[transcriptPath] = offset + int64(len(complete))

	lines := bytes.Split(complete, []byte{'\n'})
	entries := make([]TranscriptEntry, 0, len(lines))
	for _, rawLine := range lines {
		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) == 0 {
			continue
		}
		var entry TranscriptEntry
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

// ListConversations scans brainDir read-only and returns desktop conversations
// sorted by UpdatedAt descending (capped by limit when limit > 0).
func (w *Watcher) ListConversations(limit int) ([]DesktopConversation, error) {
	dirEntries, err := os.ReadDir(w.brainDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []DesktopConversation{}, nil
		}
		return nil, fmt.Errorf("desktop: read brain dir: %w", err)
	}

	type candidate struct {
		id      string
		path    string
		modTime time.Time
	}
	candidates := make([]candidate, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if strings.HasPrefix(name, ".") || !de.IsDir() {
			continue
		}
		tPath := filepath.Join(w.brainDir, name, ".system_generated", "logs", "transcript.jsonl")
		info, statErr := os.Stat(tPath)
		if statErr != nil || info.IsDir() {
			continue
		}
		candidates = append(candidates, candidate{
			id:      name,
			path:    tPath,
			modTime: info.ModTime().UTC(),
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].id < candidates[j].id
	})

	now := time.Now().UTC()
	out := make([]DesktopConversation, 0, len(candidates))
	for _, cand := range candidates {
		conv, err := inspectConversationFile(cand.id, cand.path, cand.modTime, now)
		if err != nil || conv.StepCount == 0 {
			continue
		}
		out = append(out, conv)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ReadTranscript reads transcript.jsonl for convID read-only and returns all
// entries with StepIndex > afterStep. Pass afterStep = -1 to read from step 0.
func (w *Watcher) ReadTranscript(convID string, afterStep int) ([]TranscriptEntry, error) {
	if !isValidConvID(convID) {
		return nil, errors.New("desktop: invalid conversation id")
	}

	tPath := filepath.Join(w.brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
	f, err := os.Open(tPath)
	if err != nil {
		return nil, fmt.Errorf("desktop: open transcript: %w", err)
	}
	defer f.Close()

	type sizedEntry struct {
		entry TranscriptEntry
		bytes int
	}

	entries := make([]TranscriptEntry, 0)
	var tail []sizedEntry
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var entry TranscriptEntry
			if err := json.Unmarshal(trimmed, &entry); err == nil {
				if entry.StepIndex > afterStep {
					if afterStep < 0 {
						sz := len(trimmed) + 1
						if encoded, mErr := json.Marshal(entry); mErr == nil {
							sz = len(encoded) + 1
						}
						tail = append(tail, sizedEntry{entry: entry, bytes: sz})
						if len(tail) > maxInitialTranscriptEntries {
							tail = tail[len(tail)-maxInitialTranscriptEntries:]
						}
					} else {
						entries = append(entries, entry)
					}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, fmt.Errorf("desktop: read transcript: %w", readErr)
		}
	}

	if afterStep < 0 {
		totalBytes := 2 // surrounding JSON array brackets []
		startIdx := len(tail)
		for i := len(tail) - 1; i >= 0; i-- {
			if startIdx < len(tail) && totalBytes+tail[i].bytes > maxInitialTranscriptBytes {
				break
			}
			totalBytes += tail[i].bytes
			startIdx = i
		}
		entries = make([]TranscriptEntry, 0, len(tail)-startIdx)
		for i := startIdx; i < len(tail); i++ {
			entries = append(entries, tail[i].entry)
		}
	}
	return entries, nil
}

func inspectConversationFile(convID, path string, modTime, now time.Time) (DesktopConversation, error) {
	f, err := os.Open(path)
	if err != nil {
		return DesktopConversation{}, err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	var (
		stepCount     int
		userTitle     string
		fallbackTitle string
		lastTimestamp time.Time
	)

	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var entry TranscriptEntry
			if err := json.Unmarshal(trimmed, &entry); err == nil {
				stepCount++
				if userTitle == "" && strings.EqualFold(entry.Type, "USER_INPUT") && strings.TrimSpace(entry.Content) != "" {
					userTitle = summarizeTitle(entry.Content)
				} else if fallbackTitle == "" && !strings.HasPrefix(strings.ToUpper(entry.Source), "SYSTEM") && strings.TrimSpace(entry.Content) != "" {
					fallbackTitle = summarizeTitle(entry.Content)
				}
				if ts := parseTimestamp(entry.CreatedAt); !ts.IsZero() {
					lastTimestamp = ts
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return DesktopConversation{}, readErr
		}
	}

	title := userTitle
	if title == "" {
		title = fallbackTitle
	}
	if title == "" {
		title = convID
	}

	updatedAt := modTime
	if updatedAt.IsZero() && !lastTimestamp.IsZero() {
		updatedAt = lastTimestamp
	}

	return DesktopConversation{
		ID:        convID,
		Title:     title,
		UpdatedAt: updatedAt,
		Active:    now.Sub(updatedAt) < activeWindow,
		StepCount: stepCount,
	}, nil
}

func isTurnFinished(entry TranscriptEntry) bool {
	src := strings.ToUpper(strings.TrimSpace(entry.Source))
	if src != "MODEL" && src != "ASSISTANT" {
		return false
	}
	st := strings.ToUpper(strings.TrimSpace(entry.Status))
	if st != "DONE" && st != "COMPLETED" {
		return false
	}
	if len(entry.ToolCalls) > 0 {
		return false
	}
	if strings.TrimSpace(entry.Content) == "" {
		return false
	}
	typ := strings.ToUpper(strings.TrimSpace(entry.Type))
	switch typ {
	case "GENERIC", "TOOL_RESULT", "CHECKPOINT", "SYSTEM_MESSAGE":
		return false
	default:
		return true
	}
}

func summarizeTitle(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return ""
	}
	joined := strings.Join(fields, " ")
	runes := []rune(joined)
	if len(runes) <= defaultMaxTitleRunes {
		return joined
	}
	return string(runes[:defaultMaxTitleRunes-3]) + "..."
}

func parseTimestamp(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func isValidConvID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsAny(id, "/\\\x00")
}
