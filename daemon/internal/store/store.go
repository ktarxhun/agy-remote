// Package store persists the daemon's static X25519 identity and paired
// client devices in a 0600 JSON state file using atomic temp-file + rename writes.
package store

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	agycrypto "agyremote/daemon/internal/crypto"
)

var (
	// ErrDeviceNotFound is returned when deleting a device ID not present in the store.
	ErrDeviceNotFound = errors.New("store: device not found")
	// ErrInvalidDeviceID is returned when saving or deleting an empty device ID.
	ErrInvalidDeviceID = errors.New("store: device id must not be empty")
)

// PairedDevice represents a paired mobile client and its registered WebAuthn passkey.
type PairedDevice struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	DevicePub      [32]byte  `json:"device_pub"`
	CredentialID   []byte    `json:"credential_id"`
	CredentialJSON []byte    `json:"credential_json"`
	PairedAt       time.Time `json:"paired_at"`
}

type diskState struct {
	Version    int          `json:"version"`
	ServerPriv string       `json:"server_priv"`
	Devices    []diskDevice `json:"devices"`
}

type diskDevice struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	DevicePub      string    `json:"device_pub"`
	CredentialID   string    `json:"credential_id"`
	CredentialJSON string    `json:"credential_json"`
	PairedAt       time.Time `json:"paired_at"`
}

// Store manages thread-safe access and atomic 0600 persistence for daemon state.
type Store struct {
	mu        sync.RWMutex
	path      string
	serverKey agycrypto.KeyPair
	devices   map[string]PairedDevice
}

// Open loads an existing state file at path or initializes a new one with a
// freshly generated X25519 server key pair and strict 0600 file permissions.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("store: path must not be empty")
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create store dir: %w", err)
	}

	s := &Store{
		path:    path,
		devices: make(map[string]PairedDevice),
	}

	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		kp, genErr := agycrypto.GenerateKeyPair()
		if genErr != nil {
			return nil, fmt.Errorf("generate server key: %w", genErr)
		}
		s.serverKey = kp
		if saveErr := s.saveLocked(); saveErr != nil {
			return nil, saveErr
		}
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read store file: %w", err)
	}

	if err := s.loadBytes(raw); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) loadBytes(raw []byte) error {
	var ds diskState
	if err := json.Unmarshal(raw, &ds); err != nil {
		return fmt.Errorf("parse store json: %w", err)
	}
	privBytes, err := base64.RawURLEncoding.DecodeString(ds.ServerPriv)
	if err != nil || len(privBytes) != agycrypto.KeySize {
		return errors.New("store: invalid server private key")
	}
	var privArr [agycrypto.KeySize]byte
	copy(privArr[:], privBytes)
	clear(privBytes)

	kp, err := agycrypto.KeyPairFromPrivate(privArr)
	clear(privArr[:])
	if err != nil {
		return fmt.Errorf("load server key: %w", err)
	}
	s.serverKey = kp

	for _, dd := range ds.Devices {
		if dd.ID == "" {
			return errors.New("store: stored device has empty id")
		}
		pubBytes, err := base64.RawURLEncoding.DecodeString(dd.DevicePub)
		if err != nil || len(pubBytes) != agycrypto.KeySize {
			return fmt.Errorf("store: invalid public key for device %q", dd.ID)
		}
		credID, err := base64.RawURLEncoding.DecodeString(dd.CredentialID)
		if err != nil {
			return fmt.Errorf("store: invalid credential id for device %q", dd.ID)
		}
		credJSON, err := base64.RawURLEncoding.DecodeString(dd.CredentialJSON)
		if err != nil {
			return fmt.Errorf("store: invalid credential json for device %q", dd.ID)
		}
		var dev PairedDevice
		dev.ID = dd.ID
		dev.Name = dd.Name
		copy(dev.DevicePub[:], pubBytes)
		dev.CredentialID = credID
		dev.CredentialJSON = credJSON
		dev.PairedAt = dd.PairedAt
		s.devices[dev.ID] = dev
	}
	return nil
}

// ServerKey returns a copy of the daemon's persistent X25519 key pair.
func (s *Store) ServerKey() agycrypto.KeyPair {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.serverKey
}

// SaveDevice creates or updates a paired device and persists the state atomically.
func (s *Store) SaveDevice(d PairedDevice) error {
	if d.ID == "" {
		return ErrInvalidDeviceID
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	prev, hadPrev := s.devices[d.ID]
	s.devices[d.ID] = cloneDevice(d)
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.devices[d.ID] = prev
		} else {
			delete(s.devices, d.ID)
		}
		return err
	}
	return nil
}

// UpdateDeviceCredential atomically updates CredentialJSON for an existing paired
// device and returns ErrDeviceNotFound without resurrecting deleted devices.
func (s *Store) UpdateDeviceCredential(id string, credJSON []byte) error {
	if id == "" {
		return ErrInvalidDeviceID
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	prev, ok := s.devices[id]
	if !ok {
		return ErrDeviceNotFound
	}
	updated := cloneDevice(prev)
	updated.CredentialJSON = bytes.Clone(credJSON)
	s.devices[id] = updated
	if err := s.saveLocked(); err != nil {
		s.devices[id] = prev
		return err
	}
	return nil
}

// GetDevice looks up a paired device by ID and returns a defensive copy.
func (s *Store) GetDevice(id string) (PairedDevice, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	d, ok := s.devices[id]
	if !ok {
		return PairedDevice{}, false
	}
	return cloneDevice(d), true
}

// ListDevices returns defensive copies of all paired devices ordered deterministically.
func (s *Store) ListDevices() []PairedDevice {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]PairedDevice, 0, len(s.devices))
	for _, d := range s.devices {
		out = append(out, cloneDevice(d))
	}
	sortDevices(out)
	return out
}

// DeleteDevice removes a paired device by ID and persists the state atomically.
func (s *Store) DeleteDevice(id string) error {
	if id == "" {
		return ErrInvalidDeviceID
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	prev, ok := s.devices[id]
	if !ok {
		return ErrDeviceNotFound
	}
	delete(s.devices, id)
	if err := s.saveLocked(); err != nil {
		s.devices[id] = prev
		return err
	}
	return nil
}

func (s *Store) saveLocked() error {
	devices := make([]PairedDevice, 0, len(s.devices))
	for _, d := range s.devices {
		devices = append(devices, d)
	}
	sortDevices(devices)

	diskDevs := make([]diskDevice, 0, len(devices))
	for _, d := range devices {
		diskDevs = append(diskDevs, diskDevice{
			ID:             d.ID,
			Name:           d.Name,
			DevicePub:      base64.RawURLEncoding.EncodeToString(d.DevicePub[:]),
			CredentialID:   base64.RawURLEncoding.EncodeToString(d.CredentialID),
			CredentialJSON: base64.RawURLEncoding.EncodeToString(d.CredentialJSON),
			PairedAt:       d.PairedAt.UTC(),
		})
	}

	ds := diskState{
		Version:    1,
		ServerPriv: base64.RawURLEncoding.EncodeToString(s.serverKey.Private[:]),
		Devices:    diskDevs,
	}

	data, err := json.MarshalIndent(ds, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal store json: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("ensure mode 0600: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("rename state file: %w", err)
	}
	cleanup = false
	return nil
}

func cloneDevice(d PairedDevice) PairedDevice {
	d.CredentialID = bytes.Clone(d.CredentialID)
	d.CredentialJSON = bytes.Clone(d.CredentialJSON)
	return d
}

func sortDevices(devices []PairedDevice) {
	sort.Slice(devices, func(i, j int) bool {
		if !devices[i].PairedAt.Equal(devices[j].PairedAt) {
			return devices[i].PairedAt.Before(devices[j].PairedAt)
		}
		return devices[i].ID < devices[j].ID
	})
}
