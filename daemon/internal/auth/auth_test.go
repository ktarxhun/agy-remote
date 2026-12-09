package auth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	agycrypto "agyremote/daemon/internal/crypto"
	"agyremote/daemon/internal/store"
)

type mockWebAuthnVerifier struct {
	lastRegisterChallenge []byte
	lastLoginChallenge    []byte
	failRegister          bool
	failLogin             bool
}

func (m *mockWebAuthnVerifier) BeginRegistration(deviceID, deviceName string) (json.RawMessage, []byte, error) {
	ch := make([]byte, 32)
	if _, err := rand.Read(ch); err != nil {
		return nil, nil, err
	}
	m.lastRegisterChallenge = ch
	opts, err := json.Marshal(map[string]any{
		"challenge": base64.RawURLEncoding.EncodeToString(ch),
		"rp": map[string]any{
			"id":   "rc.example.com",
			"name": "AgyRemote",
		},
		"user": map[string]any{
			"id":          base64.RawURLEncoding.EncodeToString([]byte(deviceID)),
			"name":        deviceName,
			"displayName": deviceName,
		},
	})
	if err != nil {
		return nil, nil, err
	}
	return opts, ch, nil
}

func (m *mockWebAuthnVerifier) FinishRegistration(deviceID, deviceName string, sessionData, attestationJSON []byte) ([]byte, []byte, error) {
	if m.failRegister {
		return nil, nil, errors.New("attestation rejected")
	}
	var payload map[string]any
	if err := json.Unmarshal(attestationJSON, &payload); err != nil {
		return nil, nil, err
	}
	credID := []byte("cred-" + deviceID)
	credJSON, err := json.Marshal(map[string]any{
		"id": base64.RawURLEncoding.EncodeToString(credID),
	})
	if err != nil {
		return nil, nil, err
	}
	return credID, credJSON, nil
}

func (m *mockWebAuthnVerifier) BeginLogin(device store.PairedDevice) (json.RawMessage, []byte, []byte, error) {
	ch := make([]byte, 32)
	if _, err := rand.Read(ch); err != nil {
		return nil, nil, nil, err
	}
	m.lastLoginChallenge = ch
	opts, err := json.Marshal(map[string]any{
		"challenge":        base64.RawURLEncoding.EncodeToString(ch),
		"rpId":             "rc.example.com",
		"userVerification": "required",
		"allowCredentials": []map[string]any{
			{
				"type": "public-key",
				"id":   base64.RawURLEncoding.EncodeToString(device.CredentialID),
			},
		},
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return opts, ch, ch, nil
}

func (m *mockWebAuthnVerifier) FinishLogin(device store.PairedDevice, sessionData, assertionJSON []byte) ([]byte, error) {
	if m.failLogin {
		return nil, errors.New("assertion rejected")
	}
	var payload map[string]any
	if err := json.Unmarshal(assertionJSON, &payload); err != nil {
		return nil, err
	}
	if payload["challenge"] != base64.RawURLEncoding.EncodeToString(sessionData) {
		return nil, errors.New("challenge mismatch")
	}
	return device.CredentialJSON, nil
}

func newTestManager(t *testing.T, verifier WebAuthnVerifier) (*Manager, *store.Store, *time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	cfg := Config{
		RPID:           "rc.example.com",
		RPName:         "AgyRemote",
		RPOrigins:      []string{"https://rc.example.com", "android:apk-key-hash:2jmj7l5rSw0yVb-vlWAYkK-YBwk"},
		SessionHardTTL: 12 * time.Hour,
		PairTTL:        5 * time.Minute,
	}
	mgr, err := NewManager(cfg, st, verifier)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	now := time.Date(2026, 12, 8, 19, 0, 0, 0, time.UTC)
	mgr.now = func() time.Time { return now }
	return mgr, st, &now
}

func postJSON(handler http.HandlerFunc, path string, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func pairDeviceViaHTTP(t *testing.T, mgr *Manager, deviceName string) (string, agycrypto.KeyPair, PairingPayload) {
	t.Helper()
	payload, err := mgr.StartPairingWindow()
	if err != nil {
		t.Fatalf("StartPairingWindow: %v", err)
	}

	serverPubBytes, err := base64.RawURLEncoding.DecodeString(payload.ServerPub)
	if err != nil || len(serverPubBytes) != 32 {
		t.Fatalf("invalid server_pub: %q err=%v", payload.ServerPub, err)
	}
	var serverPub [32]byte
	copy(serverPub[:], serverPubBytes)

	pairToken, err := base64.RawURLEncoding.DecodeString(payload.PairToken)
	if err != nil || len(pairToken) != 32 {
		t.Fatalf("invalid pair_token: %q err=%v", payload.PairToken, err)
	}

	clientKP, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}

	beginPlain, _ := json.Marshal(map[string]any{
		"device_name": deviceName,
		"device_pub":  base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
	})
	beginEnv, err := agycrypto.SealPairing(serverPub, pairToken, beginPlain)
	if err != nil {
		t.Fatalf("SealPairing(begin): %v", err)
	}
	rec := postJSON(mgr.HandlePairBegin, "/api/v1/pair/begin", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(beginEnv),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pair/begin expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var beginResp struct {
		Envelope string `json:"envelope"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &beginResp); err != nil {
		t.Fatalf("unmarshal pair/begin resp: %v", err)
	}
	beginRespEnv, err := base64.RawURLEncoding.DecodeString(beginResp.Envelope)
	if err != nil {
		t.Fatalf("decode pair/begin resp envelope: %v", err)
	}
	beginRespPlain, err := agycrypto.OpenPairing(clientKP.Private, pairToken, beginRespEnv)
	if err != nil {
		t.Fatalf("OpenPairing(begin resp): %v", err)
	}
	var beginDecrypted struct {
		PairSessionID   string          `json:"pair_session_id"`
		DeviceID        string          `json:"device_id"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
	}
	if err := json.Unmarshal(beginRespPlain, &beginDecrypted); err != nil {
		t.Fatalf("unmarshal decrypted pair/begin: %v", err)
	}
	if beginDecrypted.PairSessionID == "" || beginDecrypted.DeviceID == "" || len(beginDecrypted.WebAuthnOptions) == 0 {
		t.Fatalf("incomplete pair/begin response: %+v", beginDecrypted)
	}

	finishPlain, _ := json.Marshal(map[string]any{
		"pair_session_id": beginDecrypted.PairSessionID,
		"device_name":     deviceName,
		"device_pub":      base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
		"attestation":     map[string]any{"id": "att-1", "type": "public-key"},
	})
	finishEnv, err := agycrypto.SealPairing(serverPub, pairToken, finishPlain)
	if err != nil {
		t.Fatalf("SealPairing(finish): %v", err)
	}
	recFinish := postJSON(mgr.HandlePairFinish, "/api/v1/pair/finish", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(finishEnv),
	})
	if recFinish.Code != http.StatusOK {
		t.Fatalf("pair/finish expected 200, got %d: %s", recFinish.Code, recFinish.Body.String())
	}

	var finishResp struct {
		Envelope string `json:"envelope"`
	}
	if err := json.Unmarshal(recFinish.Body.Bytes(), &finishResp); err != nil {
		t.Fatalf("unmarshal pair/finish resp: %v", err)
	}
	finishRespEnv, err := base64.RawURLEncoding.DecodeString(finishResp.Envelope)
	if err != nil {
		t.Fatalf("decode pair/finish resp envelope: %v", err)
	}
	finishRespPlain, err := agycrypto.OpenPairing(clientKP.Private, pairToken, finishRespEnv)
	if err != nil {
		t.Fatalf("OpenPairing(finish resp): %v", err)
	}
	var finishDecrypted struct {
		DeviceID string `json:"device_id"`
		PairedAt string `json:"paired_at"`
	}
	if err := json.Unmarshal(finishRespPlain, &finishDecrypted); err != nil {
		t.Fatalf("unmarshal decrypted pair/finish: %v", err)
	}
	if finishDecrypted.DeviceID != beginDecrypted.DeviceID {
		t.Fatalf("device_id mismatch: %s vs %s", finishDecrypted.DeviceID, beginDecrypted.DeviceID)
	}
	return finishDecrypted.DeviceID, clientKP, payload
}

func TestPairRejectedWhenNoActiveWindow(t *testing.T) {
	mgr, _, _ := newTestManager(t, &mockWebAuthnVerifier{})

	recBegin := postJSON(mgr.HandlePairBegin, "/api/v1/pair/begin", map[string]string{
		"envelope": "AAAA",
	})
	if recBegin.Code != http.StatusForbidden {
		t.Fatalf("pair/begin without window expected 403, got %d", recBegin.Code)
	}

	// Even an empty body must return 403 when no pairing window is active.
	reqEmpty := httptest.NewRequest(http.MethodPost, "/api/v1/pair/begin", nil)
	recEmpty := httptest.NewRecorder()
	mgr.HandlePairBegin(recEmpty, reqEmpty)
	if recEmpty.Code != http.StatusForbidden {
		t.Fatalf("pair/begin empty body without window expected 403, got %d", recEmpty.Code)
	}

	recFinish := postJSON(mgr.HandlePairFinish, "/api/v1/pair/finish", map[string]string{
		"envelope": "AAAA",
	})
	if recFinish.Code != http.StatusForbidden {
		t.Fatalf("pair/finish without window expected 403, got %d", recFinish.Code)
	}
}

func TestPairWindowExpiresAndSingleUse(t *testing.T) {
	mgr, st, now := newTestManager(t, &mockWebAuthnVerifier{})

	deviceID, clientKP, payload := pairDeviceViaHTTP(t, mgr, "Mobile-01")
	dev, ok := st.GetDevice(deviceID)
	if !ok {
		t.Fatalf("paired device %s missing from store", deviceID)
	}
	if dev.DevicePub != clientKP.Public {
		t.Fatalf("stored DevicePub mismatch")
	}

	// Token must be burned after single successful pairing.
	serverPubBytes, _ := base64.RawURLEncoding.DecodeString(payload.ServerPub)
	var serverPub [32]byte
	copy(serverPub[:], serverPubBytes)
	pairToken, _ := base64.RawURLEncoding.DecodeString(payload.PairToken)

	replayPlain, _ := json.Marshal(map[string]any{
		"device_name": "Mobile-Replay",
		"device_pub":  base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
	})
	replayEnv, err := agycrypto.SealPairing(serverPub, pairToken, replayPlain)
	if err != nil {
		t.Fatalf("SealPairing(replay): %v", err)
	}
	recSecond := postJSON(mgr.HandlePairBegin, "/api/v1/pair/begin", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(replayEnv),
	})
	if recSecond.Code != http.StatusForbidden {
		t.Fatalf("second pair/begin attempt expected 403, got %d", recSecond.Code)
	}

	// Start a new pairing window, then expire it after 5 minutes.
	payload2, err := mgr.StartPairingWindow()
	if err != nil {
		t.Fatalf("StartPairingWindow 2: %v", err)
	}
	token2, _ := base64.RawURLEncoding.DecodeString(payload2.PairToken)
	expPlain, _ := json.Marshal(map[string]any{
		"device_name": "Mobile-02",
		"device_pub":  base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
	})
	expEnv, err := agycrypto.SealPairing(serverPub, token2, expPlain)
	if err != nil {
		t.Fatalf("SealPairing(expired): %v", err)
	}

	*now = now.Add(5*time.Minute + time.Second)
	recExpired := postJSON(mgr.HandlePairBegin, "/api/v1/pair/begin", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(expEnv),
	})
	if recExpired.Code != http.StatusForbidden {
		t.Fatalf("expired pair/begin expected 403, got %d", recExpired.Code)
	}
}

func TestAuthBeginFinishResumeAndHardTTL(t *testing.T) {
	mgr, st, now := newTestManager(t, &mockWebAuthnVerifier{})
	deviceID, clientKP, _ := pairDeviceViaHTTP(t, mgr, "Mobile-01")
	serverPub := st.ServerKey().Public

	performLogin := func() (string, string, agycrypto.SessionKeys) {
		cEph, err := agycrypto.GenerateKeyPair()
		if err != nil {
			t.Fatalf("GenerateKeyPair(cEph): %v", err)
		}
		recBegin := postJSON(mgr.HandleAuthBegin, "/api/v1/auth/begin", map[string]string{
			"device_id": deviceID,
			"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
		})
		if recBegin.Code != http.StatusOK {
			t.Fatalf("auth/begin expected 200, got %d: %s", recBegin.Code, recBegin.Body.String())
		}

		var beginResp struct {
			HandshakeID     string          `json:"handshake_id"`
			SEph            string          `json:"s_eph"`
			WebAuthnOptions json.RawMessage `json:"webauthn_options"`
			HandshakeTag    string          `json:"handshake_tag"`
		}
		if err := json.Unmarshal(recBegin.Body.Bytes(), &beginResp); err != nil {
			t.Fatalf("unmarshal auth/begin: %v", err)
		}

		sEphBytes, err := base64.RawURLEncoding.DecodeString(beginResp.SEph)
		if err != nil || len(sEphBytes) != 32 {
			t.Fatalf("invalid s_eph: %v", err)
		}
		var sEphPub [32]byte
		copy(sEphPub[:], sEphBytes)

		var opts struct {
			Challenge string `json:"challenge"`
		}
		if err := json.Unmarshal(beginResp.WebAuthnOptions, &opts); err != nil {
			t.Fatalf("unmarshal webauthn_options: %v", err)
		}
		challengeBytes, err := base64.RawURLEncoding.DecodeString(opts.Challenge)
		if err != nil || len(challengeBytes) == 0 {
			t.Fatalf("invalid webauthn challenge: %v", err)
		}
		tagBytes, err := base64.RawURLEncoding.DecodeString(beginResp.HandshakeTag)
		if err != nil {
			t.Fatalf("invalid handshake_tag: %v", err)
		}

		clientKeys, err := agycrypto.DeriveClientSession(clientKP.Private, cEph.Private, serverPub, sEphPub, challengeBytes)
		if err != nil {
			t.Fatalf("DeriveClientSession: %v", err)
		}
		if !agycrypto.VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, sEphPub, challengeBytes, tagBytes) {
			t.Fatalf("VerifyHandshakeTag failed on valid handshake")
		}

		// Tampered challenge must fail VerifyHandshakeTag before invoking Passkey.
		tamperedChallenge := append([]byte(nil), challengeBytes...)
		tamperedChallenge[0] ^= 0x01
		if agycrypto.VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, sEphPub, tamperedChallenge, tagBytes) {
			t.Fatalf("VerifyHandshakeTag accepted tampered challenge")
		}

		handshakeCipher := agycrypto.NewFrameCipher(beginResp.HandshakeID, clientKeys.ClientToServer, clientKeys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
		defer handshakeCipher.Wipe()

		assertionJSON, _ := json.Marshal(map[string]string{
			"challenge": opts.Challenge,
		})
		seq0Frame, err := handshakeCipher.EncryptWithSeq(0, assertionJSON)
		if err != nil {
			t.Fatalf("EncryptWithSeq(0): %v", err)
		}

		recFinish := postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
			"handshake_id": beginResp.HandshakeID,
			"frame":        base64.RawURLEncoding.EncodeToString(seq0Frame),
		})
		if recFinish.Code != http.StatusOK {
			t.Fatalf("auth/finish expected 200, got %d: %s", recFinish.Code, recFinish.Body.String())
		}
		var finishResp struct {
			Frame string `json:"frame"`
		}
		if err := json.Unmarshal(recFinish.Body.Bytes(), &finishResp); err != nil {
			t.Fatalf("unmarshal auth/finish resp: %v", err)
		}
		respFrameBytes, err := base64.RawURLEncoding.DecodeString(finishResp.Frame)
		if err != nil {
			t.Fatalf("decode auth/finish frame: %v", err)
		}
		respPlain, err := handshakeCipher.DecryptWithSeq(0, respFrameBytes)
		if err != nil {
			t.Fatalf("DecryptWithSeq(0): %v", err)
		}
		var sessionOut struct {
			SID         string `json:"sid"`
			ResumeToken string `json:"resume_token"`
			ExpiresAt   string `json:"expires_at"`
		}
		if err := json.Unmarshal(respPlain, &sessionOut); err != nil {
			t.Fatalf("unmarshal decrypted auth/finish: %v", err)
		}
		if sessionOut.SID == "" || sessionOut.ResumeToken == "" || sessionOut.ExpiresAt == "" {
			t.Fatalf("incomplete sessionOut: %+v", sessionOut)
		}
		return sessionOut.SID, sessionOut.ResumeToken, clientKeys
	}

	sid, resumeToken, clientKeys := performLogin()

	sess, ok := mgr.ValidateSession(sid)
	if !ok || sess.DeviceID != deviceID {
		t.Fatalf("ValidateSession(%s) failed: ok=%v", sid, ok)
	}

	// Verify WebSocket seq=1 works bidirectionally.
	clientWSCipher := agycrypto.NewFrameCipher(sid, clientKeys.ClientToServer, clientKeys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	c2sFrame, err := clientWSCipher.Encrypt([]byte(`{"type":"request","id":"1"}`))
	if err != nil {
		t.Fatalf("clientWSCipher.Encrypt: %v", err)
	}
	pt, err := sess.Cipher.Decrypt(c2sFrame)
	if err != nil || string(pt) != `{"type":"request","id":"1"}` {
		t.Fatalf("server Decrypt(seq=1) failed: %v %q", err, pt)
	}

	// Advance 6 hours (within 12h hard TTL) and test first auth/resume (resume_seq = 1).
	*now = now.Add(6 * time.Hour)
	resumeC2S1, err := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-resume-c2s:"+sid)
	if err != nil {
		t.Fatalf("DeriveSubkey(resume-c2s 1): %v", err)
	}
	resumeS2C1, err := agycrypto.DeriveSubkey(clientKeys.ServerToClient, "agyremote-v1-resume-s2c:"+sid)
	if err != nil {
		t.Fatalf("DeriveSubkey(resume-s2c 1): %v", err)
	}
	resumeCipher1 := agycrypto.NewFrameCipher("resume:"+sid, resumeC2S1, resumeS2C1, agycrypto.DirC2S, agycrypto.DirS2C)
	proofPlain, _ := json.Marshal(map[string]string{"resume_token": resumeToken})
	proofBytes, err := resumeCipher1.EncryptWithSeq(1, proofPlain)
	if err != nil {
		t.Fatalf("EncryptWithSeq(resume 1): %v", err)
	}
	recResume := postJSON(mgr.HandleAuthResume, "/api/v1/auth/resume", map[string]any{
		"old_sid":    sid,
		"resume_seq": 1,
		"proof":      base64.RawURLEncoding.EncodeToString(proofBytes),
	})
	if recResume.Code != http.StatusOK {
		t.Fatalf("auth/resume expected 200, got %d: %s", recResume.Code, recResume.Body.String())
	}
	var resumeResp struct {
		Frame string `json:"frame"`
	}
	if err := json.Unmarshal(recResume.Body.Bytes(), &resumeResp); err != nil {
		t.Fatalf("unmarshal resume resp: %v", err)
	}
	resumeRespFrame, err := base64.RawURLEncoding.DecodeString(resumeResp.Frame)
	if err != nil {
		t.Fatalf("decode resume frame: %v", err)
	}
	resumeRespPlain, err := resumeCipher1.DecryptWithSeq(1, resumeRespFrame)
	if err != nil {
		t.Fatalf("decrypt resume resp: %v", err)
	}
	var resumed struct {
		SID       string `json:"sid"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(resumeRespPlain, &resumed); err != nil {
		t.Fatalf("unmarshal resumed payload: %v", err)
	}
	if resumed.SID == "" || resumed.SID == sid {
		t.Fatalf("expected rotated new sid, got %q (old %q)", resumed.SID, sid)
	}
	if _, ok := mgr.ValidateSession(sid); ok {
		t.Fatalf("old sid %s must no longer validate after rotation", sid)
	}
	newSess, ok := mgr.ValidateSession(resumed.SID)
	if !ok {
		t.Fatalf("new sid %s did not validate", resumed.SID)
	}

	// Replaying old sid must fail.
	recReplay := postJSON(mgr.HandleAuthResume, "/api/v1/auth/resume", map[string]any{
		"old_sid":    sid,
		"resume_seq": 1,
		"proof":      base64.RawURLEncoding.EncodeToString(proofBytes),
	})
	if recReplay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed auth/resume expected 401, got %d", recReplay.Code)
	}

	// Sending resume_seq <= lastResumeSeq (1 <= 1) on the ACTIVE resumed.SID must fail.
	resumeC2SActiveStale, err := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-resume-c2s:"+resumed.SID)
	if err != nil {
		t.Fatalf("DeriveSubkey(resume-c2s active stale): %v", err)
	}
	resumeS2CActiveStale, err := agycrypto.DeriveSubkey(clientKeys.ServerToClient, "agyremote-v1-resume-s2c:"+resumed.SID)
	if err != nil {
		t.Fatalf("DeriveSubkey(resume-s2c active stale): %v", err)
	}
	staleSeqCipher := agycrypto.NewFrameCipher("resume:"+resumed.SID, resumeC2SActiveStale, resumeS2CActiveStale, agycrypto.DirC2S, agycrypto.DirS2C)
	staleSeqProof, _ := staleSeqCipher.EncryptWithSeq(1, proofPlain)
	recStaleSeq := postJSON(mgr.HandleAuthResume, "/api/v1/auth/resume", map[string]any{
		"old_sid":    resumed.SID,
		"resume_seq": 1,
		"proof":      base64.RawURLEncoding.EncodeToString(staleSeqProof),
	})
	if recStaleSeq.Code != http.StatusUnauthorized {
		t.Fatalf("non-increasing resume_seq=1 on active resumed.SID expected 401, got %d", recStaleSeq.Code)
	}

	// Fresh WebSocket cipher on rotated sid uses domain-separated ws subkeys and starts cleanly at seq=1.
	wsC2S2, err := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-ws-c2s:"+resumed.SID)
	if err != nil {
		t.Fatalf("DeriveSubkey(ws-c2s 2): %v", err)
	}
	wsS2C2, err := agycrypto.DeriveSubkey(clientKeys.ServerToClient, "agyremote-v1-ws-s2c:"+resumed.SID)
	if err != nil {
		t.Fatalf("DeriveSubkey(ws-s2c 2): %v", err)
	}
	clientWSCipher2 := agycrypto.NewFrameCipher(resumed.SID, wsC2S2, wsS2C2, agycrypto.DirC2S, agycrypto.DirS2C)
	c2sFrame2, err := clientWSCipher2.Encrypt([]byte(`{"type":"request","id":"2"}`))
	if err != nil {
		t.Fatalf("clientWSCipher2.Encrypt: %v", err)
	}
	if _, err := newSess.Cipher.Decrypt(c2sFrame2); err != nil {
		t.Fatalf("newSess.Cipher.Decrypt(seq=1): %v", err)
	}

	// Second consecutive resume (resume_seq = 2) on resumed.SID succeeds and rotates keys again.
	proofBytesSeq2, err := staleSeqCipher.EncryptWithSeq(2, proofPlain)
	if err != nil {
		t.Fatalf("EncryptWithSeq(resume 2): %v", err)
	}
	recResume2 := postJSON(mgr.HandleAuthResume, "/api/v1/auth/resume", map[string]any{
		"old_sid":    resumed.SID,
		"resume_seq": 2,
		"proof":      base64.RawURLEncoding.EncodeToString(proofBytesSeq2),
	})
	if recResume2.Code != http.StatusOK {
		t.Fatalf("second auth/resume (seq=2) expected 200, got %d: %s", recResume2.Code, recResume2.Body.String())
	}
	var resumeResp2 struct {
		Frame string `json:"frame"`
	}
	_ = json.Unmarshal(recResume2.Body.Bytes(), &resumeResp2)
	resumeRespFrame2, _ := base64.RawURLEncoding.DecodeString(resumeResp2.Frame)
	resumeRespPlain2, err := staleSeqCipher.DecryptWithSeq(2, resumeRespFrame2)
	if err != nil {
		t.Fatalf("decrypt second resume resp: %v", err)
	}
	var resumed2 struct {
		SID       string `json:"sid"`
		ExpiresAt string `json:"expires_at"`
	}
	_ = json.Unmarshal(resumeRespPlain2, &resumed2)
	if resumed2.SID == "" || resumed2.SID == resumed.SID || resumed2.SID == sid {
		t.Fatalf("second resume did not rotate sid: %q", resumed2.SID)
	}
	newSess2, ok := mgr.ValidateSession(resumed2.SID)
	if !ok || newSess2.ResumeCount != 2 {
		t.Fatalf("second rotated session invalid: ok=%v count=%d", ok, newSess2.ResumeCount)
	}
	wsC2S3, _ := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-ws-c2s:"+resumed2.SID)
	wsS2C3, _ := agycrypto.DeriveSubkey(clientKeys.ServerToClient, "agyremote-v1-ws-s2c:"+resumed2.SID)
	clientWSCipher3 := agycrypto.NewFrameCipher(resumed2.SID, wsC2S3, wsS2C3, agycrypto.DirC2S, agycrypto.DirS2C)
	c2sFrame3, _ := clientWSCipher3.Encrypt([]byte(`{"type":"request","id":"3"}`))
	if _, err := newSess2.Cipher.Decrypt(c2sFrame3); err != nil {
		t.Fatalf("newSess2.Cipher.Decrypt(seq=1): %v", err)
	}

	// Advance past 12-hour hard TTL; both ValidateSession and auth/resume must fail.
	*now = now.Add(6*time.Hour + time.Second)
	if _, ok := mgr.ValidateSession(resumed2.SID); ok {
		t.Fatalf("session must fail after 12h hard TTL")
	}
	resumeC2SExpired, _ := agycrypto.DeriveSubkey(clientKeys.ClientToServer, "agyremote-v1-resume-c2s:"+resumed2.SID)
	resumeS2CExpired, _ := agycrypto.DeriveSubkey(clientKeys.ServerToClient, "agyremote-v1-resume-s2c:"+resumed2.SID)
	resumeCipherExpired := agycrypto.NewFrameCipher("resume:"+resumed2.SID, resumeC2SExpired, resumeS2CExpired, agycrypto.DirC2S, agycrypto.DirS2C)
	proofBytes3, _ := resumeCipherExpired.EncryptWithSeq(3, proofPlain)
	recAfterTTL := postJSON(mgr.HandleAuthResume, "/api/v1/auth/resume", map[string]any{
		"old_sid":    resumed2.SID,
		"resume_seq": 3,
		"proof":      base64.RawURLEncoding.EncodeToString(proofBytes3),
	})
	if recAfterTTL.Code != http.StatusUnauthorized {
		t.Fatalf("auth/resume after 12h TTL expected 401, got %d", recAfterTTL.Code)
	}

	// Start a fresh session and test auth/logout immediate revocation + key wipe.
	sid2, resumeToken2, clientKeys2 := performLogin()
	sess2, ok := mgr.ValidateSession(sid2)
	if !ok {
		t.Fatalf("sid2 should be valid before logout")
	}
	logoutSubkey, err := agycrypto.DeriveSubkey(clientKeys2.ClientToServer, "agyremote-v1-logout:"+sid2)
	if err != nil {
		t.Fatalf("DeriveSubkey(logout): %v", err)
	}
	logoutCipher := agycrypto.NewFrameCipher("logout:"+sid2, logoutSubkey, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	logoutPlain, _ := json.Marshal(map[string]string{"resume_token": resumeToken2})
	logoutFrame, err := logoutCipher.EncryptWithSeq(0, logoutPlain)
	if err != nil {
		t.Fatalf("EncryptWithSeq(logout): %v", err)
	}

	// Tampered logout frame must be rejected and leave session active.
	badLogoutFrame := append([]byte(nil), logoutFrame...)
	badLogoutFrame[len(badLogoutFrame)-1] ^= 0xff
	recBadLogout := postJSON(mgr.HandleAuthLogout, "/api/v1/auth/logout", map[string]string{
		"sid":   sid2,
		"frame": base64.RawURLEncoding.EncodeToString(badLogoutFrame),
	})
	if recBadLogout.Code != http.StatusUnauthorized {
		t.Fatalf("tampered logout expected 401, got %d", recBadLogout.Code)
	}
	if _, ok := mgr.ValidateSession(sid2); !ok {
		t.Fatalf("session must stay active after rejected logout")
	}

	recLogout := postJSON(mgr.HandleAuthLogout, "/api/v1/auth/logout", map[string]string{
		"sid":   sid2,
		"frame": base64.RawURLEncoding.EncodeToString(logoutFrame),
	})
	if recLogout.Code != http.StatusOK {
		t.Fatalf("auth/logout expected 200, got %d: %s", recLogout.Code, recLogout.Body.String())
	}
	if _, ok := mgr.ValidateSession(sid2); ok {
		t.Fatalf("session must be revoked immediately after auth/logout")
	}
	if _, err := sess2.Cipher.Encrypt([]byte("probe")); !errors.Is(err, agycrypto.ErrCipherWiped) {
		t.Fatalf("expected ErrCipherWiped after logout, got %v", err)
	}
}

func TestAuthOriginIncludesAndroidApkKeyHash(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	androidOrigin := "android:apk-key-hash:2jmj7l5rSw0yVb-vlWAYkK-YBwk"
	cfg := Config{
		RPID:      "rc.example.com",
		RPName:    "AgyRemote",
		RPOrigins: []string{"https://rc.example.com", androidOrigin},
	}

	verifier, err := NewWebAuthnVerifier(cfg)
	if err != nil {
		t.Fatalf("NewWebAuthnVerifier rejected android:apk-key-hash origin: %v", err)
	}

	mgr, err := NewManager(cfg, st, verifier)
	if err != nil {
		t.Fatalf("NewManager with production verifier: %v", err)
	}
	if mgr == nil {
		t.Fatalf("NewManager returned nil")
	}
}

func buildTestES256Attestation(t *testing.T, rpID, origin, challengeB64 string, credID []byte, priv *ecdsa.PrivateKey, signCount uint32) json.RawMessage {
	t.Helper()

	rpHash := sha256.Sum256([]byte(rpID))
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	var coseKey []byte
	coseKey = append(coseKey, 0xa5)
	coseKey = append(coseKey, 0x01, 0x02) // kty: EC2
	coseKey = append(coseKey, 0x03, 0x26) // alg: ES256 (-7)
	coseKey = append(coseKey, 0x20, 0x01) // crv: P-256 (1)
	coseKey = append(coseKey, 0x21, 0x58, 0x20)
	coseKey = append(coseKey, xBytes...)
	coseKey = append(coseKey, 0x22, 0x58, 0x20)
	coseKey = append(coseKey, yBytes...)

	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x45) // UP | UV | AT
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)
	authData = append(authData, make([]byte, 16)...) // zero AAGUID
	var cidLen [2]byte
	binary.BigEndian.PutUint16(cidLen[:], uint16(len(credID)))
	authData = append(authData, cidLen[:]...)
	authData = append(authData, credID...)
	authData = append(authData, coseKey...)

	var attObj []byte
	attObj = append(attObj, 0xa3)
	attObj = append(attObj, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e')
	attObj = append(attObj, 0x67, 'a', 't', 't', 'S', 't', 'm', 't', 0xa0)
	attObj = append(attObj, 0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a')
	if len(authData) > 255 {
		t.Fatalf("unexpected authData len %d", len(authData))
	}
	attObj = append(attObj, 0x58, byte(len(authData)))
	attObj = append(attObj, authData...)

	clientData, _ := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": challengeB64,
		"origin":    origin,
	})

	credB64 := base64.RawURLEncoding.EncodeToString(credID)
	attJSON, _ := json.Marshal(map[string]any{
		"id":    credB64,
		"rawId": credB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
		},
	})
	return attJSON
}

func buildTestES256Assertion(t *testing.T, rpID, origin, challengeB64, userID string, credID []byte, priv *ecdsa.PrivateKey, signCount uint32) json.RawMessage {
	t.Helper()

	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x05) // UP | UV
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)

	clientData, _ := json.Marshal(map[string]any{
		"type":      "webauthn.get",
		"challenge": challengeB64,
		"origin":    origin,
	})
	cdHash := sha256.Sum256(clientData)

	signed := make([]byte, 0, len(authData)+len(cdHash))
	signed = append(signed, authData...)
	signed = append(signed, cdHash[:]...)
	digest := sha256.Sum256(signed)

	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.SignASN1: %v", err)
	}

	credB64 := base64.RawURLEncoding.EncodeToString(credID)
	assertJSON, _ := json.Marshal(map[string]any{
		"id":    credB64,
		"rawId": credB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
			"signature":         base64.RawURLEncoding.EncodeToString(sig),
			"userHandle":        base64.RawURLEncoding.EncodeToString([]byte(userID)),
		},
	})
	return assertJSON
}

func TestAuthRealGoWebAuthnAndroidOriginAndCloneProtection(t *testing.T) {
	androidOrigin := "android:apk-key-hash:2jmj7l5rSw0yVb-vlWAYkK-YBwk"
	mgr, st, _ := newTestManager(t, nil) // nil -> real production go-webauthn verifier

	payload, err := mgr.StartPairingWindow()
	if err != nil {
		t.Fatalf("StartPairingWindow: %v", err)
	}
	serverPubBytes, _ := base64.RawURLEncoding.DecodeString(payload.ServerPub)
	var serverPub [32]byte
	copy(serverPub[:], serverPubBytes)
	pairToken, _ := base64.RawURLEncoding.DecodeString(payload.PairToken)

	clientKP, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}

	beginPlain, _ := json.Marshal(map[string]any{
		"device_name": "Android-Real",
		"device_pub":  base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
	})
	beginEnv, _ := agycrypto.SealPairing(serverPub, pairToken, beginPlain)
	recBegin := postJSON(mgr.HandlePairBegin, "/api/v1/pair/begin", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(beginEnv),
	})
	if recBegin.Code != http.StatusOK {
		t.Fatalf("pair/begin failed: %d %s", recBegin.Code, recBegin.Body.String())
	}

	var beginResp struct {
		Envelope string `json:"envelope"`
	}
	_ = json.Unmarshal(recBegin.Body.Bytes(), &beginResp)
	beginRespEnv, _ := base64.RawURLEncoding.DecodeString(beginResp.Envelope)
	beginRespPlain, _ := agycrypto.OpenPairing(clientKP.Private, pairToken, beginRespEnv)

	var beginDec struct {
		PairSessionID   string          `json:"pair_session_id"`
		DeviceID        string          `json:"device_id"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
	}
	_ = json.Unmarshal(beginRespPlain, &beginDec)
	var createOpts struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(beginDec.WebAuthnOptions, &createOpts)

	passkeyPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey: %v", err)
	}
	credID := []byte("real-cred-id-01")

	// Wrong Android apk-key-hash origin must fail attestation verification.
	badAtt := buildTestES256Attestation(t, "rc.example.com", "android:apk-key-hash:WRONG", createOpts.Challenge, credID, passkeyPriv, 1)
	badFinishPlain, _ := json.Marshal(map[string]any{
		"pair_session_id": beginDec.PairSessionID,
		"device_name":     "Android-Real",
		"device_pub":      base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
		"attestation":     badAtt,
	})
	badFinishEnv, _ := agycrypto.SealPairing(serverPub, pairToken, badFinishPlain)
	recBadFinish := postJSON(mgr.HandlePairFinish, "/api/v1/pair/finish", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(badFinishEnv),
	})
	if recBadFinish.Code != http.StatusForbidden {
		t.Fatalf("wrong android origin expected 403, got %d", recBadFinish.Code)
	}

	// Matching android:apk-key-hash origin must pass real go-webauthn verification.
	goodAtt := buildTestES256Attestation(t, "rc.example.com", androidOrigin, createOpts.Challenge, credID, passkeyPriv, 1)
	goodFinishPlain, _ := json.Marshal(map[string]any{
		"pair_session_id": beginDec.PairSessionID,
		"device_name":     "Android-Real",
		"device_pub":      base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
		"attestation":     goodAtt,
	})
	goodFinishEnv, _ := agycrypto.SealPairing(serverPub, pairToken, goodFinishPlain)
	recGoodFinish := postJSON(mgr.HandlePairFinish, "/api/v1/pair/finish", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(goodFinishEnv),
	})
	if recGoodFinish.Code != http.StatusOK {
		t.Fatalf("valid android origin expected 200, got %d: %s", recGoodFinish.Code, recGoodFinish.Body.String())
	}

	serverPubStatic := st.ServerKey().Public
	doRealLogin := func(signCount uint32) int {
		cEph, _ := agycrypto.GenerateKeyPair()
		recAB := postJSON(mgr.HandleAuthBegin, "/api/v1/auth/begin", map[string]string{
			"device_id": beginDec.DeviceID,
			"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
		})
		if recAB.Code != http.StatusOK {
			t.Fatalf("auth/begin failed: %d %s", recAB.Code, recAB.Body.String())
		}
		var ab struct {
			HandshakeID     string          `json:"handshake_id"`
			SEph            string          `json:"s_eph"`
			WebAuthnOptions json.RawMessage `json:"webauthn_options"`
			HandshakeTag    string          `json:"handshake_tag"`
		}
		_ = json.Unmarshal(recAB.Body.Bytes(), &ab)
		sEphBytes, _ := base64.RawURLEncoding.DecodeString(ab.SEph)
		var sEphPub [32]byte
		copy(sEphPub[:], sEphBytes)
		var reqOpts struct {
			Challenge string `json:"challenge"`
		}
		_ = json.Unmarshal(ab.WebAuthnOptions, &reqOpts)
		chBytes, _ := base64.RawURLEncoding.DecodeString(reqOpts.Challenge)
		tagBytes, _ := base64.RawURLEncoding.DecodeString(ab.HandshakeTag)

		keys, err := agycrypto.DeriveClientSession(clientKP.Private, cEph.Private, serverPubStatic, sEphPub, chBytes)
		if err != nil {
			t.Fatalf("DeriveClientSession: %v", err)
		}
		if !agycrypto.VerifyHandshakeTag(keys.TagKey, beginDec.DeviceID, cEph.Public, sEphPub, chBytes, tagBytes) {
			t.Fatalf("VerifyHandshakeTag failed")
		}
		assertionJSON := buildTestES256Assertion(t, "rc.example.com", androidOrigin, reqOpts.Challenge, beginDec.DeviceID, credID, passkeyPriv, signCount)
		hc := agycrypto.NewFrameCipher(ab.HandshakeID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
		defer hc.Wipe()
		seq0, _ := hc.EncryptWithSeq(0, assertionJSON)
		recAF := postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
			"handshake_id": ab.HandshakeID,
			"frame":        base64.RawURLEncoding.EncodeToString(seq0),
		})
		return recAF.Code
	}

	// SignCount 2 (> 1) must succeed.
	if code := doRealLogin(2); code != http.StatusOK {
		t.Fatalf("real go-webauthn login with signCount=2 expected 200, got %d", code)
	}
	// Stale/replayed non-zero signCount=2 must trigger CloneWarning and be rejected!
	if code := doRealLogin(2); code != http.StatusUnauthorized {
		t.Fatalf("cloned/stale signCount=2 expected 401, got %d", code)
	}

	// Also test Proton Pass synced passkey path: signCount 0 -> 0 -> 0 passes cleanly.
	payloadZero, err := mgr.StartPairingWindow()
	if err != nil {
		t.Fatalf("StartPairingWindow(zero): %v", err)
	}
	tokenZero, _ := base64.RawURLEncoding.DecodeString(payloadZero.PairToken)
	clientKPZero, _ := agycrypto.GenerateKeyPair()
	beginPlainZero, _ := json.Marshal(map[string]any{
		"device_name": "Android-Synced-Passkey",
		"device_pub":  base64.RawURLEncoding.EncodeToString(clientKPZero.Public[:]),
	})
	beginEnvZero, _ := agycrypto.SealPairing(serverPub, tokenZero, beginPlainZero)
	recBeginZero := postJSON(mgr.HandlePairBegin, "/api/v1/pair/begin", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(beginEnvZero),
	})
	if recBeginZero.Code != http.StatusOK {
		t.Fatalf("pair/begin zero failed: %d", recBeginZero.Code)
	}
	var brZero struct {
		Envelope string `json:"envelope"`
	}
	_ = json.Unmarshal(recBeginZero.Body.Bytes(), &brZero)
	brZeroEnv, _ := base64.RawURLEncoding.DecodeString(brZero.Envelope)
	brZeroPlain, _ := agycrypto.OpenPairing(clientKPZero.Private, tokenZero, brZeroEnv)
	var decZero struct {
		PairSessionID   string          `json:"pair_session_id"`
		DeviceID        string          `json:"device_id"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
	}
	_ = json.Unmarshal(brZeroPlain, &decZero)
	var coZero struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(decZero.WebAuthnOptions, &coZero)

	privZero, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	credIDZero := []byte("real-cred-zero-01")
	attZero := buildTestES256Attestation(t, "rc.example.com", androidOrigin, coZero.Challenge, credIDZero, privZero, 0)
	finPlainZero, _ := json.Marshal(map[string]any{
		"pair_session_id": decZero.PairSessionID,
		"device_name":     "Android-Synced-Passkey",
		"device_pub":      base64.RawURLEncoding.EncodeToString(clientKPZero.Public[:]),
		"attestation":     attZero,
	})
	finEnvZero, _ := agycrypto.SealPairing(serverPub, tokenZero, finPlainZero)
	recFinZero := postJSON(mgr.HandlePairFinish, "/api/v1/pair/finish", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(finEnvZero),
	})
	if recFinZero.Code != http.StatusOK {
		t.Fatalf("pair/finish zero failed: %d %s", recFinZero.Code, recFinZero.Body.String())
	}

	for attempt := 0; attempt < 2; attempt++ {
		cEph, _ := agycrypto.GenerateKeyPair()
		recAB := postJSON(mgr.HandleAuthBegin, "/api/v1/auth/begin", map[string]string{
			"device_id": decZero.DeviceID,
			"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
		})
		if recAB.Code != http.StatusOK {
			t.Fatalf("zero signCount auth/begin attempt %d failed: %d", attempt, recAB.Code)
		}
		var ab struct {
			HandshakeID     string          `json:"handshake_id"`
			SEph            string          `json:"s_eph"`
			WebAuthnOptions json.RawMessage `json:"webauthn_options"`
		}
		_ = json.Unmarshal(recAB.Body.Bytes(), &ab)
		sEphBytes, _ := base64.RawURLEncoding.DecodeString(ab.SEph)
		var sEphPub [32]byte
		copy(sEphPub[:], sEphBytes)
		var reqOpts struct {
			Challenge string `json:"challenge"`
		}
		_ = json.Unmarshal(ab.WebAuthnOptions, &reqOpts)
		chBytes, _ := base64.RawURLEncoding.DecodeString(reqOpts.Challenge)
		keys, _ := agycrypto.DeriveClientSession(clientKPZero.Private, cEph.Private, serverPubStatic, sEphPub, chBytes)
		assertionJSON := buildTestES256Assertion(t, "rc.example.com", androidOrigin, reqOpts.Challenge, decZero.DeviceID, credIDZero, privZero, 0)
		hc := agycrypto.NewFrameCipher(ab.HandshakeID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
		seq0, _ := hc.EncryptWithSeq(0, assertionJSON)
		hc.Wipe()
		recAF := postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
			"handshake_id": ab.HandshakeID,
			"frame":        base64.RawURLEncoding.EncodeToString(seq0),
		})
		if recAF.Code != http.StatusOK {
			t.Fatalf("synced passkey signCount=0 login attempt %d expected 200, got %d: %s", attempt, recAF.Code, recAF.Body.String())
		}
	}
}

func TestAuthSubkeyDomainSeparationAcrossFlows(t *testing.T) {
	mgr, st, _ := newTestManager(t, &mockWebAuthnVerifier{})
	deviceID, clientKP, _ := pairDeviceViaHTTP(t, mgr, "Mobile-Domain")
	serverPub := st.ServerKey().Public

	cEph, _ := agycrypto.GenerateKeyPair()
	recBegin := postJSON(mgr.HandleAuthBegin, "/api/v1/auth/begin", map[string]string{
		"device_id": deviceID,
		"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
	})
	if recBegin.Code != http.StatusOK {
		t.Fatalf("auth/begin: %d", recBegin.Code)
	}
	var ab struct {
		HandshakeID     string          `json:"handshake_id"`
		SEph            string          `json:"s_eph"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
	}
	_ = json.Unmarshal(recBegin.Body.Bytes(), &ab)
	sEphBytes, _ := base64.RawURLEncoding.DecodeString(ab.SEph)
	var sEphPub [32]byte
	copy(sEphPub[:], sEphBytes)
	var reqOpts struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(ab.WebAuthnOptions, &reqOpts)
	chBytes, _ := base64.RawURLEncoding.DecodeString(reqOpts.Challenge)
	keys, _ := agycrypto.DeriveClientSession(clientKP.Private, cEph.Private, serverPub, sEphPub, chBytes)

	// Root keys handle auth/finish (seq=0) and initial WS (seq>=1).
	hsCipher := agycrypto.NewFrameCipher(ab.HandshakeID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	assertionJSON, _ := json.Marshal(map[string]string{"challenge": reqOpts.Challenge})
	seq0, _ := hsCipher.EncryptWithSeq(0, assertionJSON)

	// Using root key on logout must fail because logout requires DeriveSubkey(k_c2s, "agyremote-v1-logout:"+sid).
	recFinish := postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
		"handshake_id": ab.HandshakeID,
		"frame":        base64.RawURLEncoding.EncodeToString(seq0),
	})
	if recFinish.Code != http.StatusOK {
		t.Fatalf("auth/finish: %d", recFinish.Code)
	}
	var finResp struct {
		Frame string `json:"frame"`
	}
	_ = json.Unmarshal(recFinish.Body.Bytes(), &finResp)
	finFrame, _ := base64.RawURLEncoding.DecodeString(finResp.Frame)
	finPlain, _ := hsCipher.DecryptWithSeq(0, finFrame)
	hsCipher.Wipe()

	var sessOut struct {
		SID         string `json:"sid"`
		ResumeToken string `json:"resume_token"`
	}
	_ = json.Unmarshal(finPlain, &sessOut)

	// Root key on auth/logout for the initial sid must fail (preventing seq=0 reuse with auth/finish).
	proofPlain, _ := json.Marshal(map[string]string{"resume_token": sessOut.ResumeToken})
	badInitLogoutCli := agycrypto.NewFrameCipher("logout:"+sessOut.SID, keys.ClientToServer, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	badInitLogoutFrame, _ := badInitLogoutCli.EncryptWithSeq(0, proofPlain)
	recBadInitLogout := postJSON(mgr.HandleAuthLogout, "/api/v1/auth/logout", map[string]string{
		"sid":   sessOut.SID,
		"frame": base64.RawURLEncoding.EncodeToString(badInitLogoutFrame),
	})
	if recBadInitLogout.Code != http.StatusUnauthorized {
		t.Fatalf("auth/logout on initial sid using raw root key expected 401, got %d", recBadInitLogout.Code)
	}

	// Root key on auth/resume must fail (must use DeriveSubkey).
	rootResumeCipher := agycrypto.NewFrameCipher("resume:"+sessOut.SID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	rootProof, _ := rootResumeCipher.EncryptWithSeq(1, proofPlain)
	recRootResume := postJSON(mgr.HandleAuthResume, "/api/v1/auth/resume", map[string]any{
		"old_sid":    sessOut.SID,
		"resume_seq": 1,
		"proof":      base64.RawURLEncoding.EncodeToString(rootProof),
	})
	if recRootResume.Code != http.StatusUnauthorized {
		t.Fatalf("auth/resume using raw root key instead of subkey expected 401, got %d", recRootResume.Code)
	}

	// Perform valid resume with subkey to get rotated new_sid.
	resC2S, _ := agycrypto.DeriveSubkey(keys.ClientToServer, "agyremote-v1-resume-c2s:"+sessOut.SID)
	resS2C, _ := agycrypto.DeriveSubkey(keys.ServerToClient, "agyremote-v1-resume-s2c:"+sessOut.SID)
	subResumeCipher := agycrypto.NewFrameCipher("resume:"+sessOut.SID, resC2S, resS2C, agycrypto.DirC2S, agycrypto.DirS2C)
	subProof, _ := subResumeCipher.EncryptWithSeq(1, proofPlain)
	recSubResume := postJSON(mgr.HandleAuthResume, "/api/v1/auth/resume", map[string]any{
		"old_sid":    sessOut.SID,
		"resume_seq": 1,
		"proof":      base64.RawURLEncoding.EncodeToString(subProof),
	})
	if recSubResume.Code != http.StatusOK {
		t.Fatalf("auth/resume using subkey expected 200, got %d", recSubResume.Code)
	}
	var r2 struct {
		Frame string `json:"frame"`
	}
	_ = json.Unmarshal(recSubResume.Body.Bytes(), &r2)
	r2Frame, _ := base64.RawURLEncoding.DecodeString(r2.Frame)
	r2Plain, _ := subResumeCipher.DecryptWithSeq(1, r2Frame)
	var rotated struct {
		SID string `json:"sid"`
	}
	_ = json.Unmarshal(r2Plain, &rotated)

	// Root key on rotated WS session must fail (must use DeriveSubkey agyremote-v1-ws-*).
	rotatedSess, ok := mgr.ValidateSession(rotated.SID)
	if !ok {
		t.Fatalf("rotated session missing")
	}
	badRootWS := agycrypto.NewFrameCipher(rotated.SID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	badWSFrame, _ := badRootWS.Encrypt([]byte(`{"type":"request"}`))
	if _, err := rotatedSess.Cipher.Decrypt(badWSFrame); err == nil {
		t.Fatalf("rotated WS session accepted frame encrypted with raw root key instead of ws subkey")
	}

	// Root key on auth/logout must fail, while logout subkey on rotated.SID succeeds.
	badRootLogout := agycrypto.NewFrameCipher("logout:"+rotated.SID, keys.ClientToServer, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	badLogoutFrame, _ := badRootLogout.EncryptWithSeq(0, proofPlain)
	recBadRootLogout := postJSON(mgr.HandleAuthLogout, "/api/v1/auth/logout", map[string]string{
		"sid":   rotated.SID,
		"frame": base64.RawURLEncoding.EncodeToString(badLogoutFrame),
	})
	if recBadRootLogout.Code != http.StatusUnauthorized {
		t.Fatalf("auth/logout using raw root key expected 401, got %d", recBadRootLogout.Code)
	}

	logoutKey, _ := agycrypto.DeriveSubkey(keys.ClientToServer, "agyremote-v1-logout:"+rotated.SID)
	goodLogout := agycrypto.NewFrameCipher("logout:"+rotated.SID, logoutKey, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	goodLogoutFrame, _ := goodLogout.EncryptWithSeq(0, proofPlain)
	recGoodLogout := postJSON(mgr.HandleAuthLogout, "/api/v1/auth/logout", map[string]string{
		"sid":   rotated.SID,
		"frame": base64.RawURLEncoding.EncodeToString(goodLogoutFrame),
	})
	if recGoodLogout.Code != http.StatusOK {
		t.Fatalf("auth/logout using logout subkey on rotated sid expected 200, got %d", recGoodLogout.Code)
	}
}

func TestAuthRevokeAndConcurrentSignCountProtection(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	st, err := store.Open(statePath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	androidOrigin := "android:apk-key-hash:2jmj7l5rSw0yVb-vlWAYkK-YBwk"
	cfg := Config{
		RPID:      "rc.example.com",
		RPName:    "AgyRemote",
		RPOrigins: []string{"https://rc.example.com", androidOrigin},
	}
	mgr, err := NewManager(cfg, st, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	// Pair device with real go-webauthn verifier.
	payload, _ := mgr.StartPairingWindow()
	serverPubBytes, _ := base64.RawURLEncoding.DecodeString(payload.ServerPub)
	var serverPub [32]byte
	copy(serverPub[:], serverPubBytes)
	pairToken, _ := base64.RawURLEncoding.DecodeString(payload.PairToken)
	clientKP, _ := agycrypto.GenerateKeyPair()

	beginPlain, _ := json.Marshal(map[string]any{
		"device_name": "Android-Revoke-Race",
		"device_pub":  base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
	})
	beginEnv, _ := agycrypto.SealPairing(serverPub, pairToken, beginPlain)
	recBegin := postJSON(mgr.HandlePairBegin, "/api/v1/pair/begin", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(beginEnv),
	})
	var br struct {
		Envelope string `json:"envelope"`
	}
	_ = json.Unmarshal(recBegin.Body.Bytes(), &br)
	brEnv, _ := base64.RawURLEncoding.DecodeString(br.Envelope)
	brPlain, _ := agycrypto.OpenPairing(clientKP.Private, pairToken, brEnv)
	var dec struct {
		PairSessionID   string          `json:"pair_session_id"`
		DeviceID        string          `json:"device_id"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
	}
	_ = json.Unmarshal(brPlain, &dec)
	var co struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(dec.WebAuthnOptions, &co)

	passkeyPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	credID := []byte("real-cred-revoke-01")
	att := buildTestES256Attestation(t, "rc.example.com", androidOrigin, co.Challenge, credID, passkeyPriv, 1)
	finPlain, _ := json.Marshal(map[string]any{
		"pair_session_id": dec.PairSessionID,
		"device_name":     "Android-Revoke-Race",
		"device_pub":      base64.RawURLEncoding.EncodeToString(clientKP.Public[:]),
		"attestation":     att,
	})
	finEnv, _ := agycrypto.SealPairing(serverPub, pairToken, finPlain)
	recFin := postJSON(mgr.HandlePairFinish, "/api/v1/pair/finish", map[string]string{
		"envelope": base64.RawURLEncoding.EncodeToString(finEnv),
	})
	if recFin.Code != http.StatusOK {
		t.Fatalf("pair/finish: %d", recFin.Code)
	}

	startLogin := func(signCount uint32) (string, string, *agycrypto.FrameCipher) {
		cEph, _ := agycrypto.GenerateKeyPair()
		recAB := postJSON(mgr.HandleAuthBegin, "/api/v1/auth/begin", map[string]string{
			"device_id": dec.DeviceID,
			"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
		})
		if recAB.Code != http.StatusOK {
			t.Fatalf("auth/begin: %d", recAB.Code)
		}
		var ab struct {
			HandshakeID     string          `json:"handshake_id"`
			SEph            string          `json:"s_eph"`
			WebAuthnOptions json.RawMessage `json:"webauthn_options"`
		}
		_ = json.Unmarshal(recAB.Body.Bytes(), &ab)
		sEphBytes, _ := base64.RawURLEncoding.DecodeString(ab.SEph)
		var sEphPub [32]byte
		copy(sEphPub[:], sEphBytes)
		var ro struct {
			Challenge string `json:"challenge"`
		}
		_ = json.Unmarshal(ab.WebAuthnOptions, &ro)
		chBytes, _ := base64.RawURLEncoding.DecodeString(ro.Challenge)
		keys, _ := agycrypto.DeriveClientSession(clientKP.Private, cEph.Private, serverPub, sEphPub, chBytes)
		assertion := buildTestES256Assertion(t, "rc.example.com", androidOrigin, ro.Challenge, dec.DeviceID, credID, passkeyPriv, signCount)
		hc := agycrypto.NewFrameCipher(ab.HandshakeID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
		seq0, _ := hc.EncryptWithSeq(0, assertion)
		return ab.HandshakeID, base64.RawURLEncoding.EncodeToString(seq0), hc
	}

	// Concurrent logins with signCount=5 vs signCount=5: strictly serialized per device so at most ONE succeeds!
	hsA, frameA, hcA := startLogin(5)
	hsB, frameB, hcB := startLogin(5)
	defer hcA.Wipe()
	defer hcB.Wipe()

	var wg sync.WaitGroup
	codes := make([]int, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		codes[0] = postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
			"handshake_id": hsA,
			"frame":        frameA,
		}).Code
	}()
	go func() {
		defer wg.Done()
		codes[1] = postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
			"handshake_id": hsB,
			"frame":        frameB,
		}).Code
	}()
	wg.Wait()

	okCount := 0
	for _, c := range codes {
		if c == http.StatusOK {
			okCount++
		}
	}
	if okCount != 1 {
		t.Fatalf("concurrent equal signCount=5 logins must allow exactly 1 success (CloneWarning on second), got codes=%v", codes)
	}

	// Verify active session gets revoked immediately by DeleteDevice + RevokeDeviceSessions.
	hsActive, frameActive, hcActive := startLogin(6)
	recActive := postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
		"handshake_id": hsActive,
		"frame":        frameActive,
	})
	if recActive.Code != http.StatusOK {
		t.Fatalf("login signCount=6 failed: %d", recActive.Code)
	}
	var af struct {
		Frame string `json:"frame"`
	}
	_ = json.Unmarshal(recActive.Body.Bytes(), &af)
	afFrame, _ := base64.RawURLEncoding.DecodeString(af.Frame)
	afPlain, _ := hcActive.DecryptWithSeq(0, afFrame)
	hcActive.Wipe()
	var activeOut struct {
		SID string `json:"sid"`
	}
	_ = json.Unmarshal(afPlain, &activeOut)
	activeSess, ok := mgr.ValidateSession(activeOut.SID)
	if !ok {
		t.Fatalf("active session should validate before revoke")
	}

	// Start an in-flight handshake BEFORE deleting the device, then delete device before HandleAuthFinish!
	hsInFlight, frameInFlight, hcInFlight := startLogin(7)
	defer hcInFlight.Wipe()

	if err := st.DeleteDevice(dec.DeviceID); err != nil {
		t.Fatalf("DeleteDevice: %v", err)
	}
	mgr.RevokeDeviceSessions(dec.DeviceID)

	if _, ok := mgr.ValidateSession(activeOut.SID); ok {
		t.Fatalf("active session must be revoked immediately after RevokeDeviceSessions")
	}
	if _, err := activeSess.Cipher.Encrypt([]byte("probe")); !errors.Is(err, agycrypto.ErrCipherWiped) {
		t.Fatalf("expected ErrCipherWiped after RevokeDeviceSessions, got %v", err)
	}

	// In-flight HandleAuthFinish must fail 401 and NOT resurrect the deleted device in store or disk.
	recInFlight := postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
		"handshake_id": hsInFlight,
		"frame":        frameInFlight,
	})
	if recInFlight.Code != http.StatusUnauthorized {
		t.Fatalf("in-flight auth/finish for deleted device expected 401, got %d", recInFlight.Code)
	}
	if _, ok := st.GetDevice(dec.DeviceID); ok {
		t.Fatalf("deleted device was resurrected in store")
	}
	reopened, err := store.Open(statePath)
	if err != nil {
		t.Fatalf("store.Open after revoke: %v", err)
	}
	if len(reopened.ListDevices()) != 0 {
		t.Fatalf("deleted device resurrected on disk: %+v", reopened.ListDevices())
	}
}

func TestSessionCookieAuthAcrossRestartExpiryLogoutAndRevoke(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	st, err := store.Open(statePath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	now := time.Date(2026, 12, 8, 19, 0, 0, 0, time.UTC)
	cfg := Config{
		RPID:             "rc.example.com",
		RPName:           "AgyRemote",
		RPOrigins:        []string{"https://rc.example.com"},
		SessionHardTTL:   12 * time.Hour,
		SessionCookieTTL: 30 * 24 * time.Hour,
		PairTTL:          5 * time.Minute,
	}
	mgr, err := NewManager(cfg, st, &mockWebAuthnVerifier{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	mgr.now = func() time.Time { return now }

	deviceID, clientKP, _ := pairDeviceViaHTTP(t, mgr, "Mobile-Cookie")
	serverPub := st.ServerKey().Public

	// Perform initial passkey login and verify session_cookie is minted & persisted.
	cEph1, _ := agycrypto.GenerateKeyPair()
	recBegin := postJSON(mgr.HandleAuthBegin, "/api/v1/auth/begin", map[string]string{
		"device_id": deviceID,
		"c_eph":     base64.RawURLEncoding.EncodeToString(cEph1.Public[:]),
	})
	if recBegin.Code != http.StatusOK {
		t.Fatalf("auth/begin expected 200, got %d: %s", recBegin.Code, recBegin.Body.String())
	}
	var beginOut struct {
		HandshakeID     string          `json:"handshake_id"`
		SEph            string          `json:"s_eph"`
		WebAuthnOptions json.RawMessage `json:"webauthn_options"`
		HandshakeTag    string          `json:"handshake_tag"`
	}
	_ = json.Unmarshal(recBegin.Body.Bytes(), &beginOut)
	var opts struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(beginOut.WebAuthnOptions, &opts)
	ch1, _ := base64.RawURLEncoding.DecodeString(opts.Challenge)
	sEph1Raw, _ := base64.RawURLEncoding.DecodeString(beginOut.SEph)
	var sEph1 [32]byte
	copy(sEph1[:], sEph1Raw)
	keys1, err := agycrypto.DeriveClientSession(clientKP.Private, cEph1.Private, serverPub, sEph1, ch1)
	if err != nil {
		t.Fatalf("DeriveClientSession 1: %v", err)
	}
	hc1 := agycrypto.NewFrameCipher(beginOut.HandshakeID, keys1.ClientToServer, keys1.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	defer hc1.Wipe()
	assertionBytes, _ := json.Marshal(map[string]string{"challenge": opts.Challenge})
	seq0, _ := hc1.EncryptWithSeq(0, assertionBytes)

	recFinish := postJSON(mgr.HandleAuthFinish, "/api/v1/auth/finish", map[string]string{
		"handshake_id": beginOut.HandshakeID,
		"frame":        base64.RawURLEncoding.EncodeToString(seq0),
	})
	if recFinish.Code != http.StatusOK {
		t.Fatalf("auth/finish expected 200, got %d: %s", recFinish.Code, recFinish.Body.String())
	}
	var finResp struct {
		Frame string `json:"frame"`
	}
	_ = json.Unmarshal(recFinish.Body.Bytes(), &finResp)
	finFrame, _ := base64.RawURLEncoding.DecodeString(finResp.Frame)
	finPlain, err := hc1.DecryptWithSeq(0, finFrame)
	if err != nil {
		t.Fatalf("decrypt auth/finish: %v", err)
	}
	var finOut struct {
		SID             string `json:"sid"`
		ResumeToken     string `json:"resume_token"`
		ExpiresAt       string `json:"expires_at"`
		SessionCookie   string `json:"session_cookie"`
		CookieExpiresAt string `json:"cookie_expires_at"`
	}
	if err := json.Unmarshal(finPlain, &finOut); err != nil {
		t.Fatalf("unmarshal auth/finish: %v", err)
	}
	rawCookie, err := base64.RawURLEncoding.DecodeString(finOut.SessionCookie)
	if err != nil || len(rawCookie) != 32 {
		t.Fatalf("expected 32-byte session_cookie, got err=%v len=%d", err, len(rawCookie))
	}
	if finOut.CookieExpiresAt == "" {
		t.Fatalf("expected non-empty cookie_expires_at")
	}

	devSaved, ok := st.GetDevice(deviceID)
	if !ok {
		t.Fatalf("device missing in store")
	}
	wantHash := sha256.Sum256(rawCookie)
	if !bytes.Equal(devSaved.SessionCookieHash, wantHash[:]) {
		t.Fatalf("stored SessionCookieHash mismatch")
	}

	// Simulate daemon restart: reopen store and create a brand new auth.Manager.
	reopenedStore, err := store.Open(statePath)
	if err != nil {
		t.Fatalf("store.Open(restart): %v", err)
	}
	mgr2, err := NewManager(cfg, reopenedStore, &mockWebAuthnVerifier{})
	if err != nil {
		t.Fatalf("NewManager(restart): %v", err)
	}
	now = now.Add(5 * 24 * time.Hour)
	mgr2.now = func() time.Time { return now }

	doCookieAuth := func(m *Manager, cookieStr string) (int, string, string, agycrypto.SessionKeys, string) {
		cEph, _ := agycrypto.GenerateKeyPair()
		rb := postJSON(m.HandleAuthCookieBegin, "/api/v1/auth/cookie/begin", map[string]string{
			"device_id": deviceID,
			"c_eph":     base64.RawURLEncoding.EncodeToString(cEph.Public[:]),
		})
		if rb.Code != http.StatusOK {
			return rb.Code, "", "", agycrypto.SessionKeys{}, ""
		}
		var cb struct {
			HandshakeID  string `json:"handshake_id"`
			SEph         string `json:"s_eph"`
			Challenge    string `json:"challenge"`
			HandshakeTag string `json:"handshake_tag"`
		}
		_ = json.Unmarshal(rb.Body.Bytes(), &cb)
		sEphRaw, _ := base64.RawURLEncoding.DecodeString(cb.SEph)
		var sEphPub [32]byte
		copy(sEphPub[:], sEphRaw)
		ch, _ := base64.RawURLEncoding.DecodeString(cb.Challenge)
		tag, _ := base64.RawURLEncoding.DecodeString(cb.HandshakeTag)

		keys, dErr := agycrypto.DeriveClientSession(clientKP.Private, cEph.Private, reopenedStore.ServerKey().Public, sEphPub, ch)
		if dErr != nil {
			t.Fatalf("DeriveClientSession cookie: %v", dErr)
		}
		if !agycrypto.VerifyHandshakeTag(keys.TagKey, deviceID, cEph.Public, sEphPub, ch, tag) {
			t.Fatalf("cookie handshake_tag verification failed")
		}
		hc := agycrypto.NewFrameCipher(cb.HandshakeID, keys.ClientToServer, keys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
		defer hc.Wipe()
		reqPlain, _ := json.Marshal(map[string]string{"session_cookie": cookieStr})
		frame, _ := hc.EncryptWithSeq(0, reqPlain)
		rf := postJSON(m.HandleAuthCookieFinish, "/api/v1/auth/cookie/finish", map[string]string{
			"handshake_id": cb.HandshakeID,
			"frame":        base64.RawURLEncoding.EncodeToString(frame),
		})
		if rf.Code != http.StatusOK {
			return rf.Code, "", "", keys, ""
		}
		var fr struct {
			Frame string `json:"frame"`
		}
		_ = json.Unmarshal(rf.Body.Bytes(), &fr)
		frBytes, _ := base64.RawURLEncoding.DecodeString(fr.Frame)
		plain, decErr := hc.DecryptWithSeq(0, frBytes)
		if decErr != nil {
			t.Fatalf("decrypt cookie finish: %v", decErr)
		}
		var out struct {
			SID             string `json:"sid"`
			ResumeToken     string `json:"resume_token"`
			ExpiresAt       string `json:"expires_at"`
			CookieExpiresAt string `json:"cookie_expires_at"`
		}
		_ = json.Unmarshal(plain, &out)
		return rf.Code, out.SID, out.ResumeToken, keys, out.CookieExpiresAt
	}

	// Wrong cookie -> 401.
	badCookie := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))
	if code, _, _, _, _ := doCookieAuth(mgr2, badCookie); code != http.StatusUnauthorized {
		t.Fatalf("wrong session_cookie expected 401, got %d", code)
	}

	// Valid cookie succeeds across daemon restart and establishes working WS cipher.
	code, sid2, rt2, keys2, cookieExp2 := doCookieAuth(mgr2, finOut.SessionCookie)
	if code != http.StatusOK || sid2 == "" || rt2 == "" || cookieExp2 == "" {
		t.Fatalf("valid cookie auth failed: code=%d sid=%q rt=%q", code, sid2, rt2)
	}
	sess2, ok := mgr2.ValidateSession(sid2)
	if !ok {
		t.Fatalf("cookie session %s did not validate", sid2)
	}
	wsClient2 := agycrypto.NewFrameCipher(sid2, keys2.ClientToServer, keys2.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	c2sMsg, _ := wsClient2.Encrypt([]byte(`{"type":"request","id":"cookie-1"}`))
	decMsg, err := sess2.Cipher.Decrypt(c2sMsg)
	if err != nil || string(decMsg) != `{"type":"request","id":"cookie-1"}` {
		t.Fatalf("cookie WS FrameCipher failed: err=%v pt=%q", err, decMsg)
	}

	// Logout with revoke_cookie=false preserves cookie hash.
	logoutKey1, _ := agycrypto.DeriveSubkey(keys2.ClientToServer, "agyremote-v1-logout:"+sid2)
	logoutCipher1 := agycrypto.NewFrameCipher("logout:"+sid2, logoutKey1, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	lp1, _ := json.Marshal(map[string]any{"resume_token": rt2, "revoke_cookie": false})
	lf1, _ := logoutCipher1.EncryptWithSeq(0, lp1)
	recL1 := postJSON(mgr2.HandleAuthLogout, "/api/v1/auth/logout", map[string]string{
		"sid":   sid2,
		"frame": base64.RawURLEncoding.EncodeToString(lf1),
	})
	if recL1.Code != http.StatusOK {
		t.Fatalf("logout(revoke_cookie=false) expected 200, got %d", recL1.Code)
	}
	code, sid3, rt3, keys3, _ := doCookieAuth(mgr2, finOut.SessionCookie)
	if code != http.StatusOK || sid3 == "" {
		t.Fatalf("cookie auth after logout(revoke_cookie=false) expected 200, got %d", code)
	}

	// Logout with revoke_cookie=true clears cookie hash -> cookie/begin returns 401.
	logoutKey2, _ := agycrypto.DeriveSubkey(keys3.ClientToServer, "agyremote-v1-logout:"+sid3)
	logoutCipher2 := agycrypto.NewFrameCipher("logout:"+sid3, logoutKey2, [32]byte{}, agycrypto.DirC2S, agycrypto.DirS2C)
	lp2, _ := json.Marshal(map[string]any{"resume_token": rt3, "revoke_cookie": true})
	lf2, _ := logoutCipher2.EncryptWithSeq(0, lp2)
	recL2 := postJSON(mgr2.HandleAuthLogout, "/api/v1/auth/logout", map[string]string{
		"sid":   sid3,
		"frame": base64.RawURLEncoding.EncodeToString(lf2),
	})
	if recL2.Code != http.StatusOK {
		t.Fatalf("logout(revoke_cookie=true) expected 200, got %d", recL2.Code)
	}
	if codeAfterRevoke, _, _, _, _ := doCookieAuth(mgr2, finOut.SessionCookie); codeAfterRevoke != http.StatusUnauthorized {
		t.Fatalf("cookie/begin after revoke_cookie=true expected 401, got %d", codeAfterRevoke)
	}

	// Re-seed cookie and verify expiration on BOTH cookie/begin and in-flight cookie/finish.
	if err := reopenedStore.SetDeviceCookie(deviceID, wantHash[:], now.Add(time.Hour)); err != nil {
		t.Fatalf("SetDeviceCookie re-seed: %v", err)
	}
	cEphExp, _ := agycrypto.GenerateKeyPair()
	recExpBegin := postJSON(mgr2.HandleAuthCookieBegin, "/api/v1/auth/cookie/begin", map[string]string{
		"device_id": deviceID,
		"c_eph":     base64.RawURLEncoding.EncodeToString(cEphExp.Public[:]),
	})
	if recExpBegin.Code != http.StatusOK {
		t.Fatalf("in-flight cookie/begin expected 200, got %d", recExpBegin.Code)
	}
	var cbExp struct {
		HandshakeID string `json:"handshake_id"`
		SEph        string `json:"s_eph"`
		Challenge   string `json:"challenge"`
	}
	_ = json.Unmarshal(recExpBegin.Body.Bytes(), &cbExp)
	sEphExpRaw, _ := base64.RawURLEncoding.DecodeString(cbExp.SEph)
	var sEphExp [32]byte
	copy(sEphExp[:], sEphExpRaw)
	chExp, _ := base64.RawURLEncoding.DecodeString(cbExp.Challenge)
	keysExp, _ := agycrypto.DeriveClientSession(clientKP.Private, cEphExp.Private, reopenedStore.ServerKey().Public, sEphExp, chExp)
	hcExp := agycrypto.NewFrameCipher(cbExp.HandshakeID, keysExp.ClientToServer, keysExp.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	reqExpPlain, _ := json.Marshal(map[string]string{"session_cookie": finOut.SessionCookie})
	frameExp, _ := hcExp.EncryptWithSeq(0, reqExpPlain)

	// Advance clock past cookie expiry (1h) while still within 2m handshake TTL -> cookie/finish must return 401.
	now = now.Add(61 * time.Minute)
	recExpFinish := postJSON(mgr2.HandleAuthCookieFinish, "/api/v1/auth/cookie/finish", map[string]string{
		"handshake_id": cbExp.HandshakeID,
		"frame":        base64.RawURLEncoding.EncodeToString(frameExp),
	})
	if recExpFinish.Code != http.StatusUnauthorized {
		t.Fatalf("expired cookie/finish expected 401, got %d", recExpFinish.Code)
	}
	// cookie/begin must also return 401 when expired.
	if codeExp, _, _, _, _ := doCookieAuth(mgr2, finOut.SessionCookie); codeExp != http.StatusUnauthorized {
		t.Fatalf("expired cookie/begin expected 401, got %d", codeExp)
	}

	// Re-seed valid cookie, then delete device -> cookie/begin returns 401.
	if err := reopenedStore.SetDeviceCookie(deviceID, wantHash[:], now.Add(time.Hour)); err != nil {
		t.Fatalf("SetDeviceCookie re-seed 2: %v", err)
	}
	if err := reopenedStore.DeleteDevice(deviceID); err != nil {
		t.Fatalf("DeleteDevice: %v", err)
	}
	if codeDel, _, _, _, _ := doCookieAuth(mgr2, finOut.SessionCookie); codeDel != http.StatusUnauthorized {
		t.Fatalf("deleted device cookie/begin expected 401, got %d", codeDel)
	}
}
