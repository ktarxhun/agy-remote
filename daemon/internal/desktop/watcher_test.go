package desktop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWatcherStreamsNewJsonlLinesAndDetectsTurnCompletion(t *testing.T) {
	brainDir := t.TempDir()
	convID := "11111111-2222-3333-4444-555555555555"
	logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}

	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	initialLines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T19:00:00Z","content":"Refactor auth package safely"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T19:00:01Z","thinking":"Checking files","tool_calls":[{"name":"read_file"}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-08T19:00:02Z","content":"file contents"}`,
	}
	initialBytes := []byte(initialLines[0] + "\n" + initialLines[1] + "\n" + initialLines[2] + "\n")
	if err := os.WriteFile(transcriptPath, initialBytes, 0o600); err != nil {
		t.Fatalf("write initial transcript: %v", err)
	}

	type updateEvent struct {
		convID       string
		entry        TranscriptEntry
		turnFinished bool
	}
	var (
		mu      sync.Mutex
		updates []updateEvent
	)
	updateCh := make(chan updateEvent, 16)

	w, err := NewWatcher(brainDir, func(id string, entry TranscriptEntry, turnFinished bool) {
		ev := updateEvent{convID: id, entry: entry, turnFinished: turnFinished}
		mu.Lock()
		updates = append(updates, ev)
		mu.Unlock()
		updateCh <- ev
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	convs, err := w.ListConversations(10)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(convs) != 1 {
		t.Fatalf("expected 1 conversation, got %d", len(convs))
	}
	if convs[0].ID != convID {
		t.Fatalf("conv ID mismatch: got %q want %q", convs[0].ID, convID)
	}
	if convs[0].Title != "Refactor auth package safely" {
		t.Fatalf("conv Title mismatch: got %q", convs[0].Title)
	}
	if convs[0].StepCount != 3 {
		t.Fatalf("conv StepCount mismatch: got %d want 3", convs[0].StepCount)
	}

	// Verify ReadTranscript filtering.
	allEntries, err := w.ReadTranscript(convID, -1)
	if err != nil {
		t.Fatalf("ReadTranscript(-1): %v", err)
	}
	if len(allEntries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(allEntries))
	}
	tailEntries, err := w.ReadTranscript(convID, 1)
	if err != nil {
		t.Fatalf("ReadTranscript(1): %v", err)
	}
	if len(tailEntries) != 1 || tailEntries[0].StepIndex != 2 {
		t.Fatalf("expected only step 2 after step 1, got %+v", tailEntries)
	}

	// Append a non-final tool-call line first (turnFinished must be false),
	// then append the final assistant answer (turnFinished must be true).
	toolStep := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T19:00:03Z","model":"gemini-4","tool_calls":[{"name":"run_command"}]}` + "\n"
	finalStep := `{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T19:00:04Z","model":"gemini-4","content":"All auth checks passed."}` + "\n"

	f, err := os.OpenFile(transcriptPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open transcript for append: %v", err)
	}
	if _, err := f.WriteString(toolStep); err != nil {
		_ = f.Close()
		t.Fatalf("append tool step: %v", err)
	}
	if _, err := f.WriteString(finalStep); err != nil {
		_ = f.Close()
		t.Fatalf("append final step: %v", err)
	}
	_ = f.Close()

	var got []updateEvent
	deadline := time.After(3 * time.Second)
	for len(got) < 2 {
		select {
		case ev := <-updateCh:
			got = append(got, ev)
		case <-deadline:
			t.Fatalf("timed out waiting for 2 appended transcript updates, got %d: %+v", len(got), got)
		}
	}

	if got[0].convID != convID || got[0].entry.StepIndex != 3 || got[0].turnFinished {
		t.Fatalf("first update mismatch: %+v", got[0])
	}
	if got[1].convID != convID || got[1].entry.StepIndex != 4 || !got[1].turnFinished {
		t.Fatalf("second update mismatch (expected turnFinished=true): %+v", got[1])
	}
	if got[1].entry.Content != "All auth checks passed." {
		t.Fatalf("unexpected final content: %q", got[1].entry.Content)
	}

	// Create a brand new conversation directory while watcher is live.
	conv2 := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	logsDir2 := filepath.Join(brainDir, conv2, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir2, 0o755); err != nil {
		t.Fatalf("mkdir conv2 logs: %v", err)
	}
	newLine, _ := json.Marshal(TranscriptEntry{
		StepIndex: 0,
		Source:    "USER_EXPLICIT",
		Type:      "USER_INPUT",
		Status:    "DONE",
		CreatedAt: "2026-12-08T19:01:00Z",
		Content:   "Live desktop chat started",
	})
	transcript2 := filepath.Join(logsDir2, "transcript.jsonl")
	if err := os.WriteFile(transcript2, append(newLine, '\n'), 0o600); err != nil {
		t.Fatalf("write conv2 transcript: %v", err)
	}

	select {
	case ev := <-updateCh:
		if ev.convID != conv2 || ev.entry.Content != "Live desktop chat started" || ev.turnFinished {
			t.Fatalf("unexpected live new conversation update: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for new conversation live update")
	}

	// Verify watcher never modified the original transcript bytes on disk.
	expectedFull := append(append([]byte{}, initialBytes...), []byte(toolStep+finalStep)...)
	actualFull, err := os.ReadFile(transcriptPath)
	if err != nil {
		t.Fatalf("read back transcript: %v", err)
	}
	if string(actualFull) != string(expectedFull) {
		t.Fatalf("watcher altered transcript on disk")
	}
}

func TestWatcherSkipsZeroStepConversationsAndCapsOversizedTranscript(t *testing.T) {
	brainDir := t.TempDir()

	// 1. Zero-step conversation (empty transcript.jsonl) must be skipped by ListConversations.
	emptyConv := "00000000-0000-0000-0000-000000000000"
	emptyLogs := filepath.Join(brainDir, emptyConv, ".system_generated", "logs")
	if err := os.MkdirAll(emptyLogs, 0o755); err != nil {
		t.Fatalf("mkdir empty logs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(emptyLogs, "transcript.jsonl"), []byte("\n  \n"), 0o600); err != nil {
		t.Fatalf("write empty transcript: %v", err)
	}

	// 2. Oversized conversation (>5 MiB and >400 steps).
	bigConv := "99999999-8888-7777-6666-555555555555"
	bigLogs := filepath.Join(brainDir, bigConv, ".system_generated", "logs")
	if err := os.MkdirAll(bigLogs, 0o755); err != nil {
		t.Fatalf("mkdir big logs: %v", err)
	}
	bigPath := filepath.Join(bigLogs, "transcript.jsonl")
	f, err := os.OpenFile(bigPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("open big transcript: %v", err)
	}
	bigChunk := make([]byte, 14*1024)
	for i := range bigChunk {
		bigChunk[i] = 'a'
	}
	const totalSteps = 450
	for i := 0; i < totalSteps; i++ {
		line, _ := json.Marshal(TranscriptEntry{
			StepIndex: i,
			Source:    "MODEL",
			Type:      "PLANNER_RESPONSE",
			Status:    "DONE",
			CreatedAt: "2026-12-08T19:00:00Z",
			Content:   string(bigChunk),
		})
		_, _ = f.Write(append(line, '\n'))
	}
	_ = f.Close()

	w, err := NewWatcher(brainDir, nil)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	convs, err := w.ListConversations(50)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(convs) != 1 || convs[0].ID != bigConv {
		t.Fatalf("expected only bigConv (0-step emptyConv skipped), got %+v", convs)
	}

	// Initial load (afterStep = -1) must enforce tail safety cap (<= 400 entries and <= 4 MiB).
	initial, err := w.ReadTranscript(bigConv, -1)
	if err != nil {
		t.Fatalf("ReadTranscript(-1): %v", err)
	}
	if len(initial) == 0 || len(initial) > maxInitialTranscriptEntries {
		t.Fatalf("expected 1..%d entries on initial load, got %d", maxInitialTranscriptEntries, len(initial))
	}
	if initial[len(initial)-1].StepIndex != totalSteps-1 {
		t.Fatalf("expected newest step %d at tail, got %d", totalSteps-1, initial[len(initial)-1].StepIndex)
	}
	if initial[0].StepIndex == 0 {
		t.Fatalf("expected oldest steps to be trimmed by 4 MiB / 400-entry tail cap, but got step 0")
	}
	rawMarshaled, err := json.Marshal(initial)
	if err != nil {
		t.Fatalf("json.Marshal initial: %v", err)
	}
	if len(rawMarshaled) > maxInitialTranscriptBytes {
		t.Fatalf("initial marshaled payload %d bytes exceeds %d cap", len(rawMarshaled), maxInitialTranscriptBytes)
	}

	// Incremental load (afterStep >= 0) returns all steps after afterStep without applying initial cap.
	inc, err := w.ReadTranscript(bigConv, 20)
	if err != nil {
		t.Fatalf("ReadTranscript(20): %v", err)
	}
	if len(inc) != totalSteps-21 {
		t.Fatalf("expected %d incremental entries after step 20, got %d", totalSteps-21, len(inc))
	}
}
