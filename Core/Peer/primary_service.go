package peer

import (
	"context"
	"strings"

	"github.com/google/uuid"
)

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

func (s *Service) newPrimaryEvent(kind PrimaryEventType, actorKind ActorKind, actorPeerID, primary, target ID, assurance Assurance, provenance string) PrimaryEvent {
	id := uuid.NewString()
	return PrimaryEvent{SchemaVersion: SchemaVersion, EventID: id, Type: kind, At: s.clock().UTC(), TieBreaker: id, ActorKind: actorKind, ActorPeerID: actorPeerID, PeerID: primary, TargetPeerID: target, Assurance: assurance, Provenance: strings.TrimSpace(provenance)}
}
