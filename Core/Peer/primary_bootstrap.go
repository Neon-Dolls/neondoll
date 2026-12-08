package peer

import (
	"context"
	"github.com/google/uuid"
	"strings"
)

type bootstrapStore interface {
	BootstrapPrimary(context.Context, string, Identity, Binding, Relationship, *RelationshipDescription, PeerCredential, PrimaryEvent) (PrimaryState, error)
}
type BootstrapPrimaryRequest struct {
	EvidenceID  string `json:"evidence_id"`
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
	Passphrase  string `json:"passphrase,omitempty"`
	TOTPSecret  string `json:"totp_secret,omitempty"`
	Provenance  string `json:"provenance,omitempty"`
}
type BootstrapPrimaryResult struct {
	PeerID       ID           `json:"peer_id"`
	CredentialID string       `json:"credential_id"`
	State        PrimaryState `json:"state"`
}

func (s *Service) BootstrapPrimary(ctx context.Context, r BootstrapPrimaryRequest) (BootstrapPrimaryResult, error) {
	if (r.Passphrase == "") == (r.TOTPSecret == "") {
		return BootstrapPrimaryResult{}, ErrInvalidCredential
	}
	store, ok := s.store.(bootstrapStore)
	if !ok {
		return BootstrapPrimaryResult{}, ErrInvalidCredential
	}
	state, err := s.Primary(ctx)
	if err != nil || state.Revision != 0 {
		return BootstrapPrimaryResult{}, ErrStalePrimary
	}
	now := s.clock().UTC()
	identity := Identity{SchemaVersion: SchemaVersion, ID: ID(uuid.NewString()), CreatedAt: now}
	binding, err := s.bindingFromEvidence(ctx, BindingRequest{BindingID: uuid.NewString(), PeerID: identity.ID, EvidenceID: r.EvidenceID, DisplayName: r.DisplayName}, VerificationMethodRecognition)
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	rel := Relationship{PeerID: identity.ID, StateRevision: 1, RecognizedAt: now, Provenance: "initial-bootstrap:" + strings.TrimSpace(r.Provenance)}
	desc, err := s.initialDescription(identity.ID, r.Description, r.Provenance, now)
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	credential := PeerCredential{CredentialID: uuid.NewString(), PeerID: identity.ID, CreatedAt: now}
	if r.Passphrase != "" {
		credential.Method = CredentialPassphrase
		credential.Secret, err = HashPassphrase(r.Passphrase)
	} else {
		credential.Method = CredentialTOTP
		var seed []byte
		seed, err = NormalizeTOTPSecret(r.TOTPSecret)
		if err == nil {
			credential.Secret, err = sealCredential(s.credentialKey, seed)
		}
	}
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	event := s.newPrimaryEvent(PrimaryEstablish, ActorPeer, identity.ID, identity.ID, "", AssuranceReverified, "initial-installation-bootstrap")
	state, err = store.BootstrapPrimary(ctx, s.dollID, identity, binding, rel, desc, credential, event)
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	return BootstrapPrimaryResult{PeerID: identity.ID, CredentialID: credential.CredentialID, State: state}, nil
}
