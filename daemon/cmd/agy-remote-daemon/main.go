package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mdp/qrterminal/v3"

	"agyremote/daemon/internal/acp"
	"agyremote/daemon/internal/auth"
	"agyremote/daemon/internal/desktop"
	"agyremote/daemon/internal/server"
	"agyremote/daemon/internal/store"
	"agyremote/daemon/internal/swap"
	"agyremote/daemon/internal/workspace"
)

const (
	defaultListenAddr = "127.0.0.1:44290"
	defaultRPID       = "rc.example.com"
	defaultRPName     = "AgyRemote"
	daemonVersion     = "1.0.0"
)

func main() {
	if err := runCLI(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func runCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("missing subcommand (expected: serve, pair, devices, revoke)")
	}

	sub := args[0]
	rest := args[1:]
	switch sub {
	case "serve":
		return runServe(rest, stdout)
	case "pair":
		return runPair(rest, stdout)
	case "devices":
		return runDevices(rest, stdout)
	case "revoke":
		return runRevoke(rest, stdout)
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", sub)
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage: agy-remote-daemon <subcommand> [flags]")
	_, _ = fmt.Fprintln(w, "Subcommands:")
	_, _ = fmt.Fprintln(w, "  serve                  Start the local E2EE daemon (default 127.0.0.1:44290)")
	_, _ = fmt.Fprintln(w, "  pair                   Open a 5-minute pairing window and print QR code")
	_, _ = fmt.Fprintln(w, "  devices                List paired mobile devices")
	_, _ = fmt.Fprintln(w, "  revoke <device-id>     Revoke a paired device and close active sessions")
}

func defaultStateDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".agy-remote"
	}
	return filepath.Join(home, ".config", "agy-remote")
}

func defaultBrainDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity", "brain")
}

func runServe(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	listen := fs.String("listen", defaultListenAddr, "TCP address to bind (loopback enforced)")
	allowNonLoopback := fs.Bool("allow-non-loopback", false, "Explicitly allow binding a non-loopback address")
	stateDir := fs.String("state-dir", defaultStateDir(), "Directory for 0600 daemon state and admin.sock")
	workspaceRoot := fs.String("workspace-root", "", "Allowed workspace root directory (env AGY_REMOTE_WORKSPACE_ROOT or default)")
	brainDir := fs.String("brain-dir", defaultBrainDir(), "Antigravity desktop brain directory")
	rpID := fs.String("rp-id", "", "WebAuthn Relying Party ID (env AGY_REMOTE_RP_ID, signing.properties rpId, or default)")
	rpName := fs.String("rp-name", defaultRPName, "WebAuthn Relying Party Display Name")
	apkKeyHash := fs.String("apk-key-hash", "", "Android APK signing key origin (android:apk-key-hash:...)")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if err := validateListenAddress(*listen, *allowNonLoopback); err != nil {
		return err
	}

	if err := os.MkdirAll(*stateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	_ = os.Chmod(*stateDir, 0o700)

	resolvedRPID := resolveRPID(*rpID, *stateDir)
	resolvedWorkspaceRoot := resolveWorkspaceRoot(*workspaceRoot)
	resolvedHash := resolveAPKKeyHash(*apkKeyHash, *stateDir)
	rpOrigins := buildRPOrigins(resolvedRPID, resolvedHash)

	st, err := store.Open(filepath.Join(*stateDir, "state.json"))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}

	authMgr, err := auth.NewManager(auth.Config{
		RPID:      resolvedRPID,
		RPName:    *rpName,
		RPOrigins: rpOrigins,
	}, st, nil)
	if err != nil {
		return fmt.Errorf("init auth manager: %w", err)
	}

	wsSvc, err := workspace.NewService(
		[]string{resolvedWorkspaceRoot},
		filepath.Join(*stateDir, "attachments"),
		workspace.DefaultMaxAttachBytes,
	)
	if err != nil {
		return fmt.Errorf("init workspace service: %w", err)
	}

	swapClient := swap.NewClient(nil)

	var srv *server.Server
	deskWatcher, err := desktop.NewWatcher(*brainDir, func(convID string, entry desktop.TranscriptEntry, turnFinished bool) {
		if srv != nil {
			srv.HandleDesktopUpdate(convID, entry, turnFinished)
		}
	})
	if err != nil {
		return fmt.Errorf("init desktop watcher: %w", err)
	}

	acpSup := acp.NewSupervisor(nil, swapClient, wsSvc, func(ev acp.SessionEvent) {
		if srv != nil {
			srv.HandleACPEvent(ev)
		}
	})
	acpSup.SetOnSwapUpdated(func(snap swap.Snapshot) {
		if srv != nil {
			srv.BroadcastSwapUpdated(snap)
		}
	})

	srv = server.NewServer(server.Deps{
		Auth:      authMgr,
		Store:     st,
		ACP:       acpSup,
		Swap:      swapClient,
		Workspace: wsSvc,
		Desktop:   deskWatcher,
		Version:   daemonVersion,
		RPID:      resolvedRPID,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := deskWatcher.Start(ctx); err != nil {
		// Log warning if brainDir is not yet created, without aborting daemon startup.
		_, _ = fmt.Fprintf(stdout, "desktop watcher disabled (%v)\n", err)
	}

	sockPath := filepath.Join(*stateDir, "admin.sock")
	adminLn, adminSrv, err := startAdminServer(sockPath, authMgr, st, srv)
	if err != nil {
		return fmt.Errorf("start admin socket: %w", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = adminSrv.Shutdown(shutCtx)
		_ = adminLn.Close()
		_ = os.Remove(sockPath)
	}()

	httpLn, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", *listen, err)
	}

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if serveErr := httpSrv.Serve(httpLn); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	_, _ = fmt.Fprintf(stdout, "agy-remote-daemon %s listening on http://%s (admin: %s)\n", daemonVersion, httpLn.Addr().String(), sockPath)

	select {
	case <-ctx.Done():
	case serveErr := <-errCh:
		if serveErr != nil {
			return serveErr
		}
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
	_ = srv.Close()
	_ = acpSup.Close(shutCtx)
	return nil
}

func validateListenAddress(addr string, allowNonLoopback bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid --listen address %q: %w", addr, err)
	}
	if allowNonLoopback {
		return nil
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("refusing non-loopback listen address %q without --allow-non-loopback", addr)
}

func resolveRPID(explicitFlag, stateDir string) string {
	if v := strings.TrimSpace(explicitFlag); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_REMOTE_RP_ID")); v != "" {
		return v
	}
	if v := readSigningProperty(stateDir, "rpId"); v != "" {
		return v
	}
	return defaultRPID
}

func resolveWorkspaceRoot(explicitFlag string) string {
	if v := strings.TrimSpace(explicitFlag); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_REMOTE_WORKSPACE_ROOT")); v != "" {
		return v
	}
	return workspace.DefaultAllowedRoot()
}

func resolveAPKKeyHash(explicitFlag, stateDir string) string {
	if v := strings.TrimSpace(explicitFlag); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_REMOTE_APK_KEY_HASH")); v != "" {
		return v
	}
	return readSigningProperty(stateDir, "apkKeyHash")
}

func readSigningProperty(stateDir, key string) string {
	propsPath := filepath.Join(stateDir, "signing.properties")
	f, err := os.Open(propsPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) == key {
			val := strings.TrimSpace(v)
			val = strings.Trim(val, `"'`)
			val = strings.ReplaceAll(val, `\:`, ":")
			return val
		}
	}
	return ""
}

func buildRPOrigins(rpID, apkKeyHash string) []string {
	if rpID == "" {
		rpID = defaultRPID
	}
	httpsOrigin := "https://" + rpID
	if apkKeyHash == "" {
		return []string{httpsOrigin}
	}
	return []string{apkKeyHash, httpsOrigin}
}

// -----------------------------------------------------------------------------
// Local 0600 Admin Unix Socket
// -----------------------------------------------------------------------------

type adminDeviceSummary struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	PairedAt time.Time `json:"paired_at"`
}

func startAdminServer(sockPath string, authMgr *auth.Manager, st *store.Store, srv *server.Server) (net.Listener, *http.Server, error) {
	if _, err := os.Stat(sockPath); err == nil {
		// Check if another daemon is already listening on sockPath.
		conn, dialErr := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("admin socket %q is already in use by a running daemon", sockPath)
		}
		_ = os.Remove(sockPath)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/admin/v1/pair/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAdminJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		payload, err := authMgr.StartPairingWindow()
		if err != nil {
			writeAdminJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeAdminJSON(w, http.StatusOK, payload)
	})
	mux.HandleFunc("/admin/v1/devices", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeAdminJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		devs := st.ListDevices()
		out := make([]adminDeviceSummary, 0, len(devs))
		for _, d := range devs {
			out = append(out, adminDeviceSummary{
				ID:       d.ID,
				Name:     d.Name,
				PairedAt: d.PairedAt,
			})
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"devices": out})
	})
	mux.HandleFunc("/admin/v1/devices/revoke", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAdminJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			DeviceID string `json:"device_id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
			writeAdminJSONError(w, http.StatusBadRequest, "invalid json")
			return
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		if req.DeviceID == "" {
			writeAdminJSONError(w, http.StatusBadRequest, "device_id is required")
			return
		}
		if err := st.DeleteDevice(req.DeviceID); err != nil {
			if errors.Is(err, store.ErrDeviceNotFound) {
				writeAdminJSONError(w, http.StatusNotFound, err.Error())
				return
			}
			writeAdminJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		authMgr.RevokeDeviceSessions(req.DeviceID)
		if srv != nil {
			srv.CloseDeviceWS(req.DeviceID)
		}
		writeAdminJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	adminSrv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = adminSrv.Serve(ln)
	}()
	return ln, adminSrv, nil
}

func newAdminHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func runPair(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", defaultStateDir(), "Directory containing admin.sock")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sockPath := filepath.Join(*stateDir, "admin.sock")
	client := newAdminHTTPClient(sockPath)
	resp, err := client.Post("http://unix/admin/v1/pair/start", "application/json", bytes.NewReader([]byte("{}")))
	if err != nil {
		return fmt.Errorf("connect to running daemon admin socket (%s): %w (is `agy-remote-daemon serve` running?)", sockPath, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("pair start failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var payload auth.PairingPayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return fmt.Errorf("decode pairing payload: %w", err)
	}

	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	jsonStr := string(jsonBytes)
	uri := formatPairingURI(payload)

	_, _ = fmt.Fprintln(stdout, "AgyRemote Pairing Window Active (single-use, expires in 5 minutes)")
	_, _ = fmt.Fprintln(stdout)
	qrterminal.GenerateHalfBlock(jsonStr, qrterminal.L, stdout)
	_, _ = fmt.Fprintln(stdout)
	_, _ = fmt.Fprintf(stdout, "Copyable JSON:\n%s\n\n", jsonStr)
	_, _ = fmt.Fprintf(stdout, "Copyable URI:\n%s\n", uri)
	return nil
}

func formatPairingURI(p auth.PairingPayload) string {
	q := url.Values{}
	q.Set("v", fmt.Sprintf("%d", p.V))
	q.Set("host", p.Host)
	q.Set("server_pub", p.ServerPub)
	q.Set("pair_token", p.PairToken)
	return "agyremote://pair?" + q.Encode()
}

func runDevices(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", defaultStateDir(), "Directory containing admin.sock and state.json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var devs []adminDeviceSummary
	sockPath := filepath.Join(*stateDir, "admin.sock")
	client := newAdminHTTPClient(sockPath)
	resp, err := client.Get("http://unix/admin/v1/devices")
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			return fmt.Errorf("list devices failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Devices []adminDeviceSummary `json:"devices"`
		}
		if decErr := json.NewDecoder(resp.Body).Decode(&out); decErr != nil {
			return decErr
		}
		devs = out.Devices
	} else {
		st, openErr := store.Open(filepath.Join(*stateDir, "state.json"))
		if openErr != nil {
			return fmt.Errorf("open store: %w", openErr)
		}
		for _, d := range st.ListDevices() {
			devs = append(devs, adminDeviceSummary{
				ID:       d.ID,
				Name:     d.Name,
				PairedAt: d.PairedAt,
			})
		}
	}

	if len(devs) == 0 {
		_, _ = fmt.Fprintln(stdout, "No paired devices.")
		return nil
	}
	for _, d := range devs {
		_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\n", d.ID, d.Name, d.PairedAt.UTC().Format(time.RFC3339))
	}
	return nil
}

func runRevoke(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("revoke", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", defaultStateDir(), "Directory containing admin.sock and state.json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return errors.New("usage: agy-remote-daemon revoke [--state-dir DIR] <device-id>")
	}
	deviceID := strings.TrimSpace(fs.Arg(0))

	sockPath := filepath.Join(*stateDir, "admin.sock")
	client := newAdminHTTPClient(sockPath)
	reqBody, _ := json.Marshal(map[string]string{"device_id": deviceID})
	resp, err := client.Post("http://unix/admin/v1/devices/revoke", "application/json", bytes.NewReader(reqBody))
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			return fmt.Errorf("revoke failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		_, _ = fmt.Fprintf(stdout, "Revoked device %s (active sessions terminated).\n", deviceID)
		return nil
	}

	st, openErr := store.Open(filepath.Join(*stateDir, "state.json"))
	if openErr != nil {
		return fmt.Errorf("open store: %w", openErr)
	}
	if delErr := st.DeleteDevice(deviceID); delErr != nil {
		return delErr
	}
	_, _ = fmt.Fprintf(stdout, "Revoked device %s from offline store.\n", deviceID)
	return nil
}

func writeAdminJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAdminJSONError(w http.ResponseWriter, status int, msg string) {
	writeAdminJSON(w, status, map[string]string{"error": msg})
}
