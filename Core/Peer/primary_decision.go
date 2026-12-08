package peer

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"time"
)

var ErrPrimaryDecisionNotFound = errors.New("peer: primary decision not found")

type PrimaryDecision struct {
	DecisionID       string             `json:"decision_id"`
	DollID           string             `json:"doll_id"`
	PeerID           ID                 `json:"peer_id"`
	BindingID        string             `json:"binding_id"`
	EvidenceID       string             `json:"evidence_id"`
	AuthenticatedAt  time.Time          `json:"authenticated_at"`
	Operation        ProtectedOperation `json:"operation"`
	TargetPeerID     ID                 `json:"target_peer_id,omitempty"`
	ExpectedEventID  string             `json:"expected_event_id,omitempty"`
	ReleaseRequestID string             `json:"release_request_id,omitempty"`
	CreatedAt        time.Time          `json:"created_at"`
	ExpiresAt        time.Time          `json:"expires_at"`
	ConsumedAt       *time.Time         `json:"consumed_at,omitempty"`
}

type primaryDecisionStore interface {
	SavePrimaryDecision(context.Context, string, PrimaryDecision) error
	LoadPrimaryDecision(context.Context, string, string) (PrimaryDecision, error)
	ConsumePrimaryDecision(context.Context, string, PrimaryDecision, PrimaryEvent, CredentialAuthorization) (PrimaryState, error)
}

func (s *Service) PreparePrimaryDecision(ctx context.Context, operation ProtectedOperation, target ID, expected string) (PrimaryDecision, error) {
	attribution, ok := InteractionAttributionFromContext(ctx)
	if !ok {
		return PrimaryDecision{}, ErrInsufficientAssurance
	}
	snapshot := attribution.Snapshot()
	resolution, err := s.ResolveEvidenceID(ctx, snapshot.EvidenceID)
	if err != nil || resolution.Status != ResolutionVerified || resolution.PeerID != snapshot.PeerID || resolution.Binding == nil || resolution.Binding.BindingID != snapshot.BindingID || !resolution.Evidence.AuthenticatedAt.Equal(snapshot.AuthenticatedAt) {
		return PrimaryDecision{}, ErrInsufficientAssurance
	}
	state, err := s.Primary(ctx)
	if err != nil {
		return PrimaryDecision{}, err
	}
	if state.LastEventID != expected {
		return PrimaryDecision{}, ErrStalePrimary
	}
	switch operation {
	case OperationPrimaryEstablish:
		if state.PeerID != "" || target != "" {
			return PrimaryDecision{}, ErrInvalidRelationship
		}
	case OperationPrimaryRelease:
		if state.PeerID != snapshot.PeerID || !state.ReleaseRequested {
			return PrimaryDecision{}, ErrInvalidRelationship
		}
	case OperationPrimaryTransfer:
		if state.PeerID != snapshot.PeerID || !validID(target) || target == snapshot.PeerID {
			return PrimaryDecision{}, ErrInvalidRelationship
		}
		credentials, e := s.Credentials(ctx, target)
		if e != nil {
			return PrimaryDecision{}, e
		}
		active := false
		for _, c := range credentials {
			if c.RevokedAt == nil {
				active = true
			}
		}
		if !active {
			return PrimaryDecision{}, ErrInvalidCredential
		}
	default:
		return PrimaryDecision{}, ErrInvalidRelationship
	}
	now := s.clock().UTC()
	decision := PrimaryDecision{DecisionID: uuid.NewString(), DollID: s.dollID, PeerID: snapshot.PeerID, BindingID: snapshot.BindingID, EvidenceID: snapshot.EvidenceID, AuthenticatedAt: snapshot.AuthenticatedAt, Operation: operation, TargetPeerID: target, ExpectedEventID: expected, ReleaseRequestID: state.ReleaseRequestEventID, CreatedAt: now, ExpiresAt: now.Add(DefaultVerificationTTL)}
	store, ok := s.store.(primaryDecisionStore)
	if !ok {
		return PrimaryDecision{}, ErrInvalidRelationship
	}
	if err = store.SavePrimaryDecision(ctx, s.dollID, decision); err != nil {
		return PrimaryDecision{}, err
	}
	return decision, nil
}

func (s *Service) ConfirmPrimaryDecision(ctx context.Context, decisionID, credentialValue string) (PrimaryState, error) {
	store, ok := s.store.(primaryDecisionStore)
	if !ok {
		return PrimaryState{}, ErrInvalidRelationship
	}
	decision, err := store.LoadPrimaryDecision(ctx, s.dollID, decisionID)
	if err != nil {
		return PrimaryState{}, err
	}
	now := s.clock().UTC()
	if decision.ConsumedAt != nil || !decision.ExpiresAt.After(now) {
		return PrimaryState{}, ErrInvalidCredential
	}
	attribution, present := InteractionAttributionFromContext(ctx)
	if !present {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	snapshot := attribution.Snapshot()
	if snapshot.PeerID != decision.PeerID || snapshot.BindingID != decision.BindingID || snapshot.EvidenceID != decision.EvidenceID || !snapshot.AuthenticatedAt.Equal(decision.AuthenticatedAt) {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	resolution, err := s.ResolveEvidenceID(ctx, snapshot.EvidenceID)
	if err != nil || resolution.Status != ResolutionVerified || resolution.Binding == nil || resolution.Binding.BindingID != snapshot.BindingID || !resolution.Evidence.AuthenticatedAt.Equal(snapshot.AuthenticatedAt) {
		return PrimaryState{}, ErrInsufficientAssurance
	}
	credential, step, err := s.verifyCredential(ctx, decision.PeerID, credentialValue)
	if err != nil {
		return PrimaryState{}, err
	}
	var event PrimaryEvent
	switch decision.Operation {
	case OperationPrimaryEstablish:
		event = s.newPrimaryEvent(PrimaryEstablish, ActorPeer, decision.PeerID, decision.PeerID, "", AssuranceReverified, "peer-credential:"+credential.CredentialID)
	case OperationPrimaryRelease:
		event = s.newPrimaryEvent(PrimaryReleaseGrant, ActorPeer, decision.PeerID, decision.PeerID, "", AssuranceReverified, "peer-credential:"+credential.CredentialID)
	case OperationPrimaryTransfer:
		event = s.newPrimaryEvent(PrimaryTransfer, ActorPeer, decision.PeerID, decision.PeerID, decision.TargetPeerID, AssuranceReverified, "peer-credential:"+credential.CredentialID)
	default:
		return PrimaryState{}, ErrInvalidRelationship
	}
	auth := CredentialAuthorization{CredentialID: credential.CredentialID, CredentialSecret: credential.Secret, TOTPStep: step, Nonce: decision.DecisionID, Operation: decision.Operation, TargetPeerID: decision.TargetPeerID, ExpectedEventID: decision.ExpectedEventID, ReleaseRequestID: decision.ReleaseRequestID, BindingID: decision.BindingID, EvidenceID: decision.EvidenceID, AuthenticatedAt: decision.AuthenticatedAt, ExpiresAt: decision.ExpiresAt}
	return store.ConsumePrimaryDecision(ctx, s.dollID, decision, event, auth)
}
