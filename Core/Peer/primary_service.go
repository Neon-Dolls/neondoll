package peer

import (
	"context"
	"strings"

	"github.com/google/uuid"
)

// VerifiedPrimaryActor is produced by a trusted authentication boundary. It
// keeps the authenticated actor distinct from the logical Primary identity.
// M7.3a deliberately does not expose a production ceremony that creates it.
type VerifiedPrimaryActor struct {
	AuthenticatedPeerID ID
	LogicalPeerID       ID
	Assurance           Assurance
	Provenance          string
}

func (a VerifiedPrimaryActor) validate(required Assurance) error {
	if !validID(a.AuthenticatedPeerID) || !validID(a.LogicalPeerID) || strings.TrimSpace(a.Provenance) == "" {
		return ErrInvalidRelationship
	}
	return RequireAssurance(a.Assurance, operationForAssurance(required))
}

// operationForAssurance maps the two supported Primary actor thresholds onto
// the existing assurance contract without introducing another policy model.
func operationForAssurance(required Assurance) OperationClass {
	if required == AssuranceReverified {
		return OperationPrimaryPeerChange
	}
	return OperationRoutineConversation
}

func (s *Service) Primary(ctx context.Context) (PrimaryState, error) {
	if s == nil {
		return PrimaryState{}, ErrInvalidRelationship
	}
	return s.store.LoadPrimaryState(ctx, s.dollID)
}

func (s *Service) PrimaryEvents(ctx context.Context) ([]PrimaryEvent, error) {
	if s == nil {
		return nil, ErrInvalidRelationship
	}
	return s.store.ListPrimaryEvents(ctx, s.dollID)
}

func (s *Service) EstablishPrimary(ctx context.Context, actor VerifiedPrimaryActor, target ID, expectedLastEventID string) (PrimaryState, error) {
	if !validID(target) || actor.LogicalPeerID != target {
		return PrimaryState{}, ErrInvalidRelationship
	}
	if err := actor.validate(AssuranceReverified); err != nil {
		return PrimaryState{}, err
	}
	return s.applyPrimary(ctx, PrimaryEstablish, actor, target, "", expectedLastEventID)
}

func (s *Service) AffirmPrimary(ctx context.Context, actor VerifiedPrimaryActor, expectedLastEventID string) (PrimaryState, error) {
	if err := actor.validate(AssuranceAccount); err != nil {
		return PrimaryState{}, err
	}
	return s.applyPrimary(ctx, PrimaryAffirm, actor, actor.LogicalPeerID, "", expectedLastEventID)
}

func (s *Service) RequestPrimaryRelease(ctx context.Context, expectedLastEventID, provenance string) (PrimaryState, error) {
	state, err := s.Primary(ctx)
	if err != nil {
		return PrimaryState{}, err
	}
	if state.PeerID == "" {
		return PrimaryState{}, ErrPrimaryNotFound
	}
	event := s.newPrimaryEvent(PrimaryReleaseRequest, ActorDoll, "", state.PeerID, "", AssuranceNone, provenance)
	return s.store.ApplyPrimaryEvent(ctx, s.dollID, event, expectedLastEventID)
}

func (s *Service) GrantPrimaryRelease(ctx context.Context, actor VerifiedPrimaryActor, expectedLastEventID string) (PrimaryState, error) {
	if err := actor.validate(AssuranceReverified); err != nil {
		return PrimaryState{}, err
	}
	return s.applyPrimary(ctx, PrimaryReleaseGrant, actor, actor.LogicalPeerID, "", expectedLastEventID)
}

func (s *Service) TransferPrimary(ctx context.Context, actor VerifiedPrimaryActor, target ID, expectedLastEventID string) (PrimaryState, error) {
	if !validID(target) || actor.LogicalPeerID == target {
		return PrimaryState{}, ErrInvalidRelationship
	}
	if err := actor.validate(AssuranceReverified); err != nil {
		return PrimaryState{}, err
	}
	return s.applyPrimary(ctx, PrimaryTransfer, actor, actor.LogicalPeerID, target, expectedLastEventID)
}

func (s *Service) applyPrimary(ctx context.Context, kind PrimaryEventType, actor VerifiedPrimaryActor, primary, target ID, expected string) (PrimaryState, error) {
	if s == nil {
		return PrimaryState{}, ErrInvalidRelationship
	}
	event := s.newPrimaryEvent(kind, ActorPeer, actor.AuthenticatedPeerID, primary, target, actor.Assurance, actor.Provenance)
	if err := event.ValidateRepresentation(IndividualPrimaryRepresentation{}); err != nil {
		return PrimaryState{}, err
	}
	return s.store.ApplyPrimaryEvent(ctx, s.dollID, event, expected)
}

func (s *Service) newPrimaryEvent(kind PrimaryEventType, actorKind ActorKind, actorPeerID, primary, target ID, assurance Assurance, provenance string) PrimaryEvent {
	id := uuid.NewString()
	return PrimaryEvent{SchemaVersion: SchemaVersion, EventID: id, Type: kind, At: s.clock().UTC(), TieBreaker: id, ActorKind: actorKind, ActorPeerID: actorPeerID, PeerID: primary, TargetPeerID: target, Assurance: assurance, Provenance: strings.TrimSpace(provenance)}
}
