package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agyremote/daemon/internal/auth"
	agycrypto "agyremote/daemon/internal/crypto"
	"agyremote/daemon/internal/server"
	"agyremote/daemon/internal/store"
)

func TestValidateListenAddressEnforcesLoopback(t *testing.T) {
	if err := validateListenAddress("127.0.0.1:44290", false); err != nil {
		t.Fatalf("expected 127.0.0.1 to be allowed: %v", err)
	}
	if err := validateListenAddress("localhost:44290", false); err != nil {
		t.Fatalf("expected localhost to be allowed: %v", err)
	}
	if err := validateListenAddress("[::1]:44290", false); err != nil {
		t.Fatalf("expected ::1 to be allowed: %v", err)
	}
	if err := validateListenAddress("0.0.0.0:44290", false); err == nil {
		t.Fatalf("expected 0.0.0.0 to be rejected without --allow-non-loopback")
	}
	if err := validateListenAddress("0.0.0.0:44290", true); err != nil {
		t.Fatalf("expected 0.0.0.0 to be allowed with --allow-non-loopback: %v", err)
	}
}

func TestResolveAPKKeyHashFromSigningPropertiesAndEnv(t *testing.T) {
	stateDir := t.TempDir()
	props := "# release signing\napK=ignored\napkKeyHash=android:apk-key-hash:TestHash123\n"
	if err := os.WriteFile(filepath.Join(stateDir, "signing.properties"), []byte(props), 0o600); err != nil {
		t.Fatalf("write signing.properties: %v", err)
	}

	got := resolveAPKKeyHash("", stateDir)
	if got != "android:apk-key-hash:TestHash123" {
		t.Fatalf("unexpected apkKeyHash from file: %q", got)
	}

	origins := buildRPOrigins("rc.example.com", got)
	if len(origins) != 2 || origins[0] != "android:apk-key-hash:TestHash123" || origins[1] != "https://rc.example.com" {
		t.Fatalf("unexpected RPOrigins: %v", origins)
	}

	t.Setenv("AGY_REMOTE_APK_KEY_HASH", "android:apk-key-hash:EnvOverride")
	if envGot := resolveAPKKeyHash("", stateDir); envGot != "android:apk-key-hash:EnvOverride" {
		t.Fatalf("expected env override, got %q", envGot)
	}
}

func TestResolveRPIDAndWorkspaceRootPriority(t *testing.T) {
	stateDir := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("AGY_REMOTE_RP_ID", "")
	t.Setenv("AGY_REMOTE_WORKSPACE_ROOT", "")

	// Default RP ID when nothing is configured.
	if got := resolveRPID("", stateDir); got != "rc.example.com" {
		t.Fatalf("default resolveRPID = %q, want rc.example.com", got)
	}

	// signing.properties rpId overrides default.
	props := "rpId=prop.example.com\n"
	if err := os.WriteFile(filepath.Join(stateDir, "signing.properties"), []byte(props), 0o600); err != nil {
		t.Fatalf("write signing.properties: %v", err)
	}
	if got := resolveRPID("", stateDir); got != "prop.example.com" {
		t.Fatalf("signing.properties resolveRPID = %q, want prop.example.com", got)
	}

	// Env AGY_REMOTE_RP_ID overrides signing.properties.
	t.Setenv("AGY_REMOTE_RP_ID", "env.example.com")
	if got := resolveRPID("", stateDir); got != "env.example.com" {
		t.Fatalf("env resolveRPID = %q, want env.example.com", got)
	}

	// Explicit --rp-id flag overrides env.
	if got := resolveRPID("flag.example.com", stateDir); got != "flag.example.com" {
		t.Fatalf("flag resolveRPID = %q, want flag.example.com", got)
	}

	// Workspace root priority: flag > env > workspace.DefaultAllowedRoot().
	if got := resolveWorkspaceRoot(""); got != fakeHome {
		t.Fatalf("default resolveWorkspaceRoot = %q, want %q", got, fakeHome)
	}
	t.Setenv("AGY_REMOTE_WORKSPACE_ROOT", "/workspace/env")
	if got := resolveWorkspaceRoot(""); got != "/workspace/env" {
		t.Fatalf("env resolveWorkspaceRoot = %q, want /workspace/env", got)
	}
	if got := resolveWorkspaceRoot("/workspace/flag"); got != "/workspace/flag" {
		t.Fatalf("flag resolveWorkspaceRoot = %q, want /workspace/flag", got)
	}
}

func TestAdminSocketPairDevicesAndRevoke(t *testing.T) {
	stateDir := t.TempDir()
	st, err := store.Open(filepath.Join(stateDir, "state.json"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	kp, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	if err := st.SaveDevice(store.PairedDevice{
		ID:             "dev-cli-1",
		Name:           "Pixel 9",
		DevicePub:      kp.Public,
		CredentialID:   []byte("cred-1"),
		CredentialJSON: []byte(`{"id":"cred-1"}`),
		PairedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}

	authMgr, err := auth.NewManager(auth.Config{
		RPID:      "rc.example.com",
		RPName:    "AgyRemote",
		RPOrigins: []string{"https://rc.example.com"},
	}, st, nil)
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}

	srv := server.NewServer(server.Deps{Auth: authMgr, Store: st})
	sockPath := filepath.Join(stateDir, "admin.sock")
	ln, adminSrv, err := startAdminServer(sockPath, authMgr, st, srv)
	if err != nil {
		t.Fatalf("startAdminServer: %v", err)
	}
	defer func() {
		_ = adminSrv.Close()
		_ = ln.Close()
	}()

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat admin.sock: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected admin.sock mode 0600, got %o", info.Mode().Perm())
	}

	var pairOut bytes.Buffer
	if err := runPair([]string{"--state-dir", stateDir}, &pairOut); err != nil {
		t.Fatalf("runPair: %v", err)
	}
	outStr := pairOut.String()
	if !strings.Contains(outStr, `"host":"rc.example.com"`) || !strings.Contains(outStr, "agyremote://pair?") {
		t.Fatalf("unexpected pair output:\n%s", outStr)
	}
	if strings.Contains(outStr, "\u2014") {
		t.Fatalf("pair output must not contain em-dash")
	}

	var devOut bytes.Buffer
	if err := runDevices([]string{"--state-dir", stateDir}, &devOut); err != nil {
		t.Fatalf("runDevices: %v", err)
	}
	if !strings.Contains(devOut.String(), "dev-cli-1") || !strings.Contains(devOut.String(), "Pixel 9") {
		t.Fatalf("unexpected devices output: %q", devOut.String())
	}

	// Verify JSON payload in pair output parses cleanly.
	lines := strings.Split(outStr, "\n")
	var jsonLine string
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "{") {
			jsonLine = strings.TrimSpace(l)
			break
		}
	}
	var parsed auth.PairingPayload
	if err := json.Unmarshal([]byte(jsonLine), &parsed); err != nil {
		t.Fatalf("parse printed QR json: %v (%q)", err, jsonLine)
	}
	if parsed.V != 1 || parsed.Host != "rc.example.com" || parsed.PairToken == "" || parsed.ServerPub == "" {
		t.Fatalf("invalid PairingPayload: %+v", parsed)
	}

	var revOut bytes.Buffer
	if err := runRevoke([]string{"--state-dir", stateDir, "dev-cli-1"}, &revOut); err != nil {
		t.Fatalf("runRevoke: %v", err)
	}
	if _, ok := st.GetDevice("dev-cli-1"); ok {
		t.Fatalf("expected dev-cli-1 to be deleted after revoke")
	}
}
