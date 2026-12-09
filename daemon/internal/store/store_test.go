package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	agycrypto "agyremote/daemon/internal/crypto"
)

func TestStoreFilePermissions0600AndPersistence(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "nested", "state.json")

	st, err := Open(statePath)
	if err != nil {
		t.Fatalf("Open(new): %v", err)
	}

	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("Stat(%s): %v", statePath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected file mode 0600, got %#o", perm)
	}

	serverKey := st.ServerKey()
	derivedKP, err := agycrypto.KeyPairFromPrivate(serverKey.Private)
	if err != nil {
		t.Fatalf("ServerKey private invalid: %v", err)
	}
	if derivedKP.Public != serverKey.Public {
		t.Fatalf("ServerKey public does not match derived public key")
	}

	kp1, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	d1 := PairedDevice{
		ID:             "dev-alpha",
		Name:           "Device Alpha",
		DevicePub:      kp1.Public,
		CredentialID:   []byte{1, 2, 3, 4},
		CredentialJSON: []byte(`{"id":"AQIDBA"}`),
		PairedAt:       now,
	}
	if err := st.SaveDevice(d1); err != nil {
		t.Fatalf("SaveDevice(d1): %v", err)
	}

	// Verify 0600 persists across atomic rewrite.
	info, err = os.Stat(statePath)
	if err != nil {
		t.Fatalf("Stat after SaveDevice: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected file mode 0600 after rewrite, got %#o", perm)
	}

	// Verify cloning on read prevents external mutation races.
	got, ok := st.GetDevice("dev-alpha")
	if !ok {
		t.Fatalf("GetDevice(dev-alpha) returned false")
	}
	got.CredentialID[0] = 99
	gotAgain, ok := st.GetDevice("dev-alpha")
	if !ok || gotAgain.CredentialID[0] != 1 {
		t.Fatalf("expected stored CredentialID to remain unchanged, got %v", gotAgain.CredentialID)
	}

	// Update existing device and add a second device.
	d1.Name = "Device Alpha Updated"
	if err := st.SaveDevice(d1); err != nil {
		t.Fatalf("SaveDevice(d1 update): %v", err)
	}
	kp2, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair 2: %v", err)
	}
	d2 := PairedDevice{
		ID:             "dev-beta",
		Name:           "Device Beta",
		DevicePub:      kp2.Public,
		CredentialID:   []byte{5, 6, 7, 8},
		CredentialJSON: []byte(`{"id":"BQYHCA"}`),
		PairedAt:       now.Add(time.Minute),
	}
	if err := st.SaveDevice(d2); err != nil {
		t.Fatalf("SaveDevice(d2): %v", err)
	}

	// Reopen store and assert server key and devices survived intact.
	reopened, err := Open(statePath)
	if err != nil {
		t.Fatalf("Open(existing): %v", err)
	}
	if reopened.ServerKey() != serverKey {
		t.Fatalf("ServerKey changed across reopen")
	}

	list := reopened.ListDevices()
	if len(list) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(list))
	}

	got1, ok := reopened.GetDevice("dev-alpha")
	if !ok {
		t.Fatalf("reopened GetDevice(dev-alpha) missing")
	}
	if got1.Name != "Device Alpha Updated" || got1.DevicePub != kp1.Public || !bytes.Equal(got1.CredentialID, []byte{1, 2, 3, 4}) {
		t.Fatalf("unexpected persisted device 1: %+v", got1)
	}

	// Delete device and verify missing error + persistence.
	if err := reopened.DeleteDevice("dev-alpha"); err != nil {
		t.Fatalf("DeleteDevice(dev-alpha): %v", err)
	}
	if err := reopened.DeleteDevice("dev-alpha"); err == nil {
		t.Fatalf("expected error deleting non-existent device")
	}
	if _, ok := reopened.GetDevice("dev-alpha"); ok {
		t.Fatalf("deleted device still returned by GetDevice")
	}

	reopened2, err := Open(statePath)
	if err != nil {
		t.Fatalf("Open after delete: %v", err)
	}
	if len(reopened2.ListDevices()) != 1 {
		t.Fatalf("expected 1 device after delete, got %d", len(reopened2.ListDevices()))
	}
	if _, ok := reopened2.GetDevice("dev-beta"); !ok {
		t.Fatalf("expected dev-beta to remain persisted")
	}

	// Corrupted file must error instead of silently rotating keys.
	if err := os.WriteFile(statePath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("WriteFile corrupt: %v", err)
	}
	if _, err := Open(statePath); err == nil {
		t.Fatalf("expected error opening corrupted state file")
	}
}

func TestStoreUpdateDeviceCredentialRejectsDeleted(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	st, err := Open(statePath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	kp, err := agycrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	dev := PairedDevice{
		ID:             "dev-gamma",
		Name:           "Device Gamma",
		DevicePub:      kp.Public,
		CredentialID:   []byte{10, 20, 30},
		CredentialJSON: []byte(`{"signCount":1}`),
		PairedAt:       time.Now().UTC(),
	}
	if err := st.SaveDevice(dev); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}

	if err := st.UpdateDeviceCredential("dev-gamma", []byte(`{"signCount":2}`)); err != nil {
		t.Fatalf("UpdateDeviceCredential(existing): %v", err)
	}
	got, ok := st.GetDevice("dev-gamma")
	if !ok || string(got.CredentialJSON) != `{"signCount":2}` {
		t.Fatalf("expected updated CredentialJSON, got ok=%v json=%q", ok, got.CredentialJSON)
	}

	if err := st.DeleteDevice("dev-gamma"); err != nil {
		t.Fatalf("DeleteDevice: %v", err)
	}
	if err := st.UpdateDeviceCredential("dev-gamma", []byte(`{"signCount":3}`)); err != ErrDeviceNotFound {
		t.Fatalf("expected ErrDeviceNotFound for deleted device, got %v", err)
	}
	if _, ok := st.GetDevice("dev-gamma"); ok {
		t.Fatalf("deleted device was resurrected by UpdateDeviceCredential")
	}
	reopened, err := Open(statePath)
	if err != nil {
		t.Fatalf("Open after rejected update: %v", err)
	}
	if len(reopened.ListDevices()) != 0 {
		t.Fatalf("expected 0 devices persisted after rejected update, got %d", len(reopened.ListDevices()))
	}
}
