package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	agycrypto "agyremote/daemon/internal/crypto"
	"agyremote/daemon/internal/store"
)

const (
	defaultRPID           = "rc.example.com"
	defaultRPName         = "AgyRemote"
	defaultSessionHardTTL = 12 * time.Hour
	defaultPairTTL        = 5 * time.Minute
	pendingHandshakeTTL   = 2 * time.Minute
	maxPendingHandshakes  = 128
	maxAuthBodyBytes      = 1 << 20
)

// Config configures Relying Party metadata and pairing/session lifetimes.
type Config struct {
	RPID           string
	RPName         string
	RPOrigins      []string
	SessionHardTTL time.Duration
	PairTTL        time.Duration
}

func (c Config) withDefaults() Config {
	if c.RPID == "" {
		c.RPID = defaultRPID
	}
	if c.RPName == "" {
		c.RPName = defaultRPName
	}
	if len(c.RPOrigins) == 0 {
		c.RPOrigins = []string{"https://" + c.RPID}
	}
	if c.SessionHardTTL <= 0 {
		c.SessionHardTTL = defaultSessionHardTTL
	}
	if c.PairTTL <= 0 {
		c.PairTTL = defaultPairTTL
	}
	return c
}

// ActiveSession represents an authenticated E2EE session bound to a paired device.
type ActiveSession struct {
	SID         string
	DeviceID    string
	ResumeToken string
	ResumeCount uint64
	ExpiresAt   time.Time
	Cipher      *agycrypto.FrameCipher

	c2sKey        [agycrypto.KeySize]byte
	s2cKey        [agycrypto.KeySize]byte
	lastResumeSeq uint64
}

func (s *ActiveSession) wipe() {
	if s.Cipher != nil {
		s.Cipher.Wipe()
	}
	clear(s.c2sKey[:])
	clear(s.s2cKey[:])
}

type pendingHandshake struct {
	id              string
	deviceID        string
	keys            agycrypto.SessionKeys
	webAuthnSession []byte
	createdAt       time.Time
	expiresAt       time.Time
}

// Manager coordinates pairing windows, 3-DH WebAuthn login, session resume, and logout.
type Manager struct {
	cfg      Config
	store    *store.Store
	verifier WebAuthnVerifier
	now      func() time.Time

	mu          sync.Mutex
	pairing     *pairingWindow
	pending     map[string]*pendingHandshake
	sessions    map[string]*ActiveSession
	deviceMusMu sync.Mutex
	deviceMus   map[string]*sync.Mutex
}

// NewManager creates an auth Manager. When verifier is nil, a production
// go-webauthn verifier is constructed from cfg.
func NewManager(cfg Config, st *store.Store, verifier WebAuthnVerifier) (*Manager, error) {
	if st == nil {
		return nil, errors.New("auth: store must not be nil")
	}
	cfg = cfg.withDefaults()
	if verifier == nil {
		var err error
		verifier, err = NewWebAuthnVerifier(cfg)
		if err != nil {
			return nil, err
		}
	}
	return &Manager{
		cfg:       cfg,
		store:     st,
		verifier:  verifier,
		now:       time.Now,
		pending:   make(map[string]*pendingHandshake),
		sessions:  make(map[string]*ActiveSession),
		deviceMus: make(map[string]*sync.Mutex),
	}, nil
}

func (m *Manager) deviceLock(deviceID string) *sync.Mutex {
	m.deviceMusMu.Lock()
	defer m.deviceMusMu.Unlock()
	mu, ok := m.deviceMus[deviceID]
	if !ok {
		mu = &sync.Mutex{}
		m.deviceMus[deviceID] = mu
	}
	return mu
}

type authBeginReq struct {
	DeviceID string `json:"device_id"`
	CEph     string `json:"c_eph"`
}

type authBeginResp struct {
	HandshakeID     string          `json:"handshake_id"`
	SEph            string          `json:"s_eph"`
	WebAuthnOptions json.RawMessage `json:"webauthn_options"`
	HandshakeTag    string          `json:"handshake_tag"`
}

type authFinishReq struct {
	HandshakeID string `json:"handshake_id"`
	Frame       string `json:"frame"`
}

type frameResp struct {
	Frame string `json:"frame"`
}

type authFinishPlaintext struct {
	SID         string `json:"sid"`
	ResumeToken string `json:"resume_token"`
	ExpiresAt   string `json:"expires_at"`
}

type authResumeReq struct {
	OldSID    string `json:"old_sid"`
	ResumeSeq uint64 `json:"resume_seq"`
	Proof     string `json:"proof"`
}

type resumeTokenPayload struct {
	ResumeToken string `json:"resume_token"`
}

type authResumePlaintext struct {
	SID       string `json:"sid"`
	ExpiresAt string `json:"expires_at"`
}

type authLogoutReq struct {
	SID   string `json:"sid"`
	Frame string `json:"frame"`
}

// HandleAuthBegin runs the server half of the 3-DH X25519 handshake, derives
// session keys + MITM handshake_tag, and returns WebAuthn assertion options.
func (m *Manager) HandleAuthBegin(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}

	var req authBeginReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.DeviceID == "" {
		writeJSONError(w, http.StatusBadRequest, "missing device_id")
		return
	}
	cEphPub, err := decodeKey32(req.CEph)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid c_eph")
		return
	}

	dev, ok := m.store.GetDevice(req.DeviceID)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unknown device")
		return
	}

	sEph, err := agycrypto.GenerateKeyPair()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to generate ephemeral key")
		return
	}
	defer sEph.Wipe()

	optsJSON, challenge, waSess, err := m.verifier.BeginLogin(dev)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to prepare webauthn options")
		return
	}

	serverKey := m.store.ServerKey()
	defer serverKey.Wipe()

	keys, err := agycrypto.DeriveServerSession(serverKey.Private, sEph.Private, dev.DevicePub, cEphPub, challenge)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "handshake key derivation failed")
		return
	}

	tag := agycrypto.ComputeHandshakeTag(keys.TagKey, dev.ID, cEphPub, sEph.Public, challenge)
	clear(keys.TagKey[:])

	handshakeID, err := randomToken(16)
	if err != nil {
		keys.Wipe()
		writeJSONError(w, http.StatusInternalServerError, "failed to allocate handshake id")
		return
	}

	now := m.now()
	ph := &pendingHandshake{
		id:              handshakeID,
		deviceID:        dev.ID,
		keys:            keys,
		webAuthnSession: waSess,
		createdAt:       now,
		expiresAt:       now.Add(pendingHandshakeTTL),
	}

	m.mu.Lock()
	m.prunePendingLocked(now)
	if len(m.pending) >= maxPendingHandshakes {
		m.evictOldestPendingLocked()
	}
	m.pending[handshakeID] = ph
	m.mu.Unlock()

	writeJSON(w, http.StatusOK, authBeginResp{
		HandshakeID:     handshakeID,
		SEph:            base64.RawURLEncoding.EncodeToString(sEph.Public[:]),
		WebAuthnOptions: optsJSON,
		HandshakeTag:    base64.RawURLEncoding.EncodeToString(tag),
	})
}

// HandleAuthFinish decrypts the seq=0 E2EE WebAuthn assertion, verifies it,
// creates a 12-hour ActiveSession, and returns an encrypted seq=0 session payload.
func (m *Manager) HandleAuthFinish(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}

	var req authFinishReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.HandshakeID == "" || req.Frame == "" {
		writeJSONError(w, http.StatusBadRequest, "missing handshake_id or frame")
		return
	}
	frameBytes, err := base64.RawURLEncoding.DecodeString(req.Frame)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid encrypted frame")
		return
	}

	m.mu.Lock()
	ph, ok := m.pending[req.HandshakeID]
	if ok {
		delete(m.pending, req.HandshakeID)
	}
	m.mu.Unlock()

	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unknown or expired handshake")
		return
	}
	defer ph.keys.Wipe()
	defer clear(ph.webAuthnSession)

	now := m.now()
	if !now.Before(ph.expiresAt) {
		writeJSONError(w, http.StatusUnauthorized, "handshake expired")
		return
	}

	hsCipher := agycrypto.NewFrameCipher(req.HandshakeID, ph.keys.ServerToClient, ph.keys.ClientToServer, agycrypto.DirS2C, agycrypto.DirC2S)
	defer hsCipher.Wipe()

	assertionJSON, err := hsCipher.DecryptWithSeq(0, frameBytes)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "frame decryption failed")
		return
	}

	devMu := m.deviceLock(ph.deviceID)
	devMu.Lock()
	defer devMu.Unlock()

	dev, ok := m.store.GetDevice(ph.deviceID)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "device revoked")
		return
	}

	updatedCredJSON, err := m.verifier.FinishLogin(dev, ph.webAuthnSession, assertionJSON)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "webauthn verification failed")
		return
	}
	if len(updatedCredJSON) > 0 {
		if err := m.store.UpdateDeviceCredential(dev.ID, updatedCredJSON); err != nil {
			if errors.Is(err, store.ErrDeviceNotFound) {
				writeJSONError(w, http.StatusUnauthorized, "device revoked")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "failed to update credential")
			return
		}
	}

	sid, err := randomToken(24)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to allocate session id")
		return
	}
	resumeToken, err := randomToken(32)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to allocate resume token")
		return
	}

	expiresAt := now.Add(m.cfg.SessionHardTTL).UTC()
	sess := &ActiveSession{
		SID:         sid,
		DeviceID:    dev.ID,
		ResumeToken: resumeToken,
		ExpiresAt:   expiresAt,
		Cipher:      agycrypto.NewFrameCipher(sid, ph.keys.ServerToClient, ph.keys.ClientToServer, agycrypto.DirS2C, agycrypto.DirC2S),
		c2sKey:      ph.keys.ClientToServer,
		s2cKey:      ph.keys.ServerToClient,
	}

	respPlain, err := json.Marshal(authFinishPlaintext{
		SID:         sid,
		ResumeToken: resumeToken,
		ExpiresAt:   expiresAt.Format(time.RFC3339Nano),
	})
	if err != nil {
		sess.wipe()
		writeJSONError(w, http.StatusInternalServerError, "failed to encode session payload")
		return
	}
	respFrame, err := hsCipher.EncryptWithSeq(0, respPlain)
	if err != nil {
		sess.wipe()
		writeJSONError(w, http.StatusInternalServerError, "failed to encrypt session payload")
		return
	}

	m.mu.Lock()
	if _, stillPaired := m.store.GetDevice(dev.ID); !stillPaired {
		m.mu.Unlock()
		sess.wipe()
		writeJSONError(w, http.StatusUnauthorized, "device revoked")
		return
	}
	m.pruneSessionsLocked(now)
	m.sessions[sid] = sess
	m.mu.Unlock()

	writeJSON(w, http.StatusOK, frameResp{
		Frame: base64.RawURLEncoding.EncodeToString(respFrame),
	})
}

// HandleAuthResume validates an encrypted resume proof before the 12-hour hard
// TTL, rotates to a fresh sid with a fresh WebSocket FrameCipher (seq starting at 1),
// and preserves the session keys without leaking across TCP drops.
func (m *Manager) HandleAuthResume(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}

	var req authResumeReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.OldSID == "" || req.ResumeSeq == 0 || req.Proof == "" {
		writeJSONError(w, http.StatusUnauthorized, "invalid resume request")
		return
	}
	proofBytes, err := base64.RawURLEncoding.DecodeString(req.Proof)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid resume proof encoding")
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sess, ok := m.sessions[req.OldSID]
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unknown session")
		return
	}
	now := m.now()
	if !now.Before(sess.ExpiresAt) {
		delete(m.sessions, req.OldSID)
		sess.wipe()
		writeJSONError(w, http.StatusUnauthorized, "session hard ttl expired")
		return
	}
	if _, devOK := m.store.GetDevice(sess.DeviceID); !devOK {
		delete(m.sessions, req.OldSID)
		sess.wipe()
		writeJSONError(w, http.StatusUnauthorized, "device revoked")
		return
	}
	if req.ResumeSeq <= sess.lastResumeSeq {
		writeJSONError(w, http.StatusUnauthorized, "replayed or out-of-order resume_seq")
		return
	}

	resumeC2S, err := agycrypto.DeriveSubkey(sess.c2sKey, "agyremote-v1-resume-c2s:"+req.OldSID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to derive resume key")
		return
	}
	defer clear(resumeC2S[:])
	resumeS2C, err := agycrypto.DeriveSubkey(sess.s2cKey, "agyremote-v1-resume-s2c:"+req.OldSID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to derive resume key")
		return
	}
	defer clear(resumeS2C[:])

	resumeCipher := agycrypto.NewFrameCipher("resume:"+req.OldSID, resumeS2C, resumeC2S, agycrypto.DirS2C, agycrypto.DirC2S)
	defer resumeCipher.Wipe()

	proofPlain, err := resumeCipher.DecryptWithSeq(req.ResumeSeq, proofBytes)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "resume proof decryption failed")
		return
	}

	var tokenBody resumeTokenPayload
	if err := json.Unmarshal(proofPlain, &tokenBody); err != nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid resume proof payload")
		return
	}
	if !equalConstantTime(tokenBody.ResumeToken, sess.ResumeToken) {
		writeJSONError(w, http.StatusUnauthorized, "resume token mismatch")
		return
	}

	newSID, err := randomToken(24)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to rotate session id")
		return
	}

	wsC2S, err := agycrypto.DeriveSubkey(sess.c2sKey, "agyremote-v1-ws-c2s:"+newSID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to derive rotated ws key")
		return
	}
	defer clear(wsC2S[:])
	wsS2C, err := agycrypto.DeriveSubkey(sess.s2cKey, "agyremote-v1-ws-s2c:"+newSID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to derive rotated ws key")
		return
	}
	defer clear(wsS2C[:])

	respPlain, err := json.Marshal(authResumePlaintext{
		SID:       newSID,
		ExpiresAt: sess.ExpiresAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encode resume response")
		return
	}
	respFrame, err := resumeCipher.EncryptWithSeq(req.ResumeSeq, respPlain)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encrypt resume response")
		return
	}

	newSess := &ActiveSession{
		SID:           newSID,
		DeviceID:      sess.DeviceID,
		ResumeToken:   sess.ResumeToken,
		ResumeCount:   sess.ResumeCount + 1,
		ExpiresAt:     sess.ExpiresAt,
		Cipher:        agycrypto.NewFrameCipher(newSID, wsS2C, wsC2S, agycrypto.DirS2C, agycrypto.DirC2S),
		c2sKey:        sess.c2sKey,
		s2cKey:        sess.s2cKey,
		lastResumeSeq: req.ResumeSeq,
	}

	delete(m.sessions, req.OldSID)
	sess.wipe()
	m.sessions[newSID] = newSess

	writeJSON(w, http.StatusOK, frameResp{
		Frame: base64.RawURLEncoding.EncodeToString(respFrame),
	})
}

// HandleAuthLogout verifies an authenticated logout frame bound to "logout:"+sid
// (seq=0) using a domain-separated logout subkey, immediately revokes sid, and
// zeroes all session keys in RAM.
func (m *Manager) HandleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}

	var req authLogoutReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.SID == "" || req.Frame == "" {
		writeJSONError(w, http.StatusUnauthorized, "missing sid or frame")
		return
	}
	frameBytes, err := base64.RawURLEncoding.DecodeString(req.Frame)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid logout frame")
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sess, ok := m.sessions[req.SID]
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unknown session")
		return
	}

	logoutKey, err := agycrypto.DeriveSubkey(sess.c2sKey, "agyremote-v1-logout:"+req.SID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to derive logout key")
		return
	}
	defer clear(logoutKey[:])

	logoutCipher := agycrypto.NewFrameCipher("logout:"+req.SID, [agycrypto.KeySize]byte{}, logoutKey, agycrypto.DirS2C, agycrypto.DirC2S)
	defer logoutCipher.Wipe()

	pt, err := logoutCipher.DecryptWithSeq(0, frameBytes)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "logout authentication failed")
		return
	}
	var tokenBody resumeTokenPayload
	if err := json.Unmarshal(pt, &tokenBody); err != nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid logout payload")
		return
	}
	if !equalConstantTime(tokenBody.ResumeToken, sess.ResumeToken) {
		writeJSONError(w, http.StatusUnauthorized, "resume token mismatch")
		return
	}

	delete(m.sessions, req.SID)
	sess.wipe()

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ValidateSession returns the active session if sid exists, has not passed its
// 12-hour hard TTL, and belongs to a device that is still paired.
func (m *Manager) ValidateSession(sid string) (*ActiveSession, bool) {
	if sid == "" {
		return nil, false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sess, ok := m.sessions[sid]
	if !ok {
		return nil, false
	}
	if !m.now().Before(sess.ExpiresAt) {
		delete(m.sessions, sid)
		sess.wipe()
		return nil, false
	}
	if _, devOK := m.store.GetDevice(sess.DeviceID); !devOK {
		delete(m.sessions, sid)
		sess.wipe()
		return nil, false
	}
	return sess, true
}

// RevokeDeviceSessions terminates and wipes all active sessions for deviceID.
func (m *Manager) RevokeDeviceSessions(deviceID string) {
	devMu := m.deviceLock(deviceID)
	devMu.Lock()
	defer devMu.Unlock()

	m.mu.Lock()
	defer m.mu.Unlock()

	for sid, sess := range m.sessions {
		if sess.DeviceID == deviceID {
			delete(m.sessions, sid)
			sess.wipe()
		}
	}
}

func (m *Manager) prunePendingLocked(now time.Time) {
	for id, ph := range m.pending {
		if !now.Before(ph.expiresAt) {
			ph.keys.Wipe()
			clear(ph.webAuthnSession)
			delete(m.pending, id)
		}
	}
}

func (m *Manager) evictOldestPendingLocked() {
	var oldestID string
	var oldestTime time.Time
	for id, ph := range m.pending {
		if oldestID == "" || ph.createdAt.Before(oldestTime) {
			oldestID = id
			oldestTime = ph.createdAt
		}
	}
	if oldestID != "" {
		if ph := m.pending[oldestID]; ph != nil {
			ph.keys.Wipe()
			clear(ph.webAuthnSession)
		}
		delete(m.pending, oldestID)
	}
}

func (m *Manager) pruneSessionsLocked(now time.Time) {
	for sid, sess := range m.sessions {
		if !now.Before(sess.ExpiresAt) {
			delete(m.sessions, sid)
			sess.wipe()
		}
	}
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil
}

func randomToken(byteLen int) (string, error) {
	b, err := randomBytes(byteLen)
	if err != nil {
		return "", err
	}
	defer clear(b)
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func decodeKey32(encoded string) ([agycrypto.KeySize]byte, error) {
	var out [agycrypto.KeySize]byte
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) != agycrypto.KeySize {
		return out, errors.New("invalid 32-byte base64url key")
	}
	copy(out[:], raw)
	return out, nil
}

func equalConstantTime(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func requirePost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return false
	}
	return true
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthBodyBytes)
	dec := json.NewDecoder(r.Body)
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
