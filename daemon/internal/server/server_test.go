package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"agyremote/daemon/internal/acp"
	"agyremote/daemon/internal/auth"
	agycrypto "agyremote/daemon/internal/crypto"
	"agyremote/daemon/internal/desktop"
	"agyremote/daemon/internal/store"
	"agyremote/daemon/internal/swap"
	"agyremote/daemon/internal/workspace"
)

// -----------------------------------------------------------------------------
// Test Doubles
// -----------------------------------------------------------------------------

type testWebAuthnVerifier struct{}

func (v *testWebAuthnVerifier) BeginRegistration(deviceID, deviceName string) (json.RawMessage, []byte, error) {
	ch := make([]byte, 32)
	_, _ = rand.Read(ch)
	opts, _ := json.Marshal(map[string]any{
		"challenge": base64.RawURLEncoding.EncodeToString(ch),
		"rp":        map[string]any{"id": "rc.example.com", "name": "AgyRemote"},
		"user":      map[string]any{"id": base64.RawURLEncoding.EncodeToString([]byte(deviceID)), "name": deviceName},
	})
	return opts, ch, nil
}

func (v *testWebAuthnVerifier) FinishRegistration(deviceID, deviceName string, sessionData, attestationJSON []byte) ([]byte, []byte, error) {
	credID := []byte("cred-" + deviceID)
	credJSON, _ := json.Marshal(map[string]any{"id": base64.RawURLEncoding.EncodeToString(credID)})
	return credID, credJSON, nil
}

func (v *testWebAuthnVerifier) BeginLogin(device store.PairedDevice) (json.RawMessage, []byte, []byte, error) {
	ch := make([]byte, 32)
	_, _ = rand.Read(ch)
	opts, _ := json.Marshal(map[string]any{
		"challenge": base64.RawURLEncoding.EncodeToString(ch),
		"rpId":      "rc.example.com",
	})
	return opts, ch, ch, nil
}

func (v *testWebAuthnVerifier) FinishLogin(device store.PairedDevice, sessionData, assertionJSON []byte) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(assertionJSON, &m); err != nil {
		return nil, err
	}
	if _, ok := m["assertion"]; !ok {
		return nil, errors.New("missing assertion")
	}
	return nil, nil
}

type testSwapRunner struct {
	mu     sync.Mutex
	active string
}

func (r *testSwapRunner) Run(_ context.Context, args ...string) ([]byte, error) {
	key := strings.Join(args, " ")
	r.mu.Lock()
	active := r.active
	if active == "" {
		active = "pro1@example.com"
	}
	r.mu.Unlock()

	switch {
	case key == "account list --json":
		isP1 := active == "pro1@example.com"
		isP2 := active == "pro2@example.com"
		return []byte(
			`{"schema_version":1,"command":"account list","ok":true,"data":[` +
				`{"active":` + boolJSON(isP1) + `,"email":"pro1@example.com","has_token":true,"name":"Pro1","protected":false,"quota":{"observed_at":"2026-12-08T19:00:00Z","tier":{"id":"g1-pro-tier","name":"Google AI Pro"},"groups":[]}},` +
				`{"active":` + boolJSON(isP2) + `,"email":"pro2@example.com","has_token":true,"name":"Pro2","protected":false,"quota":{"observed_at":"2026-12-08T19:00:00Z","tier":{"id":"g1-pro-tier","name":"Google AI Pro"},"groups":[]}}` +
				`]}`,
		), nil
	case key == "auto-swap status --json":
		return []byte(`{"schema_version":1,"command":"auto-swap status","ok":true,"data":{"enabled":true,"mode":"smart","handoff_mode":"summary","tier_policy":"pro_first","exclude_free_tier":false,"circuit_open":false}}`), nil
	case key == "recommend --json":
		return []byte(`{"schema_version":1,"command":"recommend","ok":true,"data":{"applied":false,"profile":"safe","selected":{"email":"pro2@example.com"}}}`), nil
	case key == "next":
		r.mu.Lock()
		if r.active == "pro2@example.com" {
			r.active = "pro1@example.com"
		} else {
			r.active = "pro2@example.com"
		}
		r.mu.Unlock()
		return []byte(`{"schema_version":1,"command":"next","ok":true,"data":{}}`), nil
	case strings.HasPrefix(key, "switch "):
		r.mu.Lock()
		r.active = strings.TrimSpace(strings.TrimPrefix(key, "switch "))
		r.mu.Unlock()
		return []byte(`{"schema_version":1,"command":"switch","ok":true,"data":{}}`), nil
	default:
		return []byte(`{"schema_version":1,"command":"ok","ok":true,"data":{}}`), nil
	}
}

func boolJSON(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

type pipeACPProc struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter

	mu            sync.Mutex
	closed        bool
	lastSessionID string
}

func newPipeACPProc() *pipeACPProc {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &pipeACPProc{
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
	}
	go p.serve()
	return p
}

func (p *pipeACPProc) Stdin() io.WriteCloser { return p.stdinW }
func (p *pipeACPProc) Stdout() io.ReadCloser { return p.stdoutR }
func (p *pipeACPProc) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	_ = p.stdinR.Close()
	_ = p.stdinW.Close()
	_ = p.stdoutW.Close()
	_ = p.stdoutR.Close()
	return nil
}

func (p *pipeACPProc) writeMsg(v any) {
	b, _ := json.Marshal(v)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	_, _ = p.stdoutW.Write(append(b, '\n'))
}

func (p *pipeACPProc) EmitSessionUpdate(update map[string]any) {
	p.mu.Lock()
	sid := p.lastSessionID
	p.mu.Unlock()
	p.writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": sid,
			"update":    update,
		},
	})
}

func (p *pipeACPProc) serve() {
	scanner := bufio.NewScanner(p.stdinR)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			p.writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "fake-agy", "version": "1.0"},
					"agentCapabilities": map[string]any{
						"loadSession": true,
					},
				},
			})
		case "session/new":
			p.mu.Lock()
			p.lastSessionID = "conv-acp-1"
			p.mu.Unlock()
			p.writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"sessionId": "conv-acp-1"},
			})
		case "session/load":
			p.mu.Lock()
			p.lastSessionID = "conv-acp-1"
			p.mu.Unlock()
			p.writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{},
			})
		case "session/prompt":
			p.EmitSessionUpdate(map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": "hello "},
			})
			p.writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"stopReason": "end_turn"},
			})
		}
	}
}

type testACPFactory struct {
	mu      sync.Mutex
	workers []*pipeACPProc
}

func (f *testACPFactory) Spawn(_ context.Context, _ string) (acp.WorkerProcess, error) {
	p := newPipeACPProc()
	f.mu.Lock()
	f.workers = append(f.workers, p)
	f.mu.Unlock()
	return p, nil
}

// -----------------------------------------------------------------------------
// Tests
// -----------------------------------------------------------------------------

func newTestServerEnv(t *testing.T) (*Server, *auth.Manager, *store.Store, *testACPFactory, string) {
	t.Helper()
	tmp := t.TempDir()
	statePath := filepath.Join(tmp, "state.json")
	st, err := store.Open(statePath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	authMgr, err := auth.NewManager(auth.Config{
		RPID:      "rc.example.com",
		RPName:    "AgyRemote",
		RPOrigins: []string{"https://rc.example.com"},
	}, st, &testWebAuthnVerifier{})
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}

	projDir := filepath.Join(tmp, "projects", "demo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	wsSvc, err := workspace.NewService([]string{filepath.Join(tmp, "projects")}, filepath.Join(tmp, "attach"), workspace.DefaultMaxAttachBytes)
	if err != nil {
		t.Fatalf("workspace.NewService: %v", err)
	}

	brainDir := filepath.Join(tmp, "brain")
	convLogs := filepath.Join(brainDir, "conv-desktop-1", ".system_generated", "logs")
	if err := os.MkdirAll(convLogs, 0o755); err != nil {
		t.Fatalf("mkdir brain logs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(convLogs, "transcript.jsonl"), []byte(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T19:00:00Z","content":"Desktop task"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	var srv *Server
	deskWatcher, err := desktop.NewWatcher(brainDir, func(convID string, entry desktop.TranscriptEntry, turnFinished bool) {
		if srv != nil {
			srv.HandleDesktopUpdate(convID, entry, turnFinished)
		}
	})
	if err != nil {
		t.Fatalf("desktop.NewWatcher: %v", err)
	}

	swapClient := swap.NewClient(&testSwapRunner{})
	factory := &testACPFactory{}
	acpSup := acp.NewSupervisor(factory, swapClient, wsSvc, func(ev acp.SessionEvent) {
		if srv != nil {
			srv.HandleACPEvent(ev)
		}
	})
	acpSup.SetOnSwapUpdated(func(snap swap.Snapshot) {
		if srv != nil {
			srv.BroadcastSwapUpdated(snap)
		}
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = acpSup.Close(ctx)
	})

	srv = NewServer(Deps{
		Auth:      authMgr,
		Store:     st,
		ACP:       acpSup,
		Swap:      swapClient,
		Workspace: wsSvc,
		Desktop:   deskWatcher,
		Version:   "1.0.0",
		RPID:      "rc.example.com",
	})
	t.Cleanup(func() {
		_ = srv.Close()
	})

	return srv, authMgr, st, factory, projDir
}

func TestHealthEndpointLeaksNoPrivateData(t *testing.T) {
	srv, _, _, _, _ := newTestServerEnv(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /health body: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal /health: %v", err)
	}
	if len(decoded) != 2 {
		t.Fatalf("expected exactly 2 fields in /health, got %v", decoded)
	}
	if decoded["ok"] != true || decoded["version"] != "1.0.0" {
		t.Fatalf("unexpected /health payload: %v", decoded)
	}
}

func TestEndToEndEncryptedWebSocketRpcAndReplay(t *testing.T) {
	srv, _, st, factory, projDir := newTestServerEnv(t)

	// Register a paired device directly in store.
	clientStatic, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	deviceID := "dev-test-1"
	if err := st.SaveDevice(store.PairedDevice{
		ID:             deviceID,
		Name:           "Pixel Test",
		DevicePub:      clientStatic.Public,
		CredentialID:   []byte("cred-" + deviceID),
		CredentialJSON: []byte(`{"id":"cred-dev-test-1"}`),
		PairedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Step 1: /api/v1/auth/begin + verify handshake_tag
	cEph, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair cEph: %v", err)
	}
	beginBody, _ := json.Marshal(map[string]string{
		"device_id": deviceID,
		"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
	})
	resp, err := http.Post(ts.URL+"/api/v1/auth/begin", "application/json", bytes.NewReader(beginBody))
	if err != nil {
		t.Fatalf("POST /api/v1/auth/begin: %v", err)
	}
	var beginOut struct {
		HandshakeID     string          `json:"handshake_id"`
		SEph            string          `json:"s_eph"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
		HandshakeTag    string          `json:"handshake_tag"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&beginOut); err != nil {
		t.Fatalf("decode auth/begin: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("auth/begin status %d", resp.StatusCode)
	}

	var waOpts struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(beginOut.WebAuthnOptions, &waOpts); err != nil {
		t.Fatalf("unmarshal webauthn_options: %v", err)
	}
	challenge, err := base64.RawURLEncoding.DecodeString(waOpts.Challenge)
	if err != nil {
		t.Fatalf("decode challenge: %v", err)
	}
	sEphBytes, err := base64.RawURLEncoding.DecodeString(beginOut.SEph)
	if err != nil {
		t.Fatalf("decode s_eph: %v", err)
	}
	var sEphPub [32]byte
	copy(sEphPub[:], sEphBytes)

	clientKeys, err := agycrypto.DeriveClientSession(clientStatic.Private, cEph.Private, st.ServerKey().Public, sEphPub, challenge)
	if err != nil {
		t.Fatalf("DeriveClientSession: %v", err)
	}
	tagBytes, err := base64.RawURLEncoding.DecodeString(beginOut.HandshakeTag)
	if err != nil {
		t.Fatalf("decode handshake_tag: %v", err)
	}
	if !agycrypto.VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, sEphPub, challenge, tagBytes) {
		t.Fatalf("VerifyHandshakeTag failed")
	}

	// Step 2: /api/v1/auth/finish (seq=0 E2EE)
	hsCipher := agycrypto.NewFrameCipher(beginOut.HandshakeID, clientKeys.ClientToServer, clientKeys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	finFrame, err := hsCipher.EncryptWithSeq(0, []byte(`{"assertion":"ok"}`))
	if err != nil {
		t.Fatalf("encrypt auth/finish: %v", err)
	}
	finReqBody, _ := json.Marshal(map[string]string{
		"handshake_id": beginOut.HandshakeID,
		"frame":        base64.RawURLEncoding.EncodeToString(finFrame),
	})
	finResp, err := http.Post(ts.URL+"/api/v1/auth/finish", "application/json", bytes.NewReader(finReqBody))
	if err != nil {
		t.Fatalf("POST /api/v1/auth/finish: %v", err)
	}
	var finOut struct {
		Frame string `json:"frame"`
	}
	if err := json.NewDecoder(finResp.Body).Decode(&finOut); err != nil {
		t.Fatalf("decode auth/finish: %v", err)
	}
	_ = finResp.Body.Close()
	if finResp.StatusCode != http.StatusOK {
		t.Fatalf("auth/finish status %d", finResp.StatusCode)
	}
	finEncBytes, _ := base64.RawURLEncoding.DecodeString(finOut.Frame)
	finPlain, err := hsCipher.DecryptWithSeq(0, finEncBytes)
	if err != nil {
		t.Fatalf("decrypt auth/finish response: %v", err)
	}
	var sessionInfo struct {
		SID         string `json:"sid"`
		ResumeToken string `json:"resume_token"`
		ExpiresAt   string `json:"expires_at"`
	}
	if err := json.Unmarshal(finPlain, &sessionInfo); err != nil {
		t.Fatalf("unmarshal sessionInfo: %v", err)
	}

	// Step 3: Connect WebSocket /ws?sid=... and send E2EE RPCs
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?sid=" + sessionInfo.SID
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	wsCipher := agycrypto.NewFrameCipher(sessionInfo.SID, clientKeys.ClientToServer, clientKeys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)

	sendRPC := func(c *websocket.Conn, fc *agycrypto.FrameCipher, id, method string, params any) {
		t.Helper()
		reqBytes, err := json.Marshal(map[string]any{
			"type":   "request",
			"id":     id,
			"method": method,
			"params": params,
		})
		if err != nil {
			t.Fatalf("marshal rpc: %v", err)
		}
		enc, err := fc.Encrypt(reqBytes)
		if err != nil {
			t.Fatalf("encrypt rpc: %v", err)
		}
		if err := c.Write(ctx, websocket.MessageBinary, enc); err != nil {
			t.Fatalf("ws write: %v", err)
		}
	}

	readDecrypted := func(c *websocket.Conn, fc *agycrypto.FrameCipher) map[string]any {
		t.Helper()
		msgType, raw, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		if msgType != websocket.MessageBinary {
			t.Fatalf("expected binary frame, got %v (plaintext leak!)", msgType)
		}
		// Assert raw wire bytes are NOT plaintext JSON.
		if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			t.Fatalf("plaintext JSON crossed the wire: %s", string(raw))
		}
		plain, err := fc.Decrypt(raw)
		if err != nil {
			t.Fatalf("decrypt server frame: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(plain, &out); err != nil {
			t.Fatalf("unmarshal decrypted frame: %v", err)
		}
		return out
	}

	// RPC 1: swap.snapshot
	sendRPC(conn, wsCipher, "rpc-1", "swap.snapshot", map[string]any{})
	resp1 := readDecrypted(conn, wsCipher)
	if resp1["type"] != "response" || resp1["id"] != "rpc-1" {
		t.Fatalf("unexpected swap.snapshot response: %v", resp1)
	}
	res1 := resp1["result"].(map[string]any)
	snap1 := res1["snapshot"].(map[string]any)
	if snap1["active_email"] != "pro1@example.com" {
		t.Fatalf("unexpected active_email: %v", snap1["active_email"])
	}

	// RPC 2: desktop.list
	sendRPC(conn, wsCipher, "rpc-2", "desktop.list", map[string]any{"limit": 10})
	resp2 := readDecrypted(conn, wsCipher)
	if resp2["type"] != "response" || resp2["id"] != "rpc-2" {
		t.Fatalf("unexpected desktop.list response: %v", resp2)
	}
	convs := resp2["result"].(map[string]any)["conversations"].([]any)
	if len(convs) != 1 || convs[0].(map[string]any)["title"] != "Desktop task" {
		t.Fatalf("unexpected desktop.list result: %v", resp2)
	}

	// RPC 3: sessions.create + acp.prompt so ring buffer has events
	sendRPC(conn, wsCipher, "rpc-3", "sessions.create", map[string]any{"project_path": projDir})
	resp3 := readDecrypted(conn, wsCipher)
	threadID := resp3["result"].(map[string]any)["session"].(map[string]any)["thread_id"].(string)

	sendRPC(conn, wsCipher, "rpc-4", "acp.prompt", map[string]any{"thread_id": threadID, "text": "hello"})
	var lastEventID float64
	gotPromptResp := false
	gotTurnDone := false
	for !(gotPromptResp && gotTurnDone) {
		msg := readDecrypted(conn, wsCipher)
		switch msg["type"] {
		case "response":
			if msg["id"] == "rpc-4" {
				gotPromptResp = true
			}
		case "event":
			if msg["name"] == "acp.event" {
				ev := msg["event"].(map[string]any)
				if id, ok := ev["event_id"].(float64); ok && id > lastEventID {
					lastEventID = id
				}
				if ev["kind"] == "turn_done" {
					gotTurnDone = true
				}
			}
		}
	}

	// Disconnect WS cleanly.
	_ = conn.Close(websocket.StatusNormalClosure, "handoff")

	// Emit a new event while disconnected!
	factory.mu.Lock()
	workerProc := factory.workers[len(factory.workers)-1]
	factory.mu.Unlock()
	workerProc.EmitSessionUpdate(map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "missed while offline"},
	})
	// Wait briefly for ACP supervisor to ingest into ring buffer.
	time.Sleep(100 * time.Millisecond)

	// Step 4: Resume session via /api/v1/auth/resume
	resumeC2S, err := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-resume-c2s:"+sessionInfo.SID)
	if err != nil {
		t.Fatalf("DeriveSubkey resume c2s: %v", err)
	}
	resumeS2C, err := agycrypto.DeriveSubkey(clientKeys.ServerToClient, "agyremote-v1-resume-s2c:"+sessionInfo.SID)
	if err != nil {
		t.Fatalf("DeriveSubkey resume s2c: %v", err)
	}
	resumeCipher := agycrypto.NewFrameCipher("resume:"+sessionInfo.SID, resumeC2S, resumeS2C, agycrypto.DirC2S, agycrypto.DirS2C)
	proofPlain, _ := json.Marshal(map[string]string{"resume_token": sessionInfo.ResumeToken})
	proofFrame, err := resumeCipher.EncryptWithSeq(1, proofPlain)
	if err != nil {
		t.Fatalf("encrypt resume proof: %v", err)
	}
	resumeReq, _ := json.Marshal(map[string]any{
		"old_sid":    sessionInfo.SID,
		"resume_seq": 1,
		"proof":      base64.RawURLEncoding.EncodeToString(proofFrame),
	})
	resResp, err := http.Post(ts.URL+"/api/v1/auth/resume", "application/json", bytes.NewReader(resumeReq))
	if err != nil {
		t.Fatalf("POST /api/v1/auth/resume: %v", err)
	}
	var resOut struct {
		Frame string `json:"frame"`
	}
	if err := json.NewDecoder(resResp.Body).Decode(&resOut); err != nil {
		t.Fatalf("decode auth/resume: %v", err)
	}
	_ = resResp.Body.Close()
	if resResp.StatusCode != http.StatusOK {
		t.Fatalf("auth/resume status %d", resResp.StatusCode)
	}
	resEnc, _ := base64.RawURLEncoding.DecodeString(resOut.Frame)
	resPlain, err := resumeCipher.DecryptWithSeq(1, resEnc)
	if err != nil {
		t.Fatalf("decrypt auth/resume: %v", err)
	}
	var resumed struct {
		SID string `json:"sid"`
	}
	if err := json.Unmarshal(resPlain, &resumed); err != nil {
		t.Fatalf("unmarshal resumed: %v", err)
	}

	// Step 5: Reconnect WS with rotated subkeys and request replay
	wsC2S, _ := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-ws-c2s:"+resumed.SID)
	wsS2C, _ := agycrypto.DeriveSubkey(clientKeys.ServerToClient, "agyremote-v1-ws-s2c:"+resumed.SID)
	newWsCipher := agycrypto.NewFrameCipher(resumed.SID, wsC2S, wsS2C, agycrypto.DirC2S, agycrypto.DirS2C)

	newWsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?sid=" + resumed.SID
	conn2, _, err := websocket.Dial(ctx, newWsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial resumed: %v", err)
	}
	defer conn2.Close(websocket.StatusNormalClosure, "done")

	sendRPC(conn2, newWsCipher, "rpc-replay", "replay", map[string]any{
		"thread_id":      threadID,
		"after_event_id": uint64(lastEventID),
	})
	replayMsg := readDecrypted(conn2, newWsCipher)
	if replayMsg["type"] != "response" || replayMsg["id"] != "rpc-replay" {
		t.Fatalf("unexpected replay response: %v", replayMsg)
	}
	events := replayMsg["result"].(map[string]any)["events"].([]any)
	if len(events) == 0 {
		t.Fatalf("expected missed event in replay, got 0")
	}
	ev0 := events[0].(map[string]any)
	payload := ev0["payload"].(map[string]any)
	if payload["text"] != "missed while offline" {
		t.Fatalf("expected missed offline text in replay, got %v", ev0)
	}
}

func TestWebSocketRejectsInvalidSessionAndPlaintextFrames(t *testing.T) {
	srv, _, st, _, _ := newTestServerEnv(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/ws?sid=nonexistent")
	if err != nil {
		t.Fatalf("GET /ws?sid=nonexistent: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid sid, got %d", resp.StatusCode)
	}

	// Perform valid login and send a plaintext MessageText frame; server must reject & close.
	clientStatic, _ := agycrypto.GenerateKeyPair()
	deviceID := "dev-plaintext-check"
	_ = st.SaveDevice(store.PairedDevice{
		ID:             deviceID,
		Name:           "Plaintext Check",
		DevicePub:      clientStatic.Public,
		CredentialID:   []byte("cred-" + deviceID),
		CredentialJSON: []byte(`{"id":"cred"}`),
		PairedAt:       time.Now().UTC(),
	})

	sid, _, _ := loginTestClient(t, ts.URL, st, deviceID, clientStatic)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?sid=" + sid
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.CloseNow()

	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"request"}`)); err != nil {
		t.Fatalf("write text frame: %v", err)
	}
	if _, _, readErr := conn.Read(ctx); readErr == nil {
		t.Fatalf("expected server to close connection on plaintext text frame")
	}
}

func TestLogoutImmediatelyClosesActiveWebSocket(t *testing.T) {
	srv, _, st, _, _ := newTestServerEnv(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	clientStatic, _ := agycrypto.GenerateKeyPair()
	deviceID := "dev-logout-check"
	_ = st.SaveDevice(store.PairedDevice{
		ID:             deviceID,
		Name:           "Logout Check",
		DevicePub:      clientStatic.Public,
		CredentialID:   []byte("cred-" + deviceID),
		CredentialJSON: []byte(`{"id":"cred"}`),
		PairedAt:       time.Now().UTC(),
	})

	sid, resumeToken, clientKeys := loginTestClient(t, ts.URL, st, deviceID, clientStatic)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?sid=" + sid
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.CloseNow()

	readDone := make(chan error, 1)
	go func() {
		_, _, rErr := conn.Read(ctx)
		readDone <- rErr
	}()

	// Execute E2EE /api/v1/auth/logout.
	logoutKey, err := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-logout:"+sid)
	if err != nil {
		t.Fatalf("DeriveSubkey logout: %v", err)
	}
	logoutCipher := agycrypto.NewFrameCipher("logout:"+sid, logoutKey, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	plain, _ := json.Marshal(map[string]string{"resume_token": resumeToken})
	frame, err := logoutCipher.EncryptWithSeq(0, plain)
	if err != nil {
		t.Fatalf("encrypt logout: %v", err)
	}
	body, _ := json.Marshal(map[string]string{
		"sid":   sid,
		"frame": base64.RawURLEncoding.EncodeToString(frame),
	})
	resp, err := http.Post(ts.URL+"/api/v1/auth/logout", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/v1/auth/logout: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout status %d", resp.StatusCode)
	}

	select {
	case rErr := <-readDone:
		if rErr == nil {
			t.Fatalf("expected active WS to close after logout")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for WS close on logout")
	}
}

func TestWorkspaceGitDesktopAndSwapRPCs(t *testing.T) {
	srv, _, st, _, projDir := newTestServerEnv(t)
	if err := os.WriteFile(filepath.Join(projDir, "hello.txt"), []byte("world\n"), 0o644); err != nil {
		t.Fatalf("write project file: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	clientStatic, _ := agycrypto.GenerateKeyPair()
	deviceID := "dev-rpc-suite"
	_ = st.SaveDevice(store.PairedDevice{
		ID:             deviceID,
		Name:           "RPC Suite",
		DevicePub:      clientStatic.Public,
		CredentialID:   []byte("cred-" + deviceID),
		CredentialJSON: []byte(`{"id":"cred"}`),
		PairedAt:       time.Now().UTC(),
	})

	sid, _, clientKeys := loginTestClient(t, ts.URL, st, deviceID, clientStatic)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/ws?sid="+sid, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	fc := agycrypto.NewFrameCipher(sessionOrEmpty(sid), clientKeys.ClientToServer, clientKeys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)

	call := func(id, method string, params any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"type": "request", "id": id, "method": method, "params": params})
		enc, err := fc.Encrypt(b)
		if err != nil {
			t.Fatalf("encrypt %s: %v", method, err)
		}
		if err := conn.Write(ctx, websocket.MessageBinary, enc); err != nil {
			t.Fatalf("write %s: %v", method, err)
		}
		for {
			mt, raw, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read %s: %v", method, err)
			}
			if mt != websocket.MessageBinary {
				t.Fatalf("non-binary frame")
			}
			pt, err := fc.Decrypt(raw)
			if err != nil {
				t.Fatalf("decrypt %s: %v", method, err)
			}
			var msg map[string]any
			_ = json.Unmarshal(pt, &msg)
			if msg["type"] == "response" && msg["id"] == id {
				return msg
			}
		}
	}

	rProj := call("1", "workspace.projects", map[string]any{})
	projs := rProj["result"].(map[string]any)["projects"].([]any)
	if len(projs) != 1 || projs[0].(map[string]any)["name"] != "demo" {
		t.Fatalf("unexpected workspace.projects: %v", rProj)
	}

	rSearch := call("2", "workspace.files.search", map[string]any{"project_path": projDir, "query": "hello"})
	files := rSearch["result"].(map[string]any)["files"].([]any)
	if len(files) != 1 || files[0] != "hello.txt" {
		t.Fatalf("unexpected workspace.files.search: %v", rSearch)
	}

	rTrans := call("3", "desktop.transcript", map[string]any{"conv_id": "conv-desktop-1"})
	entries := rTrans["result"].(map[string]any)["entries"].([]any)
	if len(entries) != 1 || entries[0].(map[string]any)["content"] != "Desktop task" {
		t.Fatalf("unexpected desktop.transcript: %v", rTrans)
	}

	rUnknown := call("4", "no.such.method", map[string]any{})
	errObj := rUnknown["error"].(map[string]any)
	if errObj["code"] != "unknown_method" {
		t.Fatalf("expected unknown_method, got %v", rUnknown)
	}
}

func TestSwapNextRoutesThroughSupervisorAndBroadcastsSwapUpdated(t *testing.T) {
	srv, _, st, factory, projDir := newTestServerEnv(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	clientStatic, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	if err := st.SaveDevice(store.PairedDevice{
		ID:             "dev-swap-next",
		Name:           "Pixel",
		DevicePub:      clientStatic.Public,
		CredentialID:   []byte("cred-swap-next"),
		CredentialJSON: []byte(`{"id":"cred-swap-next"}`),
		PairedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}

	sid, _, keys := loginTestClient(t, ts.URL, st, "dev-swap-next", clientStatic)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?sid=" + sid
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.CloseNow()

	wsCipher := agycrypto.NewFrameCipher(sid, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	sendRPC := func(id, method string, params any) {
		b, _ := json.Marshal(map[string]any{"type": "request", "id": id, "method": method, "params": params})
		f, _ := wsCipher.Encrypt(b)
		if err := conn.Write(ctx, websocket.MessageBinary, f); err != nil {
			t.Fatalf("ws write: %v", err)
		}
	}
	readFrame := func() map[string]any {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		plain, err := wsCipher.Decrypt(raw)
		if err != nil {
			t.Fatalf("decrypt: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(plain, &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out
	}

	// Create an idle ACP session first.
	sendRPC("1", "sessions.create", map[string]any{"project_path": projDir})
	var threadID string
	for {
		msg := readFrame()
		if msg["type"] == "response" && msg["id"] == "1" {
			threadID = msg["result"].(map[string]any)["session"].(map[string]any)["thread_id"].(string)
			break
		}
	}

	// Call swap.next and verify:
	// 1) RPC returns pro2@example.com
	// 2) swap.updated event is broadcast
	// 3) acp.Supervisor reloaded the idle worker onto pro2@example.com (workers count == 2)
	sendRPC("2", "swap.next", map[string]any{})
	var gotResp, gotSwapEvent bool
	for !(gotResp && gotSwapEvent) {
		msg := readFrame()
		if msg["type"] == "response" && msg["id"] == "2" {
			snap := msg["result"].(map[string]any)["snapshot"].(map[string]any)
			if snap["active_email"] != "pro2@example.com" {
				t.Fatalf("swap.next active_email = %v, want pro2@example.com", snap["active_email"])
			}
			gotResp = true
		} else if msg["type"] == "event" && msg["name"] == "swap.updated" {
			snap := msg["event"].(map[string]any)
			if snap["active_email"] == "pro2@example.com" {
				gotSwapEvent = true
			}
		}
	}

	factory.mu.Lock()
	workerCount := len(factory.workers)
	factory.mu.Unlock()
	if workerCount != 2 {
		t.Fatalf("expected acp.Supervisor to reload idle session worker after swap.next (workers=%d, want 2)", workerCount)
	}

	// Verify session summary shows updated bound_account.
	sendRPC("3", "sessions.list", map[string]any{})
	for {
		msg := readFrame()
		if msg["type"] == "response" && msg["id"] == "3" {
			sessions := msg["result"].(map[string]any)["sessions"].([]any)
			found := false
			for _, s := range sessions {
				sm := s.(map[string]any)
				if sm["thread_id"] == threadID {
					found = true
					if sm["bound_account"] != "pro2@example.com" {
						t.Fatalf("bound_account = %v, want pro2@example.com", sm["bound_account"])
					}
				}
			}
			if !found {
				t.Fatalf("thread %s missing from sessions.list", threadID)
			}
			break
		}
	}
}

func sessionOrEmpty(s string) string { return s }

func loginTestClient(t *testing.T, baseURL string, st *store.Store, deviceID string, clientStatic agycrypto.KeyPair) (string, string, agycrypto.SessionKeys) {
	t.Helper()
	cEph, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	beginBody, _ := json.Marshal(map[string]string{
		"device_id": deviceID,
		"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
	})
	resp, err := http.Post(baseURL+"/api/v1/auth/begin", "application/json", bytes.NewReader(beginBody))
	if err != nil {
		t.Fatalf("auth/begin: %v", err)
	}
	var beginOut struct {
		HandshakeID     string          `json:"handshake_id"`
		SEph            string          `json:"s_eph"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
		HandshakeTag    string          `json:"handshake_tag"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&beginOut)
	_ = resp.Body.Close()

	var waOpts struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(beginOut.WebAuthnOptions, &waOpts)
	ch, _ := base64.RawURLEncoding.DecodeString(waOpts.Challenge)
	sEphRaw, _ := base64.RawURLEncoding.DecodeString(beginOut.SEph)
	var sEphPub [32]byte
	copy(sEphPub[:], sEphRaw)

	keys, err := agycrypto.DeriveClientSession(clientStatic.Private, cEph.Private, st.ServerKey().Public, sEphPub, ch)
	if err != nil {
		t.Fatalf("DeriveClientSession: %v", err)
	}

	hsCipher := agycrypto.NewFrameCipher(beginOut.HandshakeID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	finFrame, _ := hsCipher.EncryptWithSeq(0, []byte(`{"assertion":"ok"}`))
	finBody, _ := json.Marshal(map[string]string{
		"handshake_id": beginOut.HandshakeID,
		"frame":        base64.RawURLEncoding.EncodeToString(finFrame),
	})
	finResp, err := http.Post(baseURL+"/api/v1/auth/finish", "application/json", bytes.NewReader(finBody))
	if err != nil {
		t.Fatalf("auth/finish: %v", err)
	}
	var finOut struct {
		Frame string `json:"frame"`
	}
	_ = json.NewDecoder(finResp.Body).Decode(&finOut)
	_ = finResp.Body.Close()

	finRaw, _ := base64.RawURLEncoding.DecodeString(finOut.Frame)
	finPlain, err := hsCipher.DecryptWithSeq(0, finRaw)
	if err != nil {
		t.Fatalf("decrypt finish: %v", err)
	}
	var info struct {
		SID         string `json:"sid"`
		ResumeToken string `json:"resume_token"`
	}
	_ = json.Unmarshal(finPlain, &info)
	return info.SID, info.ResumeToken, keys
}

func TestWebSocketOriginPatternsRespectConfiguredRPID(t *testing.T) {
	srv, _, st, _, _ := newTestServerEnv(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	clientStatic, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	if err := st.SaveDevice(store.PairedDevice{
		ID:             "dev-origin-check",
		Name:           "Pixel",
		DevicePub:      clientStatic.Public,
		CredentialID:   []byte("cred-origin-check"),
		CredentialJSON: []byte(`{"id":"cred-origin-check"}`),
		PairedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}

	sid, _, _ := loginTestClient(t, ts.URL, st, "dev-origin-check", clientStatic)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?sid=" + sid

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Configured RPID origin must be accepted.
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://rc.example.com"}},
	})
	if err != nil {
		t.Fatalf("expected configured RPID origin to be accepted: %v", err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "ok")

	// Unrelated origin must be rejected.
	if badConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example.net"}},
	}); err == nil {
		_ = badConn.CloseNow()
		t.Fatalf("expected unrelated origin to be rejected")
	}
}

func TestHTTPCookieAuthRoutesAndWS(t *testing.T) {
	tmp := t.TempDir()
	statePath := filepath.Join(tmp, "state.json")
	st1, err := store.Open(statePath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	authMgr1, err := auth.NewManager(auth.Config{
		RPID:      "rc.example.com",
		RPName:    "AgyRemote",
		RPOrigins: []string{"https://rc.example.com"},
	}, st1, &testWebAuthnVerifier{})
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}

	clientStatic, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	if err := st1.SaveDevice(store.PairedDevice{
		ID:             "dev-http-cookie",
		Name:           "Pixel",
		DevicePub:      clientStatic.Public,
		CredentialID:   []byte("cred-http-cookie"),
		CredentialJSON: []byte(`{"id":"cred-http-cookie"}`),
		PairedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}

	srv1 := NewServer(Deps{Auth: authMgr1, Store: st1, RPID: "rc.example.com"})
	ts1 := httptest.NewServer(srv1.Handler())
	defer ts1.Close()

	// Step 1: regular passkey login to mint session_cookie.
	cEph1, _ := agycrypto.GenerateKeyPair()
	beginBody1, _ := json.Marshal(map[string]string{
		"device_id": "dev-http-cookie",
		"c_eph":     base64.RawURLEncoding.EncodeToString(cEph1.Public[:]),
	})
	resp1, err := http.Post(ts1.URL+"/api/v1/auth/begin", "application/json", bytes.NewReader(beginBody1))
	if err != nil {
		t.Fatalf("auth/begin: %v", err)
	}
	var beginOut1 struct {
		HandshakeID     string          `json:"handshake_id"`
		SEph            string          `json:"s_eph"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
	}
	_ = json.NewDecoder(resp1.Body).Decode(&beginOut1)
	_ = resp1.Body.Close()

	var waOpts struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(beginOut1.WebAuthnOptions, &waOpts)
	ch1, _ := base64.RawURLEncoding.DecodeString(waOpts.Challenge)
	sEph1Raw, _ := base64.RawURLEncoding.DecodeString(beginOut1.SEph)
	var sEph1 [32]byte
	copy(sEph1[:], sEph1Raw)
	keys1, err := agycrypto.DeriveClientSession(clientStatic.Private, cEph1.Private, st1.ServerKey().Public, sEph1, ch1)
	if err != nil {
		t.Fatalf("DeriveClientSession 1: %v", err)
	}
	hc1 := agycrypto.NewFrameCipher(beginOut1.HandshakeID, keys1.ClientToServer, keys1.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	finFrame1, _ := hc1.EncryptWithSeq(0, []byte(`{"assertion":"ok"}`))
	finBody1, _ := json.Marshal(map[string]string{
		"handshake_id": beginOut1.HandshakeID,
		"frame":        base64.RawURLEncoding.EncodeToString(finFrame1),
	})
	finResp1, err := http.Post(ts1.URL+"/api/v1/auth/finish", "application/json", bytes.NewReader(finBody1))
	if err != nil {
		t.Fatalf("auth/finish: %v", err)
	}
	var finOut1 struct {
		Frame string `json:"frame"`
	}
	_ = json.NewDecoder(finResp1.Body).Decode(&finOut1)
	_ = finResp1.Body.Close()
	finRaw1, _ := base64.RawURLEncoding.DecodeString(finOut1.Frame)
	finPlain1, err := hc1.DecryptWithSeq(0, finRaw1)
	if err != nil {
		t.Fatalf("decrypt auth/finish: %v", err)
	}
	var session1 struct {
		SessionCookie string `json:"session_cookie"`
	}
	_ = json.Unmarshal(finPlain1, &session1)
	if session1.SessionCookie == "" {
		t.Fatalf("expected session_cookie from /api/v1/auth/finish")
	}

	// Step 2: Simulate daemon restart with new store, new auth.Manager, new Server.
	st2, err := store.Open(statePath)
	if err != nil {
		t.Fatalf("store.Open(restart): %v", err)
	}
	authMgr2, err := auth.NewManager(auth.Config{
		RPID:      "rc.example.com",
		RPName:    "AgyRemote",
		RPOrigins: []string{"https://rc.example.com"},
	}, st2, &testWebAuthnVerifier{})
	if err != nil {
		t.Fatalf("auth.NewManager(restart): %v", err)
	}
	srv2 := NewServer(Deps{Auth: authMgr2, Store: st2, RPID: "rc.example.com"})
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()

	cEph2, _ := agycrypto.GenerateKeyPair()
	cbBody, _ := json.Marshal(map[string]string{
		"device_id": "dev-http-cookie",
		"c_eph":     base64.RawURLEncoding.EncodeToString(cEph2.Public[:]),
	})
	cbResp, err := http.Post(ts2.URL+"/api/v1/auth/cookie/begin", "application/json", bytes.NewReader(cbBody))
	if err != nil {
		t.Fatalf("auth/cookie/begin: %v", err)
	}
	if cbResp.StatusCode != http.StatusOK {
		t.Fatalf("auth/cookie/begin status %d", cbResp.StatusCode)
	}
	var cbOut struct {
		HandshakeID  string `json:"handshake_id"`
		SEph         string `json:"s_eph"`
		Challenge    string `json:"challenge"`
		HandshakeTag string `json:"handshake_tag"`
	}
	_ = json.NewDecoder(cbResp.Body).Decode(&cbOut)
	_ = cbResp.Body.Close()

	sEph2Raw, _ := base64.RawURLEncoding.DecodeString(cbOut.SEph)
	var sEph2 [32]byte
	copy(sEph2[:], sEph2Raw)
	ch2, _ := base64.RawURLEncoding.DecodeString(cbOut.Challenge)
	tag2, _ := base64.RawURLEncoding.DecodeString(cbOut.HandshakeTag)
	keys2, err := agycrypto.DeriveClientSession(clientStatic.Private, cEph2.Private, st2.ServerKey().Public, sEph2, ch2)
	if err != nil {
		t.Fatalf("DeriveClientSession 2: %v", err)
	}
	if !agycrypto.VerifyHandshakeTag(keys2.TagKey, "dev-http-cookie", cEph2.Public, sEph2, ch2, tag2) {
		t.Fatalf("cookie handshake_tag mismatch")
	}

	hc2 := agycrypto.NewFrameCipher(cbOut.HandshakeID, keys2.ClientToServer, keys2.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	cfPlainReq, _ := json.Marshal(map[string]string{"session_cookie": session1.SessionCookie})
	cfFrame, _ := hc2.EncryptWithSeq(0, cfPlainReq)
	cfBody, _ := json.Marshal(map[string]string{
		"handshake_id": cbOut.HandshakeID,
		"frame":        base64.RawURLEncoding.EncodeToString(cfFrame),
	})
	cfResp, err := http.Post(ts2.URL+"/api/v1/auth/cookie/finish", "application/json", bytes.NewReader(cfBody))
	if err != nil {
		t.Fatalf("auth/cookie/finish: %v", err)
	}
	if cfResp.StatusCode != http.StatusOK {
		t.Fatalf("auth/cookie/finish status %d", cfResp.StatusCode)
	}
	var cfOut struct {
		Frame string `json:"frame"`
	}
	_ = json.NewDecoder(cfResp.Body).Decode(&cfOut)
	_ = cfResp.Body.Close()
	cfRaw, _ := base64.RawURLEncoding.DecodeString(cfOut.Frame)
	cfPlain, err := hc2.DecryptWithSeq(0, cfRaw)
	if err != nil {
		t.Fatalf("decrypt auth/cookie/finish: %v", err)
	}
	var session2 struct {
		SID         string `json:"sid"`
		ResumeToken string `json:"resume_token"`
	}
	_ = json.Unmarshal(cfPlain, &session2)
	if session2.SID == "" {
		t.Fatalf("expected sid from cookie/finish")
	}

	// Step 3: Verify WS connection works with cookie-authenticated session.
	wsURL := "ws" + strings.TrimPrefix(ts2.URL, "http") + "/ws?sid=" + session2.SID
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://rc.example.com"}},
	})
	if err != nil {
		t.Fatalf("ws dial after cookie auth: %v", err)
	}
	wsCipher := agycrypto.NewFrameCipher(session2.SID, keys2.ClientToServer, keys2.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	pingFrame, _ := wsCipher.Encrypt([]byte(`{"type":"request","id":"p-1","method":"unknown.ping","params":{}}`))
	if err := conn.Write(ctx, websocket.MessageBinary, pingFrame); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_, respBytes, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("ws read: %v", err)
	}
	respPlain, err := wsCipher.Decrypt(respBytes)
	if err != nil || !strings.Contains(string(respPlain), "unknown_method") {
		t.Fatalf("unexpected decrypted ws response: err=%v plain=%q", err, respPlain)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "ok")

	// Step 4: Logout with revoke_cookie=true causes subsequent cookie/begin to return 401.
	logoutKey, _ := agycrypto.DeriveSubkey(keys2.ClientToServer, "agyremote-v1-logout:"+session2.SID)
	logoutCipher := agycrypto.NewFrameCipher("logout:"+session2.SID, logoutKey, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	logoutPlain, _ := json.Marshal(map[string]any{"resume_token": session2.ResumeToken, "revoke_cookie": true})
	logoutFrame, _ := logoutCipher.EncryptWithSeq(0, logoutPlain)
	logoutBody, _ := json.Marshal(map[string]string{
		"sid":   session2.SID,
		"frame": base64.RawURLEncoding.EncodeToString(logoutFrame),
	})
	logoutResp, err := http.Post(ts2.URL+"/api/v1/auth/logout", "application/json", bytes.NewReader(logoutBody))
	if err != nil || logoutResp.StatusCode != http.StatusOK {
		t.Fatalf("logout failed: err=%v status=%v", err, logoutResp)
	}
	_ = logoutResp.Body.Close()

	cbRespAfter, err := http.Post(ts2.URL+"/api/v1/auth/cookie/begin", "application/json", bytes.NewReader(cbBody))
	if err != nil {
		t.Fatalf("cookie/begin after revoke: %v", err)
	}
	_ = cbRespAfter.Body.Close()
	if cbRespAfter.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout revoke_cookie=true, got %d", cbRespAfter.StatusCode)
	}
}
