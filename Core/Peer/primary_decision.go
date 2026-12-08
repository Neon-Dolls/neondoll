package peer

import (
	"context"

	"github.com/google/uuid"
)

type authenticatedPrimaryStore interface {
	ConsumeAuthenticatedPrimaryEvent(context.Context, string, PrimaryEvent, string, CredentialAuthorization) (PrimaryState, error)
}

// ExecutePrimaryDecisionAuthenticated verifies and commits one explicit
// decision carried by the exact authenticated conversational interaction.
func (s *Service) ExecutePrimaryDecisionAuthenticated(ctx context.Context, operation ProtectedOperation, target ID, expected, credentialValue string) (PrimaryState, error) {
	snapshot, err := s.authenticatedCredentialActor(ctx)
	if err != nil {
		return PrimaryState{}, err
	}
	state, err := s.Primary(ctx)
	if err != nil {
		return PrimaryState{}, err
	}
	if state.LastEventID != expected {
		return PrimaryState{}, ErrStalePrimary
	}
	var event PrimaryEvent
	switch operation {
	case OperationPrimaryEstablish:
		if state.PeerID != "" || target != "" {
			return PrimaryState{}, ErrInvalidRelationship
		}
		event = s.newPrimaryEvent(PrimaryEstablish, ActorPeer, snapshot.PeerID, snapshot.PeerID, "", AssuranceReverified, "peer-credential")
	case OperationPrimaryRelease:
		if state.PeerID != snapshot.PeerID || !state.ReleaseRequested || target != "" {
			return PrimaryState{}, ErrInvalidRelationship
		}
		event = s.newPrimaryEvent(PrimaryReleaseGrant, ActorPeer, snapshot.PeerID, snapshot.PeerID, "", AssuranceReverified, "peer-credential")
	case OperationPrimaryTransfer:
		if state.PeerID != snapshot.PeerID || !validID(target) || target == snapshot.PeerID {
			return PrimaryState{}, ErrInvalidRelationship
		}
		credentials, loadErr := s.Credentials(ctx, target)
		if loadErr != nil {
			return PrimaryState{}, loadErr
		}
		active := false
		for _, value := range credentials {
			active = active || value.RevokedAt == nil
		}
		if !active {
			return PrimaryState{}, ErrInvalidCredential
		}
		event = s.newPrimaryEvent(PrimaryTransfer, ActorPeer, snapshot.PeerID, snapshot.PeerID, target, AssuranceReverified, "peer-credential")
	default:
		return PrimaryState{}, ErrInvalidRelationship
	}
	credential, step, err := s.verifyCredential(ctx, snapshot.PeerID, credentialValue)
	if err != nil {
		return PrimaryState{}, err
	}
	event.Provenance = "peer-credential:" + credential.CredentialID
	now := s.clock().UTC()
	auth := CredentialAuthorization{CredentialID: credential.CredentialID, CredentialSecret: credential.Secret, TOTPStep: step, Nonce: uuid.NewString(), Operation: operation, TargetPeerID: target, ExpectedEventID: expected, ReleaseRequestID: state.ReleaseRequestEventID, BindingID: snapshot.BindingID, EvidenceID: snapshot.EvidenceID, AuthenticatedAt: snapshot.AuthenticatedAt, ExpiresAt: now.Add(DefaultVerificationTTL)}
	store, ok := s.store.(authenticatedPrimaryStore)
	if !ok {
		return PrimaryState{}, ErrInvalidRelationship
	}
	return store.ConsumeAuthenticatedPrimaryEvent(ctx, s.dollID, event, expected, auth)
}
