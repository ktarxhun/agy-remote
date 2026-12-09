# AgyRemote: Contributor & AI Coding Agent Guide

This document is the shared technical guide for human contributors and AI coding agents working on AgyRemote.

## Architecture Overview

AgyRemote consists of four co-located components:

1. **`daemon/` (Go 1.24+):** Local loopback HTTP + WebSocket daemon (`127.0.0.1:44290` by default) managing:
   - `internal/crypto`: X25519 key agreement, 3-DH HKDF-SHA256 key derivation, pairing envelopes, and `FrameCipher` (AES-256-GCM with monotonic per-direction sequence counters and domain-separated subkeys).
   - `internal/auth`: Single-use 5-minute QR pairing window, WebAuthn Relying Party (`go-webauthn`), 12-hour hard-TTL sessions, atomic session resume rotation, and authenticated logout.
   - `internal/acp`: Supervision of `agy acp` JSON-RPC 2.0 sessions, streaming event ring buffer for reconnect replay, and `agy-swap` recovery orchestration.
   - `internal/swap`: Wrapper around documented `agy-swap` JSON commands (`account list`, `limits`, `auto-swap`, `switch`, `next`) with refresh cooldown protection.
   - `internal/workspace`: Allowlisted project discovery, symlink-safe path containment, `.gitignore`-aware file search, Git status/diff inspection, and permission-hardened attachment storage (`0700` dirs / `0600` files, 10 MB cap).
   - `internal/desktop`: Read-only `fsnotify` watcher over Antigravity desktop `transcript.jsonl` logs.
   - `internal/server`: HTTP endpoints (`/health`, `/api/v1/pair/*`, `/api/v1/auth/*`) and encrypted binary WebSocket RPC multiplexer (`/ws`).
   - `cmd/agy-remote-daemon`: CLI (`serve`, `pair`, `devices`, `revoke`) backed by a local `0600` Unix admin socket (`admin.sock`).
2. **`edge-assetlinks/` (TypeScript / Node.js):** Lightweight Cloudflare Worker serving `/.well-known/assetlinks.json` (`200 OK`, `application/json`, no redirects) 24/7 so Android Digital Asset Links and WebAuthn Passkey verification remain intact even when the workstation is offline.
3. **`android/` (Kotlin + Jetpack Compose + Skia/AGSL, API 34+):** Native Android 14+ client (`app.agyremote.android`) implementing Android Credential Manager passkey registration and sign-in, Keystore-backed device keys, X25519 + AES-256-GCM framing, Foreground Service session lifecycle with redacted lock-screen notifications, and Compose screens (`LockAndPairScreen`, `CodeWorkspaceScreen`, `DiffScreen`, `QuotaBottomSheet`, `NewSessionSheet`, `DesktopMonitorScreen`, `SettingsScreen`).
4. **`protocol/`:** Normative wire and cryptographic specification (`protocol/protocol.md`) plus deterministic cross-platform test vectors (`protocol/vectors.json`) verified by both Go and Kotlin unit tests.

## Non-Negotiable Engineering Invariants

- **Documented interfaces only:** Interact strictly with documented Antigravity interfaces (`agy acp`, `agy-swap` JSON commands, and local read-only `transcript.jsonl`). Never scrape `/proc`, hijack internal language server ports, or bypass access controls.
- **No secrets or personal data in git:** Keep keystores (`*.jks`, `*.keystore`), `signing.properties`, `local.properties`, `state.json`, Cloudflare account IDs, tunnel UUIDs, personal hostnames, and certificate SHA-256 fingerprints outside the repository. Use runtime flags, environment variables, or `~/.config/agy-remote/signing.properties`.
- **Loopback-only daemon by default:** `agy-remote-daemon serve` enforces loopback bind addresses unless `--allow-non-loopback` is explicitly supplied. State directories are `0700`; state files and `admin.sock` are `0600`.
- **Cryptographic parity:** Any change to handshake derivation, AAD construction, subkey labels, or binary frame layout MUST update `protocol/protocol.md`, regenerate `protocol/vectors.json` (`cd daemon && go run ./cmd/genvectors -out ../protocol/vectors.json`), and pass both Go (`internal/crypto`) and Android (`E2eeInteropTest`) interop tests.
- **Writing style:** Do not use em dash characters anywhere in code, docs, or commit messages.

## Runtime Configuration Precedence

- **Daemon RP ID (`rpId`):** `--rp-id` flag > `AGY_REMOTE_RP_ID` env > `rpId` in `<state-dir>/signing.properties` > `rc.example.com`.
- **Daemon Workspace Root:** `--workspace-root` flag > `AGY_REMOTE_WORKSPACE_ROOT` env > `$HOME/Projects` (falling back to `$HOME`).
- **Daemon APK Key Hash (`android:apk-key-hash:...`):** `--apk-key-hash` flag > `AGY_REMOTE_APK_KEY_HASH` env > `apkKeyHash` in `<state-dir>/signing.properties`.
- **Android Build Host (`agyRemoteHost`):** Gradle property `-PAGY_REMOTE_HOST` > env `AGY_REMOTE_HOST` > `rpId` in `~/.config/agy-remote/signing.properties` > `rc.example.com`.
- **Edge Worker Config (`edge-assetlinks/`):** `CLOUDFLARE_ACCOUNT_ID`, `AGY_REMOTE_HOST`, `AGY_REMOTE_ZONE`, and build-time `AGY_REMOTE_SHA256_COLON`.

## Verification Commands

Run all three test suites before opening a pull request or shipping a release:

```bash
# Go daemon (vet + race detector)
cd daemon && go vet ./... && go test ./... -race -count=1

# Edge Digital Asset Links Worker
cd edge-assetlinks && node --test src/index.test.ts

# Android unit tests and release APK build
cd android && ./gradlew :app:testDebugUnitTest :app:assembleRelease
```

## Decision Log

- `[Antigravity, 2026-12-09]` Persistent session cookie authentication (`/api/v1/auth/cookie/begin`, `/api/v1/auth/cookie/finish`): Passkey login issues a 32-byte sliding 30-day `session_cookie` stored as SHA-256 hash in daemon `state.json` (`0600`) and AES-256-GCM encrypted in Android `KeyStoreVault`. Reconnects and 12h session expiry preserve the cookie (`revokeCookie = false`), while explicit sign-out or unpair revokes it (`revokeCookie = true`). Default auto-lock is off (`AUTO_LOCK_OFF = -1`).
- `[Antigravity, 2026-12-09]` Historical chat replay: `acp.Supervisor.ResumeSession` captures `session/load` history (including `user_message_chunk`, nested `tool_call` content, `turn_done`, and `config_options`) into the per-thread ring buffer without racing live pushes ahead of `replay(0)`. `desktop.Watcher` skips zero-step transcripts and caps initial reads to the latest 400 entries / 4 MiB tail.
