package agycrypto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

const (
	hkdfInfoC2S = "agyremote-v1-c2s"
	hkdfInfoS2C = "agyremote-v1-s2c"
	hkdfInfoTag = "agyremote-v1-tag"
)

// ErrEmptyChallenge indicates an empty WebAuthn challenge was passed to session derivation.
var ErrEmptyChallenge = errors.New("agycrypto: challenge must not be empty")

// ErrEmptySubkeyInfo indicates an empty domain-separation label was passed to DeriveSubkey.
var ErrEmptySubkeyInfo = errors.New("agycrypto: subkey info must not be empty")

// DeriveSubkey derives a 32-byte domain-separated subkey from rootKey using
// HKDF-SHA256 with nil salt and the supplied info label.
func DeriveSubkey(rootKey [KeySize]byte, info string) ([KeySize]byte, error) {
	var out [KeySize]byte
	if info == "" {
		return out, ErrEmptySubkeyInfo
	}
	r := hkdf.New(sha256.New, rootKey[:], nil, []byte(info))
	if _, err := io.ReadFull(r, out[:]); err != nil {
		clear(out[:])
		return out, fmt.Errorf("derive subkey %s: %w", info, err)
	}
	return out, nil
}

// SessionKeys holds the directional transport keys and handshake authentication key
// derived from the 3-DH X25519 handshake.
type SessionKeys struct {
	ClientToServer [KeySize]byte
	ServerToClient [KeySize]byte
	TagKey         [KeySize]byte
}

// Wipe zeroes all derived session keys in memory.
func (s *SessionKeys) Wipe() {
	clear(s.ClientToServer[:])
	clear(s.ServerToClient[:])
	clear(s.TagKey[:])
}

// DeriveServerSession derives SessionKeys from the server's perspective using:
// dh1 = X25519(S_static, C_eph), dh2 = X25519(S_eph, C_static), dh3 = X25519(S_eph, C_eph).
func DeriveServerSession(sStaticPriv, sEphPriv, cStaticPub, cEphPub [KeySize]byte, challenge []byte) (SessionKeys, error) {
	dh1, err := x25519SharedSecret(sStaticPriv, cEphPub)
	if err != nil {
		return SessionKeys{}, fmt.Errorf("dh1: %w", err)
	}
	defer clear(dh1)

	dh2, err := x25519SharedSecret(sEphPriv, cStaticPub)
	if err != nil {
		return SessionKeys{}, fmt.Errorf("dh2: %w", err)
	}
	defer clear(dh2)

	dh3, err := x25519SharedSecret(sEphPriv, cEphPub)
	if err != nil {
		return SessionKeys{}, fmt.Errorf("dh3: %w", err)
	}
	defer clear(dh3)

	return deriveSessionKeys(dh1, dh2, dh3, challenge)
}

// DeriveClientSession derives SessionKeys from the client's perspective using:
// dh1 = X25519(C_eph, S_static), dh2 = X25519(C_static, S_eph), dh3 = X25519(C_eph, S_eph).
func DeriveClientSession(cStaticPriv, cEphPriv, sStaticPub, sEphPub [KeySize]byte, challenge []byte) (SessionKeys, error) {
	dh1, err := x25519SharedSecret(cEphPriv, sStaticPub)
	if err != nil {
		return SessionKeys{}, fmt.Errorf("dh1: %w", err)
	}
	defer clear(dh1)

	dh2, err := x25519SharedSecret(cStaticPriv, sEphPub)
	if err != nil {
		return SessionKeys{}, fmt.Errorf("dh2: %w", err)
	}
	defer clear(dh2)

	dh3, err := x25519SharedSecret(cEphPriv, sEphPub)
	if err != nil {
		return SessionKeys{}, fmt.Errorf("dh3: %w", err)
	}
	defer clear(dh3)

	return deriveSessionKeys(dh1, dh2, dh3, challenge)
}

func deriveSessionKeys(dh1, dh2, dh3, challenge []byte) (SessionKeys, error) {
	if len(challenge) == 0 {
		return SessionKeys{}, ErrEmptyChallenge
	}

	ikm := make([]byte, len(dh1)+len(dh2)+len(dh3))
	copy(ikm, dh1)
	copy(ikm[len(dh1):], dh2)
	copy(ikm[len(dh1)+len(dh2):], dh3)
	defer clear(ikm)

	prk := hkdf.Extract(sha256.New, ikm, challenge)
	defer clear(prk)

	var keys SessionKeys
	if err := hkdfExpand32(prk, hkdfInfoC2S, keys.ClientToServer[:]); err != nil {
		return SessionKeys{}, err
	}
	if err := hkdfExpand32(prk, hkdfInfoS2C, keys.ServerToClient[:]); err != nil {
		keys.Wipe()
		return SessionKeys{}, err
	}
	if err := hkdfExpand32(prk, hkdfInfoTag, keys.TagKey[:]); err != nil {
		keys.Wipe()
		return SessionKeys{}, err
	}
	return keys, nil
}

func hkdfExpand32(prk []byte, info string, dst []byte) error {
	r := hkdf.Expand(sha256.New, prk, []byte(info))
	if _, err := io.ReadFull(r, dst); err != nil {
		return fmt.Errorf("hkdf expand %s: %w", info, err)
	}
	return nil
}

// handshakeTranscript encodes the canonical unambiguous transcript:
// uint32_be(len(deviceID)) || []byte(deviceID) || cEphPub(32) || sEphPub(32) || uint32_be(len(challenge)) || challenge.
func handshakeTranscript(deviceID string, cEphPub, sEphPub [KeySize]byte, challenge []byte) []byte {
	devBytes := []byte(deviceID)
	totalLen := 4 + len(devBytes) + KeySize + KeySize + 4 + len(challenge)
	buf := make([]byte, totalLen)

	pos := 0
	binary.BigEndian.PutUint32(buf[pos:pos+4], uint32(len(devBytes)))
	pos += 4
	copy(buf[pos:pos+len(devBytes)], devBytes)
	pos += len(devBytes)

	copy(buf[pos:pos+KeySize], cEphPub[:])
	pos += KeySize
	copy(buf[pos:pos+KeySize], sEphPub[:])
	pos += KeySize

	binary.BigEndian.PutUint32(buf[pos:pos+4], uint32(len(challenge)))
	pos += 4
	copy(buf[pos:], challenge)

	return buf
}

// ComputeHandshakeTag computes HMAC-SHA256(tagKey, canonicalTranscript).
func ComputeHandshakeTag(tagKey [KeySize]byte, deviceID string, cEphPub, sEphPub [KeySize]byte, challenge []byte) []byte {
	mac := hmac.New(sha256.New, tagKey[:])
	mac.Write(handshakeTranscript(deviceID, cEphPub, sEphPub, challenge))
	return mac.Sum(nil)
}

// VerifyHandshakeTag verifies a handshake tag in constant time.
func VerifyHandshakeTag(tagKey [KeySize]byte, deviceID string, cEphPub, sEphPub [KeySize]byte, challenge, tag []byte) bool {
	if len(tag) != sha256.Size {
		return false
	}
	expected := ComputeHandshakeTag(tagKey, deviceID, cEphPub, sEphPub, challenge)
	return hmac.Equal(expected, tag)
}
