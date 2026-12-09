package auth

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	agycrypto "agyremote/daemon/internal/crypto"
	"agyremote/daemon/internal/store"
)

// PairingPayload encodes the single-use QR payload printed by `agy-remote-daemon pair`.
type PairingPayload struct {
	V         int    `json:"v"`
	Host      string `json:"host"`
	ServerPub string `json:"server_pub"`
	PairToken string `json:"pair_token"`
}

type pairingWindow struct {
	id         string
	token      []byte
	expiresAt  time.Time
	burned     bool
	pendingReg *pendingPairRegistration
}

type pendingPairRegistration struct {
	pairSessionID string
	deviceID      string
	deviceName    string
	devicePub     [agycrypto.KeySize]byte
	regSession    []byte
}

func (w *pairingWindow) wipe() {
	w.burned = true
	clear(w.token)
	w.token = nil
	if w.pendingReg != nil {
		clear(w.pendingReg.regSession)
		w.pendingReg = nil
	}
}

type envelopePayload struct {
	Envelope string `json:"envelope"`
}

type pairBeginPlaintext struct {
	DeviceName string `json:"device_name"`
	DevicePub  string `json:"device_pub"`
}

type pairBeginRespPlaintext struct {
	PairSessionID   string          `json:"pair_session_id"`
	DeviceID        string          `json:"device_id"`
	WebAuthnOptions json.RawMessage `json:"webauthn_options"`
}

type pairFinishPlaintext struct {
	PairSessionID string          `json:"pair_session_id"`
	DeviceName    string          `json:"device_name"`
	DevicePub     string          `json:"device_pub"`
	Attestation   json.RawMessage `json:"attestation"`
}

type pairFinishRespPlaintext struct {
	DeviceID string `json:"device_id"`
	PairedAt string `json:"paired_at"`
}

// StartPairingWindow opens a fresh single-use 5-minute pairing window and
// invalidates any previous unconsumed pairing window.
func (m *Manager) StartPairingWindow() (PairingPayload, error) {
	token, err := randomBytes(32)
	if err != nil {
		return PairingPayload{}, err
	}
	windowID, err := randomToken(16)
	if err != nil {
		clear(token)
		return PairingPayload{}, err
	}

	serverPub := m.store.ServerKey().Public

	m.mu.Lock()
	if m.pairing != nil {
		m.pairing.wipe()
	}
	m.pairing = &pairingWindow{
		id:        windowID,
		token:     token,
		expiresAt: m.now().Add(m.cfg.PairTTL),
	}
	m.mu.Unlock()

	return PairingPayload{
		V:         1,
		Host:      m.cfg.RPID,
		ServerPub: base64.RawURLEncoding.EncodeToString(serverPub[:]),
		PairToken: base64.RawURLEncoding.EncodeToString(token),
	}, nil
}

// HandlePairBegin validates an active pairing window, decrypts the client's
// pairing envelope, and returns an encrypted WebAuthn registration challenge.
func (m *Manager) HandlePairBegin(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}

	windowID, token, ok := m.activePairingSnapshot()
	if !ok {
		writeJSONError(w, http.StatusForbidden, "no active pairing window")
		return
	}
	defer clear(token)

	var body envelopePayload
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}

	plaintext, err := m.openPairingEnvelope(body.Envelope, token)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "pairing envelope authentication failed")
		return
	}

	var req pairBeginPlaintext
	if err := json.Unmarshal(plaintext, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid pairing request")
		return
	}
	devicePub, err := decodeKey32(req.DevicePub)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid device_pub")
		return
	}
	deviceName := req.DeviceName
	if deviceName == "" {
		deviceName = "Android Client"
	}

	deviceID, err := randomToken(16)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to allocate device id")
		return
	}
	pairSessionID, err := randomToken(16)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to allocate pair session id")
		return
	}

	optsJSON, waSess, err := m.verifier.BeginRegistration(deviceID, deviceName)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create webauthn registration options")
		return
	}

	encodedRespEnv, err := sealPairingResponse(devicePub, token, pairBeginRespPlaintext{
		PairSessionID:   pairSessionID,
		DeviceID:        deviceID,
		WebAuthnOptions: optsJSON,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to seal pairing response")
		return
	}

	m.mu.Lock()
	if m.pairing == nil || m.pairing.id != windowID || m.pairing.burned || !m.now().Before(m.pairing.expiresAt) {
		m.mu.Unlock()
		writeJSONError(w, http.StatusForbidden, "pairing window expired or consumed")
		return
	}
	m.pairing.pendingReg = &pendingPairRegistration{
		pairSessionID: pairSessionID,
		deviceID:      deviceID,
		deviceName:    deviceName,
		devicePub:     devicePub,
		regSession:    waSess,
	}
	m.mu.Unlock()

	writeJSON(w, http.StatusOK, envelopePayload{
		Envelope: encodedRespEnv,
	})
}

// HandlePairFinish decrypts the registration attestation envelope, verifies the
// passkey credential, persists the device, and burns the single-use pair_token.
func (m *Manager) HandlePairFinish(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}

	windowID, token, pending, ok := m.activePairingWithPendingSnapshot()
	if !ok {
		writeJSONError(w, http.StatusForbidden, "no active pairing registration")
		return
	}
	defer clear(token)

	var body envelopePayload
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}

	plaintext, err := m.openPairingEnvelope(body.Envelope, token)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "pairing envelope authentication failed")
		return
	}

	var req pairFinishPlaintext
	if err := json.Unmarshal(plaintext, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid pairing finish payload")
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.PairSessionID), []byte(pending.pairSessionID)) != 1 {
		writeJSONError(w, http.StatusForbidden, "pair session mismatch")
		return
	}
	if len(req.Attestation) == 0 {
		writeJSONError(w, http.StatusBadRequest, "missing attestation")
		return
	}

	devicePub := pending.devicePub
	if req.DevicePub != "" {
		reqPub, err := decodeKey32(req.DevicePub)
		if err != nil || subtle.ConstantTimeCompare(reqPub[:], devicePub[:]) != 1 {
			writeJSONError(w, http.StatusForbidden, "device_pub mismatch")
			return
		}
	}
	deviceName := req.DeviceName
	if deviceName == "" {
		deviceName = pending.deviceName
	}

	credID, credJSON, err := m.verifier.FinishRegistration(pending.deviceID, deviceName, pending.regSession, req.Attestation)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "webauthn attestation verification failed")
		return
	}

	pairedAt := m.now().UTC()
	dev := store.PairedDevice{
		ID:             pending.deviceID,
		Name:           deviceName,
		DevicePub:      devicePub,
		CredentialID:   credID,
		CredentialJSON: credJSON,
		PairedAt:       pairedAt,
	}

	// Seal response before burning token in memory.
	encodedRespEnv, err := sealPairingResponse(devicePub, token, pairFinishRespPlaintext{
		DeviceID: dev.ID,
		PairedAt: pairedAt.Format(time.RFC3339Nano),
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to seal finish response")
		return
	}

	// Atomically verify window is still live, save device, and burn single-use token.
	m.mu.Lock()
	if m.pairing == nil || m.pairing.id != windowID || m.pairing.burned || !m.now().Before(m.pairing.expiresAt) {
		m.mu.Unlock()
		writeJSONError(w, http.StatusForbidden, "pairing window expired or consumed")
		return
	}
	m.pairing.wipe()
	if err := m.store.SaveDevice(dev); err != nil {
		m.mu.Unlock()
		writeJSONError(w, http.StatusInternalServerError, "failed to persist paired device")
		return
	}
	m.mu.Unlock()

	writeJSON(w, http.StatusOK, envelopePayload{
		Envelope: encodedRespEnv,
	})
}

func (m *Manager) openPairingEnvelope(encodedEnv string, token []byte) ([]byte, error) {
	envBytes, err := base64.RawURLEncoding.DecodeString(encodedEnv)
	if err != nil {
		return nil, err
	}
	serverKey := m.store.ServerKey()
	defer serverKey.Wipe()
	return agycrypto.OpenPairing(serverKey.Private, token, envBytes)
}

func sealPairingResponse(devicePub [agycrypto.KeySize]byte, token []byte, payload any) (string, error) {
	plain, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	env, err := agycrypto.SealPairing(devicePub, token, plain)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(env), nil
}

func (m *Manager) activePairingSnapshot() (string, []byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.pairing == nil || m.pairing.burned {
		return "", nil, false
	}
	if !m.now().Before(m.pairing.expiresAt) {
		m.pairing.wipe()
		return "", nil, false
	}
	tokenCopy := append([]byte(nil), m.pairing.token...)
	return m.pairing.id, tokenCopy, true
}

func (m *Manager) activePairingWithPendingSnapshot() (string, []byte, pendingPairRegistration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.pairing == nil || m.pairing.burned {
		return "", nil, pendingPairRegistration{}, false
	}
	if !m.now().Before(m.pairing.expiresAt) {
		m.pairing.wipe()
		return "", nil, pendingPairRegistration{}, false
	}
	if m.pairing.pendingReg == nil {
		return "", nil, pendingPairRegistration{}, false
	}
	tokenCopy := append([]byte(nil), m.pairing.token...)
	pendingCopy := *m.pairing.pendingReg
	pendingCopy.regSession = append([]byte(nil), m.pairing.pendingReg.regSession...)
	return m.pairing.id, tokenCopy, pendingCopy, true
}
