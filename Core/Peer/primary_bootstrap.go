package peer

import (
	"context"
	"github.com/google/uuid"
	"strings"
)

type bootstrapStore interface {
	BootstrapPrimary(context.Context, string, *Identity, *Binding, *Relationship, *RelationshipDescription, PeerCredential, PrimaryEvent) (PrimaryState, error)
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
	evidence, err := s.store.LoadPeerEvidence(ctx, s.dollID, r.EvidenceID)
	if err != nil || evidence.Method != EvidenceMethodGatewayAccount || evidence.AuthenticatedAt.After(now) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(now) {
		return BootstrapPrimaryResult{}, ErrInsufficientAssurance
	}
	resolution, known, err := s.resolveRecognitionEvidence(ctx, evidence)
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	var identity *Identity
	var binding *Binding
	var relationship *Relationship
	var description *RelationshipDescription
	peerID := resolution.PeerID
	if known {
		binding = resolution.Binding
		current, _, relationshipErr := s.Relationship(ctx, peerID)
		if relationshipErr != nil || !current.Active() {
			return BootstrapPrimaryResult{}, ErrRelationshipEnded
		}
	} else {
		created := Identity{SchemaVersion: SchemaVersion, ID: ID(uuid.NewString()), CreatedAt: now}
		createdBinding, bindingErr := s.bindingFromEvidence(ctx, BindingRequest{BindingID: uuid.NewString(), PeerID: created.ID, EvidenceID: evidence.EvidenceID, DisplayName: r.DisplayName}, VerificationMethodRecognition)
		if bindingErr != nil {
			return BootstrapPrimaryResult{}, bindingErr
		}
		createdRelationship := Relationship{PeerID: created.ID, StateRevision: 1, RecognizedAt: now, Provenance: recognitionProvenance(r.Provenance, evidence.EvidenceID)}
		createdDescription, descriptionErr := s.initialDescription(created.ID, r.Description, r.Provenance, now)
		if descriptionErr != nil {
			return BootstrapPrimaryResult{}, descriptionErr
		}
		identity, binding, relationship, description = &created, &createdBinding, &createdRelationship, createdDescription
		peerID = created.ID
	}
	credential := PeerCredential{CredentialID: uuid.NewString(), PeerID: peerID, CreatedAt: now}
	if r.Passphrase != "" {
		credential.Method = CredentialPassphrase
		credential.Secret, err = HashPassphrase(r.Passphrase)
	} else {
		credential.Method = CredentialTOTP
		var seed []byte
		seed, err = NormalizeTOTPSecret(r.TOTPSecret)
		if err == nil {
			credential.Fingerprint = totpFingerprint(s.credentialKey, seed)
			credential.Secret, err = sealCredential(s.credentialKey, seed)
		}
	}
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	event := s.newPrimaryEvent(PrimaryEstablish, ActorPeer, peerID, peerID, "", AssuranceReverified, "initial-installation-bootstrap:"+strings.TrimSpace(r.Provenance))
	state, err = store.BootstrapPrimary(ctx, s.dollID, identity, binding, relationship, description, credential, event)
	if err != nil {
		return BootstrapPrimaryResult{}, err
	}
	return BootstrapPrimaryResult{PeerID: peerID, CredentialID: credential.CredentialID, State: state}, nil
}
