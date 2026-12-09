# AgyRemote

AgyRemote is a self-hosted, end-to-end encrypted remote client for [Google Antigravity](https://antigravity.google) (`agy acp`), pairing a native Android 14+ Jetpack Compose application with a lightweight local Go daemon and a Cloudflare Named Tunnel.

## What It Does

- **Full bidirectional `agy acp` remote control:** Start, resume, rename, and delete sessions across allowlisted project directories; stream agent text, thoughts, tool calls, and inline diffs in real time; approve or deny tool permissions and answer agent questions from your phone.
- **`agy-swap` account & quota control:** Inspect Pro/Free account tiers, remaining quota gauges, reset timers, and auto-swap status; refresh limits or switch accounts remotely with safe session reload recovery.
- **Read-only Antigravity desktop transcript monitor:** Live-tail local Antigravity desktop `transcript.jsonl` conversations from mobile without touching or interfering with the desktop runtime.
- **Git workspace inspection:** Browse project repositories, view branch and dirty-file counts, inspect unified diffs (with binary and large-file truncation guards), and search files respecting `.gitignore`.

## Security Model

- **Application-layer E2EE (beyond Cloudflare TLS):** Even though TLS terminates at Cloudflare's edge, every pairing envelope, WebAuthn assertion, RPC call, prompt, diff, attachment, and push event is encrypted end-to-end between the Android device and the local Go daemon using X25519 + HKDF-SHA256 + AES-256-GCM.
- **3-DH mutual authentication & MITM protection:** Daily login derives directional keys (`k_c2s`, `k_s2c`) and a `handshake_tag` (HMAC-SHA256 over the full handshake transcript) from static + ephemeral X25519 keys. The Android app verifies `handshake_tag` in constant time before prompting Credential Manager for a Passkey assertion.
- **Passkey authentication (WebAuthn / FIDO2):** Uses Android 14+ Credential Manager (`androidx.credentials`, compatible with Proton Pass and other platform passkey providers) verified server-side via `go-webauthn`.
- **24/7 Digital Asset Links at the edge:** A tiny Cloudflare Worker (`edge-assetlinks/`) serves `/.well-known/assetlinks.json` directly from Cloudflare's edge (`200 OK`, no redirects) so Android App Links and Passkey RP verification never break while your workstation is asleep or offline.
- **Single-use 5-minute QR pairing:** `/api/v1/pair/begin` stays locked (`403 Forbidden`) by default and only opens when you run `agy-remote-daemon pair` locally on your machine.
- **Session hygiene & privacy:** Strict 12-hour session hard TTL, monotonic per-direction frame counters with domain-separated resume/logout subkeys, loopback-only daemon binding (`127.0.0.1:44290`), `0600` local state/admin socket, Android Keystore device key protection, and redacted lock-screen Foreground Service notifications.

See [protocol/protocol.md](protocol/protocol.md) for the complete cryptographic and RPC specification.

## Visual & UX Highlights

- **Warm dark and light themes:** Inspired by modern mobile coding workspaces, pairing clean typography with JetBrains Mono for code blocks, tool payloads, and unified diffs.
- **Android 14+ Skia / AGSL graphics:** Custom AGSL `RuntimeShader` mesh backdrop on the lock screen (`LockMeshShader`), animated thinking shimmer border (`ThinkingShimmerBorder`), custom Skia `Canvas` quota gauges (`QuotaCanvasGauge`), and diff gutter rendering (`DiffGutterCanvas`).
- **Mobile-first developer workflows:** Collapsible session drawer, floating prompt composer with image/file attachments (up to 10 MB) and `@file` search, interactive permission and question cards, full-file Diff viewer, and a bottom-sheet `agy-swap` account switcher.

## Project Structure

```text
agy-remote/
├── android/            # Native Android 14+ (minSdk 34) Kotlin + Jetpack Compose app
├── daemon/             # Local Go E2EE + WebAuthn + ACP/swap/workspace/desktop daemon
│   └── deploy/         # Generic systemd --user units and cloudflared config template
├── edge-assetlinks/    # Cloudflare Worker serving /.well-known/assetlinks.json 24/7
└── protocol/           # Wire/E2EE protocol spec and Go/Kotlin cross-platform test vectors
```

## Self-Hosting Setup Guide

### Prerequisites

- Linux workstation with Go 1.24+, Node.js 22+, JDK 17+, Android SDK (API 34-36), `cloudflared`, and a Cloudflare-managed domain (for example, `rc.example.com` under `example.com`).
- Antigravity CLI (`agy`) and optionally `agy-swap` installed in `PATH`.
- Android 14+ (API 34+) phone with a WebAuthn passkey provider (such as Proton Pass).

### 1. Create a Release Signing Keystore & Local Config

Store signing credentials outside the git repository with `0600` permissions:

```bash
mkdir -p ~/.config/agy-remote && chmod 700 ~/.config/agy-remote

keytool -genkeypair -v \
  -keystore ~/.config/agy-remote/agyremote-release.jks \
  -alias agyremote \
  -keyalg RSA -keysize 4096 -validity 10000 \
  -dname "CN=AgyRemote"

chmod 600 ~/.config/agy-remote/agyremote-release.jks
```

Extract the SHA-256 certificate fingerprint (both colon-separated hex for Digital Asset Links and base64url for `android:apk-key-hash:` WebAuthn origin):

```bash
SHA256_COLON=$(keytool -list -v -keystore ~/.config/agy-remote/agyremote-release.jks -alias agyremote \
  | awk -F'SHA256: ' '/SHA256:/ {print $2; exit}')

APK_KEY_HASH="android:apk-key-hash:$(printf '%s' "$SHA256_COLON" | tr -d ':' | xxd -r -p | base64 | tr '+/' '-_' | tr -d '=')"
```

Create `~/.config/agy-remote/signing.properties` (`chmod 600`):

```properties
storeFile=/path/to/home/.config/agy-remote/agyremote-release.jks
storePassword=YOUR_STORE_PASSWORD
keyAlias=agyremote
keyPassword=YOUR_KEY_PASSWORD
sha256Colon=AA:BB:CC:...
apkKeyHash=android:apk-key-hash:...
rpId=rc.example.com
```

### 2. Deploy the 24/7 Edge `assetlinks.json` Worker

Build and deploy `edge-assetlinks/` using your Cloudflare account ID, host, zone, and release certificate SHA-256 fingerprint:

```bash
cd edge-assetlinks
CLOUDFLARE_ACCOUNT_ID="YOUR_CLOUDFLARE_ACCOUNT_ID" \
AGY_REMOTE_HOST="rc.example.com" \
AGY_REMOTE_ZONE="example.com" \
AGY_REMOTE_SHA256_COLON="$SHA256_COLON" \
npm run deploy
```

Verify that `https://rc.example.com/.well-known/assetlinks.json` returns `200 OK` without redirects:

```bash
curl -fsS --max-redirs 0 https://rc.example.com/.well-known/assetlinks.json
```

### 3. Configure the Cloudflare Named Tunnel

Create a Named Tunnel with `cloudflared`, route DNS for your hostname (`rc.example.com`), and render `~/.config/agy-remote/cloudflared-config.yml` (`chmod 600`) from `daemon/deploy/cloudflared-config.yml.tmpl`:

```yaml
tunnel: <YOUR_TUNNEL_UUID>
credentials-file: /path/to/home/.cloudflared/<YOUR_TUNNEL_UUID>.json

ingress:
  - hostname: rc.example.com
    service: http://127.0.0.1:44290
  - service: http_status:404
```

### 4. Build & Install the Go Daemon (`systemd --user`)

```bash
cd daemon
go build -o ~/.local/bin/agy-remote-daemon ./cmd/agy-remote-daemon
```

Copy the service templates to `~/.config/systemd/user/`, customize `AGY_REMOTE_RP_ID` and `AGY_REMOTE_WORKSPACE_ROOT` in `agy-remote-daemon.service`, then enable and start both services:

```bash
mkdir -p ~/.config/systemd/user
cp daemon/deploy/agy-remote-daemon.service ~/.config/systemd/user/
cp daemon/deploy/agy-remote-tunnel.service ~/.config/systemd/user/

# Edit AGY_REMOTE_RP_ID and AGY_REMOTE_WORKSPACE_ROOT in ~/.config/systemd/user/agy-remote-daemon.service
systemctl --user daemon-reload
systemctl --user enable --now agy-remote-daemon.service agy-remote-tunnel.service
```

Check liveness through the tunnel:

```bash
curl -fsS https://rc.example.com/health
# {"ok":true,"version":"1.0.0"}
```

### 5. Build & Install the Android Release APK

Gradle automatically reads `rpId` and signing credentials from `~/.config/agy-remote/signing.properties` (or you can override the host with `-PAGY_REMOTE_HOST=rc.example.com` or `AGY_REMOTE_HOST=rc.example.com`):

```bash
cd android
./gradlew :app:assembleRelease
```

Install `android/app/build/outputs/apk/release/app-release.apk` onto your Android 14+ device.

### 6. Pair Your Phone

On your workstation, open a single-use 5-minute pairing window:

```bash
agy-remote-daemon pair
```

Scan the terminal QR code (or paste the `agyremote://pair?...` URI / JSON payload) inside the AgyRemote Android app and confirm the Passkey registration prompt. Manage paired devices at any time with:

```bash
agy-remote-daemon devices
agy-remote-daemon revoke <device-id>
```

## Development & Verification

```bash
# Go daemon: static analysis and race-enabled unit tests
cd daemon && go vet ./... && go test ./... -race -count=1

# Regenerate and verify cross-platform crypto vectors
cd daemon && go run ./cmd/genvectors -out ../protocol/vectors.json

# Cloudflare Edge Worker tests
cd edge-assetlinks && node --test src/index.test.ts

# Android unit tests (including Go/Kotlin E2EE vector interop) and release APK
cd android && ./gradlew :app:testDebugUnitTest :app:assembleRelease
```
