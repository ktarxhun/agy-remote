// Package agycrypto implements X25519 key generation, pairing envelopes,
// 3-DH session key derivation, handshake tags, and AES-256-GCM frame encryption.
package agycrypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

const (
	// KeySize is the byte length of X25519 keys and AES-256/HMAC-SHA256 secrets.
	KeySize = 32
	// PairingNonceSize is the byte length of the AES-256-GCM nonce in pairing envelopes.
	PairingNonceSize = 12
	// PairingTagSize is the byte length of the AES-256-GCM authentication tag.
	PairingTagSize = 16
	// pairingHKDFInfo binds HKDF key expansion to the pairing envelope context.
	pairingHKDFInfo = "agyremote-pair-v1"
)

var (
	// ErrEmptyPairToken indicates an empty pairing token was provided.
	ErrEmptyPairToken = errors.New("agycrypto: pair token must not be empty")
	// ErrInvalidPairingEnvelope indicates a malformed or truncated pairing envelope.
	ErrInvalidPairingEnvelope = errors.New("agycrypto: invalid pairing envelope")
)

// KeyPair holds a raw 32-byte X25519 private/public key pair.
type KeyPair struct {
	Private [KeySize]byte
	Public  [KeySize]byte
}

// Wipe zeroes the private key bytes in memory.
func (k *KeyPair) Wipe() {
	clear(k.Private[:])
}

// GenerateKeyPair generates a fresh random X25519 key pair.
func GenerateKeyPair() (KeyPair, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return KeyPair{}, fmt.Errorf("generate x25519 key: %w", err)
	}
	var kp KeyPair
	copy(kp.Private[:], priv.Bytes())
	copy(kp.Public[:], priv.PublicKey().Bytes())
	return kp, nil
}

// KeyPairFromPrivate reconstructs an X25519 KeyPair from raw 32-byte private key bytes.
func KeyPairFromPrivate(privBytes [KeySize]byte) (KeyPair, error) {
	priv, err := ecdh.X25519().NewPrivateKey(privBytes[:])
	if err != nil {
		return KeyPair{}, fmt.Errorf("parse x25519 private key: %w", err)
	}
	var kp KeyPair
	kp.Private = privBytes
	copy(kp.Public[:], priv.PublicKey().Bytes())
	return kp, nil
}

func x25519SharedSecret(privBytes [KeySize]byte, pubBytes [KeySize]byte) ([]byte, error) {
	curve := ecdh.X25519()
	priv, err := curve.NewPrivateKey(privBytes[:])
	if err != nil {
		return nil, fmt.Errorf("parse x25519 private key: %w", err)
	}
	pub, err := curve.NewPublicKey(pubBytes[:])
	if err != nil {
		return nil, fmt.Errorf("parse x25519 public key: %w", err)
	}
	shared, err := priv.ECDH(pub)
	if err != nil {
		return nil, fmt.Errorf("x25519 ecdh: %w", err)
	}
	return shared, nil
}

func pairingAAD(ephPub, serverPub [KeySize]byte) []byte {
	aad := make([]byte, KeySize*2)
	copy(aad[:KeySize], ephPub[:])
	copy(aad[KeySize:], serverPub[:])
	return aad
}

func newPairingGCM(shared, pairToken []byte) (cipher.AEAD, error) {
	r := hkdf.New(sha256.New, shared, pairToken, []byte(pairingHKDFInfo))
	aesKey := make([]byte, KeySize)
	defer clear(aesKey)
	if _, err := io.ReadFull(r, aesKey); err != nil {
		return nil, fmt.Errorf("derive pairing key: %w", err)
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("aes gcm: %w", err)
	}
	return gcm, nil
}

// SealPairing encrypts a pairing request using an ephemeral X25519 key pair,
// serverPub, and pairToken. Format: ephPub(32) || nonce(12) || aes256gcm(plaintext).
func SealPairing(serverPub [KeySize]byte, pairToken []byte, plaintext []byte) ([]byte, error) {
	ephKP, err := GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	defer ephKP.Wipe()

	var nonce [PairingNonceSize]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("generate pairing nonce: %w", err)
	}
	defer clear(nonce[:])

	return SealPairingWithRandom(serverPub, ephKP.Private, nonce, pairToken, plaintext)
}

// SealPairingWithRandom deterministically seals a pairing envelope using the
// provided ephemeral private key and 12-byte GCM nonce. Intended for test vector
// generation and deterministic cross-platform verification.
func SealPairingWithRandom(serverPub [KeySize]byte, ephPriv [KeySize]byte, nonce [PairingNonceSize]byte, pairToken []byte, plaintext []byte) ([]byte, error) {
	if len(pairToken) == 0 {
		return nil, ErrEmptyPairToken
	}

	ephKP, err := KeyPairFromPrivate(ephPriv)
	if err != nil {
		return nil, err
	}
	defer ephKP.Wipe()

	shared, err := x25519SharedSecret(ephKP.Private, serverPub)
	if err != nil {
		return nil, err
	}
	defer clear(shared)

	gcm, err := newPairingGCM(shared, pairToken)
	if err != nil {
		return nil, err
	}

	aad := pairingAAD(ephKP.Public, serverPub)
	headerLen := KeySize + PairingNonceSize
	out := make([]byte, headerLen, headerLen+len(plaintext)+gcm.Overhead())
	copy(out[:KeySize], ephKP.Public[:])
	copy(out[KeySize:headerLen], nonce[:])

	return gcm.Seal(out, nonce[:], plaintext, aad), nil
}

// OpenPairing decrypts a pairing envelope sealed for serverPriv using pairToken.
func OpenPairing(serverPriv [KeySize]byte, pairToken []byte, envelope []byte) ([]byte, error) {
	if len(pairToken) == 0 {
		return nil, ErrEmptyPairToken
	}
	minLen := KeySize + PairingNonceSize + PairingTagSize
	if len(envelope) < minLen {
		return nil, ErrInvalidPairingEnvelope
	}

	serverKP, err := KeyPairFromPrivate(serverPriv)
	if err != nil {
		return nil, err
	}
	defer serverKP.Wipe()

	var ephPub [KeySize]byte
	copy(ephPub[:], envelope[:KeySize])
	nonce := envelope[KeySize : KeySize+PairingNonceSize]
	ciphertext := envelope[KeySize+PairingNonceSize:]

	shared, err := x25519SharedSecret(serverKP.Private, ephPub)
	if err != nil {
		return nil, err
	}
	defer clear(shared)

	gcm, err := newPairingGCM(shared, pairToken)
	if err != nil {
		return nil, err
	}

	aad := pairingAAD(ephPub, serverKP.Public)
	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt pairing envelope: %w", err)
	}
	return plaintext, nil
}
