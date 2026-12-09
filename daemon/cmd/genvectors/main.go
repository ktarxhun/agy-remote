// Command genvectors generates deterministic cross-platform E2EE test vectors
// into protocol/vectors.json for Go and Kotlin interoperability tests.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	agycrypto "agyremote/daemon/internal/crypto"
)

type protocolVectors struct {
	Version   int             `json:"version"`
	Keys      vectorKeys      `json:"keys"`
	Pairing   vectorPairing   `json:"pairing"`
	Handshake vectorHandshake `json:"handshake"`
	Frames    vectorFrames    `json:"frames"`
	Subkey    vectorSubkey    `json:"subkey"`
}

type vectorSubkey struct {
	RootKey    string `json:"root_key"`
	Info       string `json:"info"`
	DerivedKey string `json:"derived_key"`
}

type vectorKeys struct {
	ServerStaticPriv string `json:"server_static_priv"`
	ServerStaticPub  string `json:"server_static_pub"`
	ServerEphPriv    string `json:"server_eph_priv"`
	ServerEphPub     string `json:"server_eph_pub"`
	ClientStaticPriv string `json:"client_static_priv"`
	ClientStaticPub  string `json:"client_static_pub"`
	ClientEphPriv    string `json:"client_eph_priv"`
	ClientEphPub     string `json:"client_eph_pub"`
}

type vectorPairing struct {
	PairToken     string `json:"pair_token"`
	PairEphPriv   string `json:"pair_eph_priv"`
	PairEphPub    string `json:"pair_eph_pub"`
	PairNonce     string `json:"pair_nonce"`
	PlaintextUTF8 string `json:"plaintext_utf8"`
	Envelope      string `json:"envelope"`
}

type vectorHandshake struct {
	DeviceID     string `json:"device_id"`
	Challenge    string `json:"challenge"`
	KC2S         string `json:"k_c2s"`
	KS2C         string `json:"k_s2c"`
	KTag         string `json:"k_tag"`
	HandshakeTag string `json:"handshake_tag"`
}

type vectorFrames struct {
	SID              string `json:"sid"`
	C2SSeq0Plaintext string `json:"c2s_seq0_plaintext_utf8"`
	C2SSeq0Frame     string `json:"c2s_seq0_frame"`
	C2SSeq1Plaintext string `json:"c2s_seq1_plaintext_utf8"`
	C2SSeq1Frame     string `json:"c2s_seq1_frame"`
	S2CSeq1Plaintext string `json:"s2c_seq1_plaintext_utf8"`
	S2CSeq1Frame     string `json:"s2c_seq1_frame"`
}

func deterministicKeyPair(label string) (agycrypto.KeyPair, error) {
	sum := sha256.Sum256([]byte(label))
	// Pre-clamp per RFC 7748 so raw scalar bytes are canonical across all X25519 providers.
	sum[0] &= 248
	sum[31] &= 127
	sum[31] |= 64
	return agycrypto.KeyPairFromPrivate(sum)
}

func buildVectors() (protocolVectors, error) {
	sStatic, err := deterministicKeyPair("agyremote-vector-server-static-priv-v1")
	if err != nil {
		return protocolVectors{}, err
	}
	sEph, err := deterministicKeyPair("agyremote-vector-server-eph-priv-v1")
	if err != nil {
		return protocolVectors{}, err
	}
	cStatic, err := deterministicKeyPair("agyremote-vector-client-static-priv-v1")
	if err != nil {
		return protocolVectors{}, err
	}
	cEph, err := deterministicKeyPair("agyremote-vector-client-eph-priv-v1")
	if err != nil {
		return protocolVectors{}, err
	}
	pairEph, err := deterministicKeyPair("agyremote-vector-pair-eph-priv-v1")
	if err != nil {
		return protocolVectors{}, err
	}

	pairToken := sha256.Sum256([]byte("agyremote-vector-pair-token-v1"))
	nonceHash := sha256.Sum256([]byte("agyremote-vector-pair-nonce-v1"))
	var pairNonce [agycrypto.PairingNonceSize]byte
	copy(pairNonce[:], nonceHash[:agycrypto.PairingNonceSize])

	pairPlaintext := `{"device_name":"Pixel 9 Pro","protocol":1}`
	pairEnvelope, err := agycrypto.SealPairingWithRandom(
		sStatic.Public,
		pairEph.Private,
		pairNonce,
		pairToken[:],
		[]byte(pairPlaintext),
	)
	if err != nil {
		return protocolVectors{}, fmt.Errorf("seal pairing: %w", err)
	}
	openedPair, err := agycrypto.OpenPairing(sStatic.Private, pairToken[:], pairEnvelope)
	if err != nil || string(openedPair) != pairPlaintext {
		return protocolVectors{}, fmt.Errorf("verify open pairing failed: err=%v", err)
	}

	deviceID := "dev-pixel9-vector"
	challenge := sha256.Sum256([]byte("agyremote-vector-auth-challenge-v1"))

	serverKeys, err := agycrypto.DeriveServerSession(
		sStatic.Private,
		sEph.Private,
		cStatic.Public,
		cEph.Public,
		challenge[:],
	)
	if err != nil {
		return protocolVectors{}, fmt.Errorf("derive server session: %w", err)
	}
	clientKeys, err := agycrypto.DeriveClientSession(
		cStatic.Private,
		cEph.Private,
		sStatic.Public,
		sEph.Public,
		challenge[:],
	)
	if err != nil {
		return protocolVectors{}, fmt.Errorf("derive client session: %w", err)
	}
	if serverKeys != clientKeys {
		return protocolVectors{}, fmt.Errorf("server/client derived keys mismatch")
	}

	tag := agycrypto.ComputeHandshakeTag(serverKeys.TagKey, deviceID, cEph.Public, sEph.Public, challenge[:])
	if !agycrypto.VerifyHandshakeTag(clientKeys.TagKey, deviceID, cEph.Public, sEph.Public, challenge[:], tag) {
		return protocolVectors{}, fmt.Errorf("handshake tag self-check failed")
	}

	sid := "ws-sess-vector-0001"
	clientCipher := agycrypto.NewFrameCipher(sid, clientKeys.ClientToServer, clientKeys.ServerToClient, agycrypto.DirC2S, agycrypto.DirS2C)
	serverCipher := agycrypto.NewFrameCipher(sid, serverKeys.ServerToClient, serverKeys.ClientToServer, agycrypto.DirS2C, agycrypto.DirC2S)

	c2sSeq0Plain := `{"assertion":"webauthn-vector-payload"}`
	c2sSeq0Frame, err := clientCipher.EncryptWithSeq(0, []byte(c2sSeq0Plain))
	if err != nil {
		return protocolVectors{}, fmt.Errorf("encrypt c2s seq=0: %w", err)
	}
	if dec, err := serverCipher.DecryptWithSeq(0, c2sSeq0Frame); err != nil || !bytes.Equal(dec, []byte(c2sSeq0Plain)) {
		return protocolVectors{}, fmt.Errorf("verify c2s seq=0 failed: err=%v", err)
	}

	c2sSeq1Plain := `{"type":"request","id":"rpc-1","method":"sessions.list","params":{}}`
	c2sSeq1Frame, err := clientCipher.Encrypt([]byte(c2sSeq1Plain))
	if err != nil {
		return protocolVectors{}, fmt.Errorf("encrypt c2s seq=1: %w", err)
	}
	if dec, err := serverCipher.Decrypt(c2sSeq1Frame); err != nil || !bytes.Equal(dec, []byte(c2sSeq1Plain)) {
		return protocolVectors{}, fmt.Errorf("verify c2s seq=1 failed: err=%v", err)
	}

	s2cSeq1Plain := `{"type":"response","id":"rpc-1","result":{"sessions":[]}}`
	s2cSeq1Frame, err := serverCipher.Encrypt([]byte(s2cSeq1Plain))
	if err != nil {
		return protocolVectors{}, fmt.Errorf("encrypt s2c seq=1: %w", err)
	}
	if dec, err := clientCipher.Decrypt(s2cSeq1Frame); err != nil || !bytes.Equal(dec, []byte(s2cSeq1Plain)) {
		return protocolVectors{}, fmt.Errorf("verify s2c seq=1 failed: err=%v", err)
	}

	subkeyInfo := "agyremote-v1-ws-c2s:ws-sess-vector-0002"
	derivedSubkey, err := agycrypto.DeriveSubkey(serverKeys.ClientToServer, subkeyInfo)
	if err != nil {
		return protocolVectors{}, fmt.Errorf("derive subkey vector: %w", err)
	}

	return protocolVectors{
		Version: 1,
		Keys: vectorKeys{
			ServerStaticPriv: hex.EncodeToString(sStatic.Private[:]),
			ServerStaticPub:  hex.EncodeToString(sStatic.Public[:]),
			ServerEphPriv:    hex.EncodeToString(sEph.Private[:]),
			ServerEphPub:     hex.EncodeToString(sEph.Public[:]),
			ClientStaticPriv: hex.EncodeToString(cStatic.Private[:]),
			ClientStaticPub:  hex.EncodeToString(cStatic.Public[:]),
			ClientEphPriv:    hex.EncodeToString(cEph.Private[:]),
			ClientEphPub:     hex.EncodeToString(cEph.Public[:]),
		},
		Pairing: vectorPairing{
			PairToken:     hex.EncodeToString(pairToken[:]),
			PairEphPriv:   hex.EncodeToString(pairEph.Private[:]),
			PairEphPub:    hex.EncodeToString(pairEph.Public[:]),
			PairNonce:     hex.EncodeToString(pairNonce[:]),
			PlaintextUTF8: pairPlaintext,
			Envelope:      hex.EncodeToString(pairEnvelope),
		},
		Handshake: vectorHandshake{
			DeviceID:     deviceID,
			Challenge:    hex.EncodeToString(challenge[:]),
			KC2S:         hex.EncodeToString(serverKeys.ClientToServer[:]),
			KS2C:         hex.EncodeToString(serverKeys.ServerToClient[:]),
			KTag:         hex.EncodeToString(serverKeys.TagKey[:]),
			HandshakeTag: hex.EncodeToString(tag),
		},
		Frames: vectorFrames{
			SID:              sid,
			C2SSeq0Plaintext: c2sSeq0Plain,
			C2SSeq0Frame:     hex.EncodeToString(c2sSeq0Frame),
			C2SSeq1Plaintext: c2sSeq1Plain,
			C2SSeq1Frame:     hex.EncodeToString(c2sSeq1Frame),
			S2CSeq1Plaintext: s2cSeq1Plain,
			S2CSeq1Frame:     hex.EncodeToString(s2cSeq1Frame),
		},
		Subkey: vectorSubkey{
			RootKey:    hex.EncodeToString(serverKeys.ClientToServer[:]),
			Info:       subkeyInfo,
			DerivedKey: hex.EncodeToString(derivedSubkey[:]),
		},
	}, nil
}

func main() {
	outPath := flag.String("out", filepath.Join("..", "protocol", "vectors.json"), "output path for vectors.json")
	flag.Parse()

	vec, err := buildVectors()
	if err != nil {
		fmt.Fprintf(os.Stderr, "genvectors: %v\n", err)
		os.Exit(1)
	}

	encoded, err := json.MarshalIndent(vec, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "genvectors marshal: %v\n", err)
		os.Exit(1)
	}
	encoded = append(encoded, '\n')

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "genvectors mkdir: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, encoded, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "genvectors write: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s (%d bytes)\n", *outPath, len(encoded))
}
