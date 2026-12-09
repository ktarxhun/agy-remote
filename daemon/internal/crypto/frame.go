package agycrypto

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
)

const (
	frameSeqSize = 8
	frameTagSize = 16
	minFrameSize = frameSeqSize + frameTagSize
	nonceSize    = 12
)

var (
	// ErrInvalidFrame indicates a frame shorter than the 8-byte seq + 16-byte tag minimum.
	ErrInvalidFrame = errors.New("agycrypto: frame too short")
	// ErrUnexpectedSeq indicates a replayed, zero, or out-of-order sequence number.
	ErrUnexpectedSeq = errors.New("agycrypto: unexpected frame sequence number")
	// ErrSeqOverflow indicates the 64-bit sequence counter has been exhausted.
	ErrSeqOverflow = errors.New("agycrypto: frame sequence counter exhausted")
	// ErrCipherWiped indicates the FrameCipher has been wiped and can no longer be used.
	ErrCipherWiped = errors.New("agycrypto: frame cipher has been wiped")
)

// Direction identifies the 4-byte nonce prefix separating client-to-server and
// server-to-client streams.
type Direction [4]byte

var (
	// DirC2S prefixes AES-256-GCM nonces for client-to-server frames.
	DirC2S = Direction{'C', '2', 'S', 0}
	// DirS2C prefixes AES-256-GCM nonces for server-to-client frames.
	DirS2C = Direction{'S', '2', 'C', 0}
)

// FrameCipher encrypts and decrypts bidirectional AES-256-GCM E2EE frames with
// strictly monotonic per-direction sequence counters.
type FrameCipher struct {
	sid     []byte
	sendDir Direction
	recvDir Direction

	sendMu        sync.Mutex
	sendKey       [KeySize]byte
	sendAEAD      cipher.AEAD
	nextSendSeq   uint64
	sendExhausted bool

	recvMu          sync.Mutex
	recvKey         [KeySize]byte
	recvAEAD        cipher.AEAD
	expectedRecvSeq uint64
	recvExhausted   bool

	wiped bool
}

// NewFrameCipher constructs a concurrency-safe FrameCipher bound to sid.
// Stream Encrypt/Decrypt sequence numbers start at 1; seq=0 is reserved for
// explicit EncryptWithSeq/DecryptWithSeq during auth finish.
func NewFrameCipher(sid string, sendKey, recvKey [KeySize]byte, sendDir, recvDir Direction) *FrameCipher {
	fc := &FrameCipher{
		sid:             []byte(sid),
		sendDir:         sendDir,
		recvDir:         recvDir,
		sendKey:         sendKey,
		recvKey:         recvKey,
		sendAEAD:        mustNewGCM(sendKey),
		recvAEAD:        mustNewGCM(recvKey),
		nextSendSeq:     1,
		expectedRecvSeq: 1,
	}
	return fc
}

func mustNewGCM(key [KeySize]byte) cipher.AEAD {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic(fmt.Sprintf("agycrypto: aes.NewCipher failed on 32-byte key: %v", err))
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(fmt.Sprintf("agycrypto: cipher.NewGCM failed: %v", err))
	}
	return gcm
}

func buildNonceAndAAD(sid []byte, dir Direction, seq uint64) ([nonceSize]byte, []byte) {
	var nonce [nonceSize]byte
	copy(nonce[:4], dir[:])
	binary.BigEndian.PutUint64(nonce[4:], seq)

	aad := make([]byte, len(sid)+frameSeqSize)
	copy(aad, sid)
	binary.BigEndian.PutUint64(aad[len(sid):], seq)
	return nonce, aad
}

func sealFrame(aead cipher.AEAD, sid []byte, dir Direction, seq uint64, plaintext []byte) []byte {
	nonce, aad := buildNonceAndAAD(sid, dir, seq)
	out := make([]byte, frameSeqSize, frameSeqSize+len(plaintext)+aead.Overhead())
	binary.BigEndian.PutUint64(out[:frameSeqSize], seq)
	return aead.Seal(out, nonce[:], plaintext, aad)
}

func openFrame(aead cipher.AEAD, sid []byte, dir Direction, seq uint64, ciphertext []byte) ([]byte, error) {
	nonce, aad := buildNonceAndAAD(sid, dir, seq)
	pt, err := aead.Open(nil, nonce[:], ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt frame seq %d: %w", seq, err)
	}
	return pt, nil
}

// Encrypt seals plaintext using the next strictly monotonic send sequence (>= 1).
func (c *FrameCipher) Encrypt(plaintext []byte) ([]byte, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	if c.wiped {
		return nil, ErrCipherWiped
	}
	if c.sendExhausted {
		return nil, ErrSeqOverflow
	}

	seq := c.nextSendSeq
	frame := sealFrame(c.sendAEAD, c.sid, c.sendDir, seq, plaintext)
	c.nextSendSeq++
	if c.nextSendSeq == 0 {
		c.sendExhausted = true
	}
	return frame, nil
}

// Decrypt validates strictly monotonic seq (>= 1) and opens an encrypted frame.
// Replayed, zero, out-of-order, or tampered frames fail without advancing state.
func (c *FrameCipher) Decrypt(frame []byte) ([]byte, error) {
	c.recvMu.Lock()
	defer c.recvMu.Unlock()

	if c.wiped {
		return nil, ErrCipherWiped
	}
	if c.recvExhausted {
		return nil, ErrSeqOverflow
	}
	if len(frame) < minFrameSize {
		return nil, ErrInvalidFrame
	}

	seq := binary.BigEndian.Uint64(frame[:frameSeqSize])
	if seq == 0 || seq != c.expectedRecvSeq {
		return nil, fmt.Errorf("%w: got %d want %d", ErrUnexpectedSeq, seq, c.expectedRecvSeq)
	}

	pt, err := openFrame(c.recvAEAD, c.sid, c.recvDir, seq, frame[frameSeqSize:])
	if err != nil {
		return nil, err
	}

	c.expectedRecvSeq++
	if c.expectedRecvSeq == 0 {
		c.recvExhausted = true
	}
	return pt, nil
}

// EncryptWithSeq seals plaintext with an explicit sequence number (e.g., seq=0
// for /api/v1/auth/finish) without advancing the stream send sequence counter.
func (c *FrameCipher) EncryptWithSeq(seq uint64, plaintext []byte) ([]byte, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	if c.wiped {
		return nil, ErrCipherWiped
	}
	return sealFrame(c.sendAEAD, c.sid, c.sendDir, seq, plaintext), nil
}

// DecryptWithSeq opens a frame that must match expectedSeq (e.g., seq=0 for
// /api/v1/auth/finish) without advancing the stream receive sequence counter.
func (c *FrameCipher) DecryptWithSeq(expectedSeq uint64, frame []byte) ([]byte, error) {
	c.recvMu.Lock()
	defer c.recvMu.Unlock()

	if c.wiped {
		return nil, ErrCipherWiped
	}
	if len(frame) < minFrameSize {
		return nil, ErrInvalidFrame
	}

	seq := binary.BigEndian.Uint64(frame[:frameSeqSize])
	if seq != expectedSeq {
		return nil, fmt.Errorf("%w: got %d want %d", ErrUnexpectedSeq, seq, expectedSeq)
	}
	return openFrame(c.recvAEAD, c.sid, c.recvDir, seq, frame[frameSeqSize:])
}

// Wipe zeroes key material and marks the cipher unusable.
func (c *FrameCipher) Wipe() {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.recvMu.Lock()
	defer c.recvMu.Unlock()

	c.wiped = true
	clear(c.sendKey[:])
	clear(c.recvKey[:])
	clear(c.sid)
	c.sendAEAD = nil
	c.recvAEAD = nil
}
