package peer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (s *Service) Recognize(ctx context.Context, request RecognitionRequest) (Identity, Relationship, *RelationshipDescription, error) {
	if s == nil || strings.TrimSpace(request.EvidenceID) == "" {
		return Identity{}, Relationship{}, nil, ErrInvalidRelationship
	}
	evidence, err := s.store.LoadPeerEvidence(ctx, s.dollID, request.EvidenceID)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	now := s.clock().UTC()
	if evidence.Method != EvidenceMethodGatewayAccount || evidence.AuthenticatedAt.After(now) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(now) {
		return Identity{}, Relationship{}, nil, ErrInsufficientAssurance
	}
	if existing, resolveErr := s.store.ResolvePeerBinding(ctx, s.dollID, evidence); resolveErr == nil {
		identity, loadErr := s.store.LoadPeerIdentity(ctx, s.dollID, existing.PeerID)
		if loadErr != nil {
			return Identity{}, Relationship{}, nil, loadErr
		}
		relationship, previousDescription, relationshipErr := s.store.LoadPeerRelationship(ctx, s.dollID, existing.PeerID)
		if relationshipErr == nil && relationship.Active() {
			return identity, relationship, previousDescription, nil
		}
		if relationshipErr != nil && !errors.Is(relationshipErr, ErrRelationshipNotFound) {
			return Identity{}, Relationship{}, nil, relationshipErr
		}
		relationship = Relationship{PeerID: existing.PeerID, RecognizedAt: now, Provenance: recognitionProvenance(request.Provenance, evidence.EvidenceID)}
		description, err := s.initialDescription(existing.PeerID, request.InitialDescription, request.Provenance, now)
		if err != nil {
			return Identity{}, Relationship{}, nil, err
		}
		if description != nil && previousDescription != nil {
			description.Revision = previousDescription.Revision + 1
		}
		if err = s.store.EstablishPeerRelationship(ctx, s.dollID, relationship, description); err != nil {
			return Identity{}, Relationship{}, nil, err
		}
		relationship, description, err = s.store.LoadPeerRelationship(ctx, s.dollID, existing.PeerID)
		return identity, relationship, description, err
	} else if !errors.Is(resolveErr, ErrIdentityNotFound) {
		return Identity{}, Relationship{}, nil, resolveErr
	}

	identity := Identity{SchemaVersion: SchemaVersion, ID: ID(uuid.NewString()), CreatedAt: now}
	binding, err := s.bindingFromEvidence(ctx, BindingRequest{BindingID: uuid.NewString(), PeerID: identity.ID, EvidenceID: evidence.EvidenceID, DisplayName: request.DisplayName}, VerificationMethodRecognition)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	relationship := Relationship{PeerID: identity.ID, RecognizedAt: now, Provenance: recognitionProvenance(request.Provenance, evidence.EvidenceID)}
	description, err := s.initialDescription(identity.ID, request.InitialDescription, request.Provenance, now)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	if err = s.store.RecognizePeer(ctx, s.dollID, identity, binding, relationship, description); err != nil {
		if errors.Is(err, ErrBindingConflict) {
			if existing, resolveErr := s.store.ResolvePeerBinding(ctx, s.dollID, evidence); resolveErr == nil {
				identity, loadErr := s.store.LoadPeerIdentity(ctx, s.dollID, existing.PeerID)
				if loadErr == nil {
					relationship, description, loadErr := s.store.LoadPeerRelationship(ctx, s.dollID, existing.PeerID)
					return identity, relationship, description, loadErr
				}
			}
		}
		return Identity{}, Relationship{}, nil, err
	}
	return identity, relationship, description, nil
}

func recognitionProvenance(provenance, evidenceID string) string {
	if value := strings.TrimSpace(provenance); value != "" {
		return value
	}
	return "doll-recognition:" + evidenceID
}

func (s *Service) initialDescription(id ID, content, provenance string, now time.Time) (*RelationshipDescription, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, nil
	}
	if EstimatedRelationshipTokens(content) > s.maxRelationshipTokens {
		return nil, ErrRelationshipTooLarge
	}
	description := &RelationshipDescription{SchemaVersion: SchemaVersion, PeerID: id, Revision: 1, Content: content, UpdatedAt: now, AuthoredBy: "doll", Provenance: recognitionProvenance(provenance, "initial")}
	if err := description.Validate(); err != nil {
		return nil, err
	}
	return description, nil
}

func (s *Service) Relationships(ctx context.Context, offset, limit int) ([]Relationship, error) {
	if s == nil || offset < 0 || limit <= 0 || limit > 100 {
		return nil, ErrInvalidRelationship
	}
	return s.store.ListPeerRelationships(ctx, s.dollID, offset, limit)
}

func (s *Service) Relationship(ctx context.Context, id ID) (Relationship, *RelationshipDescription, error) {
	if s == nil || !validID(id) {
		return Relationship{}, nil, ErrInvalidRelationship
	}
	return s.store.LoadPeerRelationship(ctx, s.dollID, id)
}

func (s *Service) ReviseRelationship(ctx context.Context, request RelationshipRevisionRequest) (RelationshipDescription, error) {
	if s == nil || !validID(request.PeerID) || strings.TrimSpace(request.Content) == "" {
		return RelationshipDescription{}, ErrInvalidRelationship
	}
	content := strings.TrimSpace(request.Content)
	if EstimatedRelationshipTokens(content) > s.maxRelationshipTokens {
		return RelationshipDescription{}, ErrRelationshipTooLarge
	}
	next := RelationshipDescription{SchemaVersion: SchemaVersion, PeerID: request.PeerID, Revision: request.ExpectedRevision + 1, Content: content, UpdatedAt: s.clock().UTC(), AuthoredBy: "doll", Provenance: strings.TrimSpace(request.Provenance)}
	if next.Provenance == "" {
		next.Provenance = "doll-cognition"
	}
	if err := next.Validate(); err != nil {
		return RelationshipDescription{}, err
	}
	replaced, err := s.store.ReplacePeerRelationshipDescription(ctx, s.dollID, request.PeerID, request.ExpectedRevision, next)
	if err != nil {
		return RelationshipDescription{}, err
	}
	if !replaced {
		return RelationshipDescription{}, ErrStaleRelationship
	}
	return next, nil
}

func (s *Service) EndRelationship(ctx context.Context, id ID, expectedRevision uint64) error {
	if s == nil || !validID(id) {
		return ErrInvalidRelationship
	}
	if s.isProtected(id) {
		return ErrProtectedIdentity
	}
	changed, err := s.store.EndPeerRelationship(ctx, s.dollID, id, expectedRevision, s.clock().UTC())
	if err != nil {
		return err
	}
	if !changed {
		return ErrStaleRelationship
	}
	return nil
}

func (s *Service) MaxRelationshipTokens() int { return s.maxRelationshipTokens }
