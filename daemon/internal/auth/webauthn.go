// Package auth implements 5-minute single-use QR pairing, Proton Pass WebAuthn
// registration and assertion verification, 3-DH E2EE session handshakes, and
// 12-hour hard-TTL session lifecycle management.
package auth

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"agyremote/daemon/internal/store"
)

// WebAuthnVerifier abstracts WebAuthn ceremony generation and verification so
// production uses go-webauthn/webauthn and unit tests can swap in a deterministic fake.
type WebAuthnVerifier interface {
	BeginRegistration(deviceID, deviceName string) (optionsJSON json.RawMessage, sessionData []byte, err error)
	FinishRegistration(deviceID, deviceName string, sessionData, attestationJSON []byte) (credentialID, credentialJSON []byte, err error)
	BeginLogin(device store.PairedDevice) (optionsJSON json.RawMessage, challenge []byte, sessionData []byte, err error)
	FinishLogin(device store.PairedDevice, sessionData, assertionJSON []byte) (updatedCredentialJSON []byte, err error)
}

type rpUser struct {
	id          []byte
	name        string
	displayName string
	creds       []webauthn.Credential
}

func (u rpUser) WebAuthnID() []byte                         { return u.id }
func (u rpUser) WebAuthnName() string                       { return u.name }
func (u rpUser) WebAuthnDisplayName() string                { return u.displayName }
func (u rpUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

type goWebAuthnVerifier struct {
	wa *webauthn.WebAuthn
}

// NewWebAuthnVerifier constructs a production WebAuthnVerifier backed by
// github.com/go-webauthn/webauthn using cfg's RPID, RPName, and RPOrigins.
func NewWebAuthnVerifier(cfg Config) (WebAuthnVerifier, error) {
	cfg = cfg.withDefaults()

	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  cfg.RPID,
		RPDisplayName:         cfg.RPName,
		RPOrigins:             cfg.RPOrigins,
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationRequired,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("init go-webauthn: %w", err)
	}
	return &goWebAuthnVerifier{wa: wa}, nil
}

func (v *goWebAuthnVerifier) BeginRegistration(deviceID, deviceName string) (json.RawMessage, []byte, error) {
	if deviceID == "" || len(deviceID) > 64 {
		return nil, nil, errors.New("webauthn: invalid device id length")
	}
	if deviceName == "" {
		deviceName = deviceID
	}

	user := rpUser{
		id:          []byte(deviceID),
		name:        deviceName,
		displayName: deviceName,
	}

	creation, sess, err := v.wa.BeginRegistration(user)
	if err != nil {
		return nil, nil, fmt.Errorf("webauthn begin registration: %w", err)
	}

	optsJSON, err := json.Marshal(creation.Response)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal creation options: %w", err)
	}
	sessJSON, err := json.Marshal(sess)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal registration session: %w", err)
	}
	return optsJSON, sessJSON, nil
}

func (v *goWebAuthnVerifier) FinishRegistration(deviceID, deviceName string, sessionData, attestationJSON []byte) ([]byte, []byte, error) {
	if deviceID == "" {
		return nil, nil, errors.New("webauthn: device id must not be empty")
	}
	if deviceName == "" {
		deviceName = deviceID
	}

	var sess webauthn.SessionData
	if err := json.Unmarshal(sessionData, &sess); err != nil {
		return nil, nil, fmt.Errorf("unmarshal registration session: %w", err)
	}

	parsed, err := protocol.ParseCredentialCreationResponseBytes(attestationJSON)
	if err != nil {
		return nil, nil, fmt.Errorf("parse registration attestation: %w", err)
	}

	user := rpUser{
		id:          []byte(deviceID),
		name:        deviceName,
		displayName: deviceName,
	}
	cred, err := v.wa.CreateCredential(user, sess, parsed)
	if err != nil {
		return nil, nil, fmt.Errorf("verify registration attestation: %w", err)
	}

	credJSON, err := json.Marshal(cred)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal credential: %w", err)
	}
	return cred.ID, credJSON, nil
}

func (v *goWebAuthnVerifier) BeginLogin(device store.PairedDevice) (json.RawMessage, []byte, []byte, error) {
	var cred webauthn.Credential
	if err := json.Unmarshal(device.CredentialJSON, &cred); err != nil {
		return nil, nil, nil, fmt.Errorf("unmarshal stored credential: %w", err)
	}

	user := rpUser{
		id:          []byte(device.ID),
		name:        device.Name,
		displayName: device.Name,
		creds:       []webauthn.Credential{cred},
	}

	assertion, sess, err := v.wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("webauthn begin login: %w", err)
	}

	optsJSON, err := json.Marshal(assertion.Response)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("marshal assertion options: %w", err)
	}
	sessJSON, err := json.Marshal(sess)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("marshal login session: %w", err)
	}
	challenge := append([]byte(nil), assertion.Response.Challenge...)
	return optsJSON, challenge, sessJSON, nil
}

func (v *goWebAuthnVerifier) FinishLogin(device store.PairedDevice, sessionData, assertionJSON []byte) ([]byte, error) {
	var sess webauthn.SessionData
	if err := json.Unmarshal(sessionData, &sess); err != nil {
		return nil, fmt.Errorf("unmarshal login session: %w", err)
	}
	var cred webauthn.Credential
	if err := json.Unmarshal(device.CredentialJSON, &cred); err != nil {
		return nil, fmt.Errorf("unmarshal stored credential: %w", err)
	}

	user := rpUser{
		id:          []byte(device.ID),
		name:        device.Name,
		displayName: device.Name,
		creds:       []webauthn.Credential{cred},
	}

	parsed, err := protocol.ParseCredentialRequestResponseBytes(assertionJSON)
	if err != nil {
		return nil, fmt.Errorf("parse login assertion: %w", err)
	}

	updatedCred, err := v.wa.ValidateLogin(user, sess, parsed)
	if err != nil {
		return nil, fmt.Errorf("verify login assertion: %w", err)
	}
	if updatedCred.Authenticator.CloneWarning {
		return nil, errors.New("webauthn: authenticator clone warning triggered")
	}

	updatedJSON, err := json.Marshal(updatedCred)
	if err != nil {
		return nil, fmt.Errorf("marshal updated credential: %w", err)
	}
	return updatedJSON, nil
}
