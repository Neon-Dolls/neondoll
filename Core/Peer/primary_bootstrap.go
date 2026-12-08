package peer

import (
	"context"
	"github.com/google/uuid"
	"strings"
)

type bootstrapStore interface {
	BootstrapPrimary(context.Context, string, ID, PeerCredential, PrimaryEvent) (PrimaryState, error)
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
	resolution, err := s.ResolveEvidenceID(ctx, r.EvidenceID)
	if err != nil || resolution.Status != ResolutionVerified || resolution.Binding == nil {
		return BootstrapPrimaryResult{}, ErrInsufficientAssurance
	}
	relationship, _, err := s.Relationship(ctx, resolution.PeerID)
	if err != nil || !relationship.Active() {
		return BootstrapPrimaryResult{}, ErrRelationshipEnded
	}
	now := s.clock().UTC()
	credential := PeerCredential{CredentialID: uuid.NewString(), PeerID: resolution.PeerID, CreatedAt: now}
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
	event := s.newPrimaryEvent(PrimaryEstablish, ActorPeer, resolution.PeerID, resolution.PeerID, "", AssuranceReverified, "initial-installation-bootstrap:"+strings.TrimSpace(r.Provenance))
	state, err = store.BootstrapPrimary(ctx, s.dollID, resolution.PeerID, credential, event)
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	return BootstrapPrimaryResult{PeerID: resolution.PeerID, CredentialID: credential.CredentialID, State: state}, nil
}
