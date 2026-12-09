package agycrypto

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestPairingSealRoundTripAndWrongToken(t *testing.T) {
	serverKP, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	pairToken := make([]byte, 32)
	if _, err := rand.Read(pairToken); err != nil {
		t.Fatalf("rand.Read pairToken: %v", err)
	}
	plaintext := []byte(`{"device_name":"Pixel 9","c_static_pub":"abc"}`)

	env, err := SealPairing(serverKP.Public, pairToken, plaintext)
	if err != nil {
		t.Fatalf("SealPairing: %v", err)
	}
	if len(env) != 32+12+len(plaintext)+16 {
		t.Fatalf("unexpected envelope length: got %d want %d", len(env), 32+12+len(plaintext)+16)
	}

	got, err := OpenPairing(serverKP.Private, pairToken, env)
	if err != nil {
		t.Fatalf("OpenPairing round-trip failed: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("plaintext mismatch: got %q want %q", got, plaintext)
	}

	// Deterministic helper round-trip
	var fixedEphPriv [32]byte
	var fixedNonce [12]byte
	if _, err := rand.Read(fixedEphPriv[:]); err != nil {
		t.Fatalf("rand.Read fixedEphPriv: %v", err)
	}
	if _, err := rand.Read(fixedNonce[:]); err != nil {
		t.Fatalf("rand.Read fixedNonce: %v", err)
	}
	det1, err := SealPairingWithRandom(serverKP.Public, fixedEphPriv, fixedNonce, pairToken, plaintext)
	if err != nil {
		t.Fatalf("SealPairingWithRandom #1: %v", err)
	}
	det2, err := SealPairingWithRandom(serverKP.Public, fixedEphPriv, fixedNonce, pairToken, plaintext)
	if err != nil {
		t.Fatalf("SealPairingWithRandom #2: %v", err)
	}
	if !bytes.Equal(det1, det2) {
		t.Fatalf("SealPairingWithRandom was not deterministic")
	}
	detGot, err := OpenPairing(serverKP.Private, pairToken, det1)
	if err != nil {
		t.Fatalf("OpenPairing on deterministic envelope failed: %v", err)
	}
	if !bytes.Equal(detGot, plaintext) {
		t.Fatalf("deterministic plaintext mismatch: got %q want %q", detGot, plaintext)
	}

	// Modified pairToken must fail
	badToken := append([]byte(nil), pairToken...)
	badToken[0] ^= 0x01
	if _, err := OpenPairing(serverKP.Private, badToken, env); err == nil {
		t.Fatalf("expected OpenPairing to fail with modified pairToken")
	}

	// Empty pairToken must fail
	if _, err := SealPairing(serverKP.Public, nil, plaintext); err == nil {
		t.Fatalf("expected SealPairing to fail with empty pairToken")
	}
	if _, err := OpenPairing(serverKP.Private, nil, env); err == nil {
		t.Fatalf("expected OpenPairing to fail with empty pairToken")
	}

	// Flipped ciphertext byte must fail
	tamperedCipher := append([]byte(nil), env...)
	tamperedCipher[len(tamperedCipher)-1] ^= 0x01
	if _, err := OpenPairing(serverKP.Private, pairToken, tamperedCipher); err == nil {
		t.Fatalf("expected OpenPairing to fail with flipped ciphertext/tag byte")
	}

	// Flipped ephPub byte must fail
	tamperedEph := append([]byte(nil), env...)
	tamperedEph[0] ^= 0x01
	if _, err := OpenPairing(serverKP.Private, pairToken, tamperedEph); err == nil {
		t.Fatalf("expected OpenPairing to fail with flipped ephPub byte")
	}

	// Wrong server private key must fail
	otherServerKP, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair other: %v", err)
	}
	if _, err := OpenPairing(otherServerKP.Private, pairToken, env); err == nil {
		t.Fatalf("expected OpenPairing to fail with wrong serverPriv")
	}

	// Truncated envelope must fail
	if _, err := OpenPairing(serverKP.Private, pairToken, env[:43]); err == nil {
		t.Fatalf("expected OpenPairing to fail on truncated envelope")
	}
}

func TestThreeDHHandshakeAgreementAndTamperDetection(t *testing.T) {
	sStatic, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair sStatic: %v", err)
	}
	sEph, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair sEph: %v", err)
	}
	cStatic, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair cStatic: %v", err)
	}
	cEph, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair cEph: %v", err)
	}

	challenge := make([]byte, 32)
	if _, err := rand.Read(challenge); err != nil {
		t.Fatalf("rand.Read challenge: %v", err)
	}

	serverKeys, err := DeriveServerSession(sStatic.Private, sEph.Private, cStatic.Public, cEph.Public, challenge)
	if err != nil {
		t.Fatalf("DeriveServerSession: %v", err)
	}
	clientKeys, err := DeriveClientSession(cStatic.Private, cEph.Private, sStatic.Public, sEph.Public, challenge)
	if err != nil {
		t.Fatalf("DeriveClientSession: %v", err)
	}

	if serverKeys != clientKeys {
		t.Fatalf("session keys mismatch between server and client:\nserver=%+v\nclient=%+v", serverKeys, clientKeys)
	}
	if serverKeys.ClientToServer == serverKeys.ServerToClient ||
		serverKeys.ClientToServer == serverKeys.TagKey ||
		serverKeys.ServerToClient == serverKeys.TagKey {
		t.Fatalf("derived directional/tag keys must be domain-separated and distinct")
	}
	var zero [32]byte
	if serverKeys.ClientToServer == zero || serverKeys.ServerToClient == zero || serverKeys.TagKey == zero {
		t.Fatalf("derived keys must not be zero")
	}

	deviceID := "device-01"
	tag := ComputeHandshakeTag(serverKeys.TagKey, deviceID, cEph.Public, sEph.Public, challenge)
	if len(tag) != 32 {
		t.Fatalf("unexpected tag length: got %d want 32", len(tag))
	}
	if !VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, sEph.Public, challenge, tag) {
		t.Fatalf("VerifyHandshakeTag returned false for valid inputs")
	}

	// Mutate challenge by 1 bit
	badChallenge := append([]byte(nil), challenge...)
	badChallenge[15] ^= 0x01
	if VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, sEph.Public, badChallenge, tag) {
		t.Fatalf("VerifyHandshakeTag succeeded on mutated challenge")
	}

	// Mutate sEphPub by 1 bit
	badSEph := sEph.Public
	badSEph[31] ^= 0x01
	if VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, badSEph, challenge, tag) {
		t.Fatalf("VerifyHandshakeTag succeeded on mutated sEphPub")
	}

	// Mutate cEphPub by 1 bit
	badCEph := cEph.Public
	badCEph[0] ^= 0x01
	if VerifyHandshakeTag(clientKeys.TagKey, deviceID, badCEph, sEph.Public, challenge, tag) {
		t.Fatalf("VerifyHandshakeTag succeeded on mutated cEphPub")
	}

	// Mutate deviceID
	if VerifyHandshakeTag(clientKeys.TagKey, "device-02", cEph.Public, sEph.Public, challenge, tag) {
		t.Fatalf("VerifyHandshakeTag succeeded on mutated deviceID")
	}

	// Mutate tag
	badTag := append([]byte(nil), tag...)
	badTag[0] ^= 0x80
	if VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, sEph.Public, challenge, badTag) {
		t.Fatalf("VerifyHandshakeTag succeeded on mutated tag")
	}

	// Reject low-order / all-zero public key
	if _, err := DeriveServerSession(sStatic.Private, sEph.Private, zero, cEph.Public, challenge); err == nil {
		t.Fatalf("expected DeriveServerSession to reject all-zero public key")
	}
	if _, err := DeriveClientSession(cStatic.Private, cEph.Private, zero, sEph.Public, challenge); err == nil {
		t.Fatalf("expected DeriveClientSession to reject all-zero public key")
	}
}

func TestFrameCipherMonotonicReplayAndReorderRejection(t *testing.T) {
	var c2s, s2c [32]byte
	if _, err := rand.Read(c2s[:]); err != nil {
		t.Fatalf("rand.Read c2s: %v", err)
	}
	if _, err := rand.Read(s2c[:]); err != nil {
		t.Fatalf("rand.Read s2c: %v", err)
	}

	sid := "ws-sess-abc123"
	clientCipher := NewFrameCipher(sid, c2s, s2c, DirC2S, DirS2C)
	serverCipher := NewFrameCipher(sid, s2c, c2s, DirS2C, DirC2S)

	// seq = 0 auth finish flow
	authMsg := []byte(`{"assertion":"signed"}`)
	frame0, err := clientCipher.EncryptWithSeq(0, authMsg)
	if err != nil {
		t.Fatalf("EncryptWithSeq(0): %v", err)
	}
	if binary.BigEndian.Uint64(frame0[:8]) != 0 {
		t.Fatalf("expected seq=0 in header, got %d", binary.BigEndian.Uint64(frame0[:8]))
	}
	if _, err := serverCipher.Decrypt(frame0); err == nil {
		t.Fatalf("expected normal Decrypt to reject seq=0 frame")
	}
	gotAuth, err := serverCipher.DecryptWithSeq(0, frame0)
	if err != nil {
		t.Fatalf("DecryptWithSeq(0): %v", err)
	}
	if !bytes.Equal(gotAuth, authMsg) {
		t.Fatalf("auth plaintext mismatch: got %q want %q", gotAuth, authMsg)
	}
	if _, err := serverCipher.DecryptWithSeq(1, frame0); err == nil {
		t.Fatalf("expected DecryptWithSeq(1) to reject seq=0 frame")
	}

	// Strictly monotonic seq 1, 2, 3
	msg1 := []byte("frame-one")
	msg2 := []byte("frame-two")
	msg3 := []byte("frame-three")

	f1, err := clientCipher.Encrypt(msg1)
	if err != nil {
		t.Fatalf("Encrypt #1: %v", err)
	}
	f2, err := clientCipher.Encrypt(msg2)
	if err != nil {
		t.Fatalf("Encrypt #2: %v", err)
	}
	f3, err := clientCipher.Encrypt(msg3)
	if err != nil {
		t.Fatalf("Encrypt #3: %v", err)
	}

	if gotSeq := binary.BigEndian.Uint64(f1[:8]); gotSeq != 1 {
		t.Fatalf("f1 seq=%d want 1", gotSeq)
	}
	if gotSeq := binary.BigEndian.Uint64(f2[:8]); gotSeq != 2 {
		t.Fatalf("f2 seq=%d want 2", gotSeq)
	}
	if gotSeq := binary.BigEndian.Uint64(f3[:8]); gotSeq != 3 {
		t.Fatalf("f3 seq=%d want 3", gotSeq)
	}

	// Decrypt frame 1
	p1, err := serverCipher.Decrypt(f1)
	if err != nil {
		t.Fatalf("Decrypt f1: %v", err)
	}
	if !bytes.Equal(p1, msg1) {
		t.Fatalf("f1 payload mismatch: got %q want %q", p1, msg1)
	}

	// Replay frame 1 must fail
	if _, err := serverCipher.Decrypt(f1); err == nil {
		t.Fatalf("expected replaying frame 1 to fail")
	}

	// Out-of-order frame 3 before frame 2 must fail
	if _, err := serverCipher.Decrypt(f3); err == nil {
		t.Fatalf("expected delivering frame 3 before frame 2 to fail")
	}

	// Frame 2 followed by frame 3 must still succeed after rejected reorder
	p2, err := serverCipher.Decrypt(f2)
	if err != nil {
		t.Fatalf("Decrypt f2 after rejected f3: %v", err)
	}
	if !bytes.Equal(p2, msg2) {
		t.Fatalf("f2 payload mismatch: got %q want %q", p2, msg2)
	}
	p3, err := serverCipher.Decrypt(f3)
	if err != nil {
		t.Fatalf("Decrypt f3: %v", err)
	}
	if !bytes.Equal(p3, msg3) {
		t.Fatalf("f3 payload mismatch: got %q want %q", p3, msg3)
	}

	// Tampered ciphertext/tag must fail without advancing seq
	f4, err := clientCipher.Encrypt([]byte("frame-four"))
	if err != nil {
		t.Fatalf("Encrypt #4: %v", err)
	}
	f4Tampered := append([]byte(nil), f4...)
	f4Tampered[len(f4Tampered)-1] ^= 0x01
	if _, err := serverCipher.Decrypt(f4Tampered); err == nil {
		t.Fatalf("expected tampered frame 4 to fail")
	}
	p4, err := serverCipher.Decrypt(f4)
	if err != nil {
		t.Fatalf("valid frame 4 after tampered rejection failed: %v", err)
	}
	if string(p4) != "frame-four" {
		t.Fatalf("f4 payload mismatch: got %q", p4)
	}

	// Wrong SID (AAD mismatch) must fail; valid server still accepts f5
	wrongSidServer := NewFrameCipher("ws-sess-WRONG", s2c, c2s, DirS2C, DirC2S)
	f5, err := clientCipher.Encrypt([]byte("frame-five"))
	if err != nil {
		t.Fatalf("Encrypt #5: %v", err)
	}
	if _, err := wrongSidServer.Decrypt(f5); err == nil {
		t.Fatalf("expected wrong sid AAD to fail decryption")
	}
	p5, err := serverCipher.Decrypt(f5)
	if err != nil || string(p5) != "frame-five" {
		t.Fatalf("serverCipher Decrypt f5 failed: pt=%q err=%v", p5, err)
	}

	// Short frame must fail
	if _, err := serverCipher.Decrypt(make([]byte, 23)); err == nil {
		t.Fatalf("expected short frame (<24 bytes) to fail")
	}

	// Reverse direction Server -> Client works with seq=1
	s2cFrame, err := serverCipher.Encrypt([]byte("hello-client"))
	if err != nil {
		t.Fatalf("server Encrypt: %v", err)
	}
	gotS2C, err := clientCipher.Decrypt(s2cFrame)
	if err != nil {
		t.Fatalf("client Decrypt: %v", err)
	}
	if string(gotS2C) != "hello-client" {
		t.Fatalf("s2c payload mismatch: got %q", gotS2C)
	}

	// Concurrent bidirectional safety under -race
	const count = 100
	var wg sync.WaitGroup
	wg.Add(2)
	c2sCh := make(chan []byte, count)
	s2cCh := make(chan []byte, count)

	go func() {
		defer wg.Done()
		for i := 0; i < count; i++ {
			f, err := clientCipher.Encrypt([]byte("ping"))
			if err != nil {
				t.Errorf("concurrent client Encrypt: %v", err)
				return
			}
			c2sCh <- f
		}
		close(c2sCh)
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < count; i++ {
			f, err := serverCipher.Encrypt([]byte("pong"))
			if err != nil {
				t.Errorf("concurrent server Encrypt: %v", err)
				return
			}
			s2cCh <- f
		}
		close(s2cCh)
	}()

	wg.Add(2)
	go func() {
		defer wg.Done()
		for f := range c2sCh {
			pt, err := serverCipher.Decrypt(f)
			if err != nil || string(pt) != "ping" {
				t.Errorf("concurrent server Decrypt: pt=%q err=%v", pt, err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for f := range s2cCh {
			pt, err := clientCipher.Decrypt(f)
			if err != nil || string(pt) != "pong" {
				t.Errorf("concurrent client Decrypt: pt=%q err=%v", pt, err)
				return
			}
		}
	}()
	wg.Wait()

	// Wipe disables future encryption/decryption
	clientCipher.Wipe()
	if _, err := clientCipher.Encrypt([]byte("after-wipe")); err == nil {
		t.Fatalf("expected Encrypt after Wipe to fail")
	}
	if _, err := clientCipher.Decrypt(s2cFrame); err == nil {
		t.Fatalf("expected Decrypt after Wipe to fail")
	}

	// Parallel Encrypt stress test: 8 goroutines produce unique contiguous seq 1..N
	parClient := NewFrameCipher("ws-par", c2s, s2c, DirC2S, DirS2C)
	parServer := NewFrameCipher("ws-par", s2c, c2s, DirS2C, DirC2S)
	const workers = 8
	const perWorker = 25
	const total = workers * perWorker
	framesBySeq := make([][]byte, total+1)
	var mu sync.Mutex
	var parWG sync.WaitGroup
	parWG.Add(workers)
	for w := 0; w < workers; w++ {
		go func(id int) {
			defer parWG.Done()
			for i := 0; i < perWorker; i++ {
				f, err := parClient.Encrypt([]byte("msg"))
				if err != nil {
					t.Errorf("parallel Encrypt: %v", err)
					return
				}
				seq := binary.BigEndian.Uint64(f[:8])
				if seq == 0 || seq > total {
					t.Errorf("unexpected seq %d out of 1..%d", seq, total)
					return
				}
				mu.Lock()
				if framesBySeq[seq] != nil {
					t.Errorf("duplicate seq %d", seq)
				}
				framesBySeq[seq] = f
				mu.Unlock()
			}
		}(w)
	}
	parWG.Wait()
	for s := 1; s <= total; s++ {
		pt, err := parServer.Decrypt(framesBySeq[s])
		if err != nil || string(pt) != "msg" {
			t.Fatalf("decrypt seq %d failed: pt=%q err=%v", s, pt, err)
		}
	}
}

func decodeHex32(t *testing.T, name, s string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("decode %s hex: %v", name, err)
	}
	if len(b) != 32 {
		t.Fatalf("%s length=%d want 32", name, len(b))
	}
	var out [32]byte
	copy(out[:], b)
	return out
}

func decodeHexBytes(t *testing.T, name, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("decode %s hex: %v", name, err)
	}
	return b
}

func TestVerifyProtocolVectors(t *testing.T) {
	vecPath := filepath.Join("..", "..", "..", "protocol", "vectors.json")
	raw, err := os.ReadFile(vecPath)
	if err != nil {
		t.Fatalf("read %s: %v", vecPath, err)
	}

	var vec struct {
		Version int `json:"version"`
		Keys    struct {
			ServerStaticPriv string `json:"server_static_priv"`
			ServerStaticPub  string `json:"server_static_pub"`
			ServerEphPriv    string `json:"server_eph_priv"`
			ServerEphPub     string `json:"server_eph_pub"`
			ClientStaticPriv string `json:"client_static_priv"`
			ClientStaticPub  string `json:"client_static_pub"`
			ClientEphPriv    string `json:"client_eph_priv"`
			ClientEphPub     string `json:"client_eph_pub"`
		} `json:"keys"`
		Pairing struct {
			PairToken     string `json:"pair_token"`
			PairEphPriv   string `json:"pair_eph_priv"`
			PairEphPub    string `json:"pair_eph_pub"`
			PairNonce     string `json:"pair_nonce"`
			PlaintextUTF8 string `json:"plaintext_utf8"`
			Envelope      string `json:"envelope"`
		} `json:"pairing"`
		Handshake struct {
			DeviceID     string `json:"device_id"`
			Challenge    string `json:"challenge"`
			KC2S         string `json:"k_c2s"`
			KS2C         string `json:"k_s2c"`
			KTag         string `json:"k_tag"`
			HandshakeTag string `json:"handshake_tag"`
		} `json:"handshake"`
		Frames struct {
			SID              string `json:"sid"`
			C2SSeq0Plaintext string `json:"c2s_seq0_plaintext_utf8"`
			C2SSeq0Frame     string `json:"c2s_seq0_frame"`
			C2SSeq1Plaintext string `json:"c2s_seq1_plaintext_utf8"`
			C2SSeq1Frame     string `json:"c2s_seq1_frame"`
			S2CSeq1Plaintext string `json:"s2c_seq1_plaintext_utf8"`
			S2CSeq1Frame     string `json:"s2c_seq1_frame"`
		} `json:"frames"`
		Subkey struct {
			RootKey    string `json:"root_key"`
			Info       string `json:"info"`
			DerivedKey string `json:"derived_key"`
		} `json:"subkey"`
	}
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatalf("unmarshal vectors.json: %v", err)
	}
	if vec.Version != 1 {
		t.Fatalf("unexpected vector version: %d", vec.Version)
	}

	sStaticPriv := decodeHex32(t, "server_static_priv", vec.Keys.ServerStaticPriv)
	sStaticPub := decodeHex32(t, "server_static_pub", vec.Keys.ServerStaticPub)
	sEphPriv := decodeHex32(t, "server_eph_priv", vec.Keys.ServerEphPriv)
	sEphPub := decodeHex32(t, "server_eph_pub", vec.Keys.ServerEphPub)
	cStaticPriv := decodeHex32(t, "client_static_priv", vec.Keys.ClientStaticPriv)
	cStaticPub := decodeHex32(t, "client_static_pub", vec.Keys.ClientStaticPub)
	cEphPriv := decodeHex32(t, "client_eph_priv", vec.Keys.ClientEphPriv)
	cEphPub := decodeHex32(t, "client_eph_pub", vec.Keys.ClientEphPub)

	for _, tc := range []struct {
		name string
		priv [32]byte
		pub  [32]byte
	}{
		{"server_static", sStaticPriv, sStaticPub},
		{"server_eph", sEphPriv, sEphPub},
		{"client_static", cStaticPriv, cStaticPub},
		{"client_eph", cEphPriv, cEphPub},
	} {
		kp, err := KeyPairFromPrivate(tc.priv)
		if err != nil {
			t.Fatalf("KeyPairFromPrivate(%s): %v", tc.name, err)
		}
		if kp.Public != tc.pub {
			t.Fatalf("%s pub mismatch: got %x want %x", tc.name, kp.Public, tc.pub)
		}
	}

	// Verify deterministic pairing envelope
	pairToken := decodeHexBytes(t, "pair_token", vec.Pairing.PairToken)
	pairEphPriv := decodeHex32(t, "pair_eph_priv", vec.Pairing.PairEphPriv)
	pairEphPub := decodeHex32(t, "pair_eph_pub", vec.Pairing.PairEphPub)
	pairEphKP, err := KeyPairFromPrivate(pairEphPriv)
	if err != nil || pairEphKP.Public != pairEphPub {
		t.Fatalf("pair_eph mismatch: err=%v", err)
	}
	pairNonceSlice := decodeHexBytes(t, "pair_nonce", vec.Pairing.PairNonce)
	if len(pairNonceSlice) != PairingNonceSize {
		t.Fatalf("pair_nonce length=%d want %d", len(pairNonceSlice), PairingNonceSize)
	}
	var pairNonce [PairingNonceSize]byte
	copy(pairNonce[:], pairNonceSlice)

	gotEnv, err := SealPairingWithRandom(sStaticPub, pairEphPriv, pairNonce, pairToken, []byte(vec.Pairing.PlaintextUTF8))
	if err != nil {
		t.Fatalf("SealPairingWithRandom: %v", err)
	}
	wantEnv := decodeHexBytes(t, "pairing.envelope", vec.Pairing.Envelope)
	if !bytes.Equal(gotEnv, wantEnv) {
		t.Fatalf("pairing envelope mismatch:\ngot  %x\nwant %x", gotEnv, wantEnv)
	}
	openedPair, err := OpenPairing(sStaticPriv, pairToken, wantEnv)
	if err != nil || string(openedPair) != vec.Pairing.PlaintextUTF8 {
		t.Fatalf("OpenPairing vector failed: pt=%q err=%v", openedPair, err)
	}

	// Verify 3-DH key agreement and handshake_tag
	challenge := decodeHexBytes(t, "challenge", vec.Handshake.Challenge)
	srvKeys, err := DeriveServerSession(sStaticPriv, sEphPriv, cStaticPub, cEphPub, challenge)
	if err != nil {
		t.Fatalf("DeriveServerSession: %v", err)
	}
	cliKeys, err := DeriveClientSession(cStaticPriv, cEphPriv, sStaticPub, sEphPub, challenge)
	if err != nil {
		t.Fatalf("DeriveClientSession: %v", err)
	}
	if srvKeys != cliKeys {
		t.Fatalf("server and client session keys differ")
	}

	wantKC2S := decodeHex32(t, "k_c2s", vec.Handshake.KC2S)
	wantKS2C := decodeHex32(t, "k_s2c", vec.Handshake.KS2C)
	wantKTag := decodeHex32(t, "k_tag", vec.Handshake.KTag)
	if srvKeys.ClientToServer != wantKC2S {
		t.Fatalf("k_c2s mismatch: got %x want %x", srvKeys.ClientToServer, wantKC2S)
	}
	if srvKeys.ServerToClient != wantKS2C {
		t.Fatalf("k_s2c mismatch: got %x want %x", srvKeys.ServerToClient, wantKS2C)
	}
	if srvKeys.TagKey != wantKTag {
		t.Fatalf("k_tag mismatch: got %x want %x", srvKeys.TagKey, wantKTag)
	}

	gotTag := ComputeHandshakeTag(srvKeys.TagKey, vec.Handshake.DeviceID, cEphPub, sEphPub, challenge)
	wantTag := decodeHexBytes(t, "handshake_tag", vec.Handshake.HandshakeTag)
	if !bytes.Equal(gotTag, wantTag) {
		t.Fatalf("handshake_tag mismatch: got %x want %x", gotTag, wantTag)
	}
	if !VerifyHandshakeTag(cliKeys.TagKey, vec.Handshake.DeviceID, cEphPub, sEphPub, challenge, wantTag) {
		t.Fatalf("VerifyHandshakeTag failed on valid vector")
	}
	badVecChallenge := append([]byte(nil), challenge...)
	badVecChallenge[0] ^= 0x01
	if VerifyHandshakeTag(cliKeys.TagKey, vec.Handshake.DeviceID, cEphPub, sEphPub, badVecChallenge, wantTag) {
		t.Fatalf("VerifyHandshakeTag succeeded on tampered vector challenge")
	}
	badVecSEph := sEphPub
	badVecSEph[0] ^= 0x01
	if VerifyHandshakeTag(cliKeys.TagKey, vec.Handshake.DeviceID, cEphPub, badVecSEph, challenge, wantTag) {
		t.Fatalf("VerifyHandshakeTag succeeded on tampered vector sEphPub")
	}

	// Verify FrameCipher seq=0 and seq=1 frames in both directions
	clientCipher := NewFrameCipher(vec.Frames.SID, cliKeys.ClientToServer, cliKeys.ServerToClient, DirC2S, DirS2C)
	serverCipher := NewFrameCipher(vec.Frames.SID, srvKeys.ServerToClient, srvKeys.ClientToServer, DirS2C, DirC2S)

	gotC2S0, err := clientCipher.EncryptWithSeq(0, []byte(vec.Frames.C2SSeq0Plaintext))
	if err != nil {
		t.Fatalf("EncryptWithSeq(0): %v", err)
	}
	wantC2S0 := decodeHexBytes(t, "c2s_seq0_frame", vec.Frames.C2SSeq0Frame)
	if !bytes.Equal(gotC2S0, wantC2S0) {
		t.Fatalf("c2s_seq0_frame mismatch:\ngot  %x\nwant %x", gotC2S0, wantC2S0)
	}
	dec0, err := serverCipher.DecryptWithSeq(0, wantC2S0)
	if err != nil || string(dec0) != vec.Frames.C2SSeq0Plaintext {
		t.Fatalf("DecryptWithSeq(0) vector failed: pt=%q err=%v", dec0, err)
	}

	gotC2S1, err := clientCipher.Encrypt([]byte(vec.Frames.C2SSeq1Plaintext))
	if err != nil {
		t.Fatalf("client Encrypt seq=1: %v", err)
	}
	wantC2S1 := decodeHexBytes(t, "c2s_seq1_frame", vec.Frames.C2SSeq1Frame)
	if !bytes.Equal(gotC2S1, wantC2S1) {
		t.Fatalf("c2s_seq1_frame mismatch:\ngot  %x\nwant %x", gotC2S1, wantC2S1)
	}
	decC2S1, err := serverCipher.Decrypt(wantC2S1)
	if err != nil || string(decC2S1) != vec.Frames.C2SSeq1Plaintext {
		t.Fatalf("server Decrypt seq=1 vector failed: pt=%q err=%v", decC2S1, err)
	}

	gotS2C1, err := serverCipher.Encrypt([]byte(vec.Frames.S2CSeq1Plaintext))
	if err != nil {
		t.Fatalf("server Encrypt seq=1: %v", err)
	}
	wantS2C1 := decodeHexBytes(t, "s2c_seq1_frame", vec.Frames.S2CSeq1Frame)
	if !bytes.Equal(gotS2C1, wantS2C1) {
		t.Fatalf("s2c_seq1_frame mismatch:\ngot  %x\nwant %x", gotS2C1, wantS2C1)
	}
	decS2C1, err := clientCipher.Decrypt(wantS2C1)
	if err != nil || string(decS2C1) != vec.Frames.S2CSeq1Plaintext {
		t.Fatalf("client Decrypt seq=1 vector failed: pt=%q err=%v", decS2C1, err)
	}

	subRoot := decodeHex32(t, "subkey.root_key", vec.Subkey.RootKey)
	gotSubkey, err := DeriveSubkey(subRoot, vec.Subkey.Info)
	if err != nil {
		t.Fatalf("DeriveSubkey vector: %v", err)
	}
	wantSubkey := decodeHex32(t, "subkey.derived_key", vec.Subkey.DerivedKey)
	if gotSubkey != wantSubkey {
		t.Fatalf("subkey mismatch: got %x want %x", gotSubkey, wantSubkey)
	}
}

func TestDeriveSubkeyDomainSeparation(t *testing.T) {
	var root [32]byte
	for i := range root {
		root[i] = byte(i + 1)
	}

	if _, err := DeriveSubkey(root, ""); err == nil {
		t.Fatalf("expected error on empty DeriveSubkey info")
	}

	kLogout, err := DeriveSubkey(root, "agyremote-v1-logout:sid-1")
	if err != nil {
		t.Fatalf("DeriveSubkey logout: %v", err)
	}
	kResume, err := DeriveSubkey(root, "agyremote-v1-resume-c2s:sid-1")
	if err != nil {
		t.Fatalf("DeriveSubkey resume: %v", err)
	}
	kWS, err := DeriveSubkey(root, "agyremote-v1-ws-c2s:sid-2")
	if err != nil {
		t.Fatalf("DeriveSubkey ws: %v", err)
	}

	if kLogout == root || kResume == root || kWS == root {
		t.Fatalf("derived subkeys must differ from root key")
	}
	if kLogout == kResume || kLogout == kWS || kResume == kWS {
		t.Fatalf("domain-separated subkeys must all be distinct")
	}
}
