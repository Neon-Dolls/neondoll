package peer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (s *Service) Recognize(ctx context.Context, request RecognitionRequest) (Identity, Relationship, *RelationshipDescription, error) {
	hasEvidence, hasPeer := strings.TrimSpace(request.EvidenceID) != "", validID(request.PeerID)
	if s == nil || hasEvidence == hasPeer {
		return Identity{}, Relationship{}, nil, ErrInvalidRelationship
	}
	if hasPeer {
		return s.recognizeExistingPeer(ctx, request)
	}
	evidence, err := s.store.LoadPeerEvidence(ctx, s.dollID, request.EvidenceID)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	now := s.clock().UTC()
	if evidence.Method != EvidenceMethodGatewayAccount || evidence.AuthenticatedAt.After(now) || evidence.FreshUntil == nil || !evidence.FreshUntil.After(now) {
		return Identity{}, Relationship{}, nil, ErrInsufficientAssurance
	}
	resolution, known, resolveErr := s.resolveRecognitionEvidence(ctx, evidence)
	if resolveErr != nil {
		return Identity{}, Relationship{}, nil, resolveErr
	}
	if known {
		identity, loadErr := s.store.LoadPeerIdentity(ctx, s.dollID, resolution.PeerID)
		if loadErr != nil {
			return Identity{}, Relationship{}, nil, loadErr
		}
		relationship, description, relationshipErr := s.store.LoadPeerRelationship(ctx, s.dollID, resolution.PeerID)
		if relationshipErr == nil && relationship.Active() {
			return identity, relationship, description, nil
		}
		if relationshipErr != nil && !errors.Is(relationshipErr, ErrRelationshipNotFound) {
			return Identity{}, Relationship{}, nil, relationshipErr
		}
		expected := uint64(0)
		if relationshipErr == nil {
			if request.ExpectedStateRevision == nil {
				return Identity{}, Relationship{}, nil, ErrStaleRelationship
			}
			expected = *request.ExpectedStateRevision
		}
		relationship = Relationship{PeerID: resolution.PeerID, RecognizedAt: now, Provenance: recognitionProvenance(request.Provenance, evidence.EvidenceID)}
		description, err = s.initialDescription(resolution.PeerID, request.InitialDescription, request.Provenance, now)
		if err != nil {
			return Identity{}, Relationship{}, nil, err
		}
		relationship, description, changed, err := s.store.EstablishPeerRelationship(ctx, s.dollID, relationship, description, expected)
		if err != nil {
			return Identity{}, Relationship{}, nil, err
		}
		if !changed {
			return Identity{}, Relationship{}, nil, ErrStaleRelationship
		}
		return identity, relationship, description, nil
	}

	identity := Identity{SchemaVersion: SchemaVersion, ID: ID(uuid.NewString()), CreatedAt: now}
	binding, err := s.bindingFromEvidence(ctx, BindingRequest{BindingID: uuid.NewString(), PeerID: identity.ID, EvidenceID: evidence.EvidenceID, DisplayName: request.DisplayName}, VerificationMethodRecognition)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	relationship := Relationship{PeerID: identity.ID, StateRevision: 1, RecognizedAt: now, Provenance: recognitionProvenance(request.Provenance, evidence.EvidenceID)}
	description, err := s.initialDescription(identity.ID, request.InitialDescription, request.Provenance, now)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	if err = s.store.RecognizePeer(ctx, s.dollID, identity, binding, relationship, description); err != nil {
		if errors.Is(err, ErrBindingConflict) {
			resolution, verified, resolutionErr := s.resolveRecognitionEvidence(ctx, evidence)
			if resolutionErr == nil && verified {
				identity, loadErr := s.store.LoadPeerIdentity(ctx, s.dollID, resolution.PeerID)
				if loadErr == nil {
					relationship, description, loadErr := s.store.LoadPeerRelationship(ctx, s.dollID, resolution.PeerID)
					return identity, relationship, description, loadErr
				}
			}
			if resolutionErr != nil {
				return Identity{}, Relationship{}, nil, resolutionErr
			}
		}
		return Identity{}, Relationship{}, nil, err
	}
	return identity, relationship, description, nil
}

func (s *Service) resolveRecognitionEvidence(ctx context.Context, evidence TransportEvidence) (Resolution, bool, error) {
	resolution, err := s.Resolve(ctx, evidence, ScopeConversation, AssuranceAccount)
	if err != nil {
		return Resolution{}, false, err
	}
	if resolution.Status == ResolutionVerified {
		return resolution, true, nil
	}
	if _, associationErr := s.store.LoadPeerBindingAssociation(ctx, s.dollID, evidence); associationErr == nil {
		// A concurrent recognition may have committed between the verified
		// lookup above and this association lookup. Re-run the complete
		// resolution check: association existence alone never establishes
		// freshness, scope, assurance, or revocation status.
		resolution, err = s.Resolve(ctx, evidence, ScopeConversation, AssuranceAccount)
		if err != nil {
			return Resolution{}, false, err
		}
		if resolution.Status == ResolutionVerified {
			return resolution, true, nil
		}
		return Resolution{}, false, ErrInsufficientAssurance
	} else if !errors.Is(associationErr, ErrIdentityNotFound) {
		return Resolution{}, false, associationErr
	}
	return resolution, false, nil
}

func (s *Service) ResolveEvidenceID(ctx context.Context, evidenceID string) (Resolution, error) {
	evidence, err := s.store.LoadPeerEvidence(ctx, s.dollID, evidenceID)
	if err != nil {
		return Resolution{}, err
	}
	return s.Resolve(ctx, evidence, ScopeConversation, AssuranceAccount)
}

func (s *Service) recognizeExistingPeer(ctx context.Context, request RecognitionRequest) (Identity, Relationship, *RelationshipDescription, error) {
	if request.ExpectedStateRevision == nil {
		return Identity{}, Relationship{}, nil, ErrInvalidRelationship
	}
	identity, err := s.store.LoadPeerIdentity(ctx, s.dollID, request.PeerID)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	current, description, relationshipErr := s.store.LoadPeerRelationship(ctx, s.dollID, request.PeerID)
	if relationshipErr == nil && current.Active() {
		return identity, current, description, nil
	}
	if relationshipErr != nil && !errors.Is(relationshipErr, ErrRelationshipNotFound) {
		return Identity{}, Relationship{}, nil, relationshipErr
	}
	now := s.clock().UTC()
	proposed := Relationship{PeerID: request.PeerID, RecognizedAt: now, Provenance: recognitionProvenance(request.Provenance, "canonical-peer")}
	replacement, err := s.initialDescription(request.PeerID, request.InitialDescription, request.Provenance, now)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	relationship, description, changed, err := s.store.EstablishPeerRelationship(ctx, s.dollID, proposed, replacement, *request.ExpectedStateRevision)
	if err != nil {
		return Identity{}, Relationship{}, nil, err
	}
	if !changed {
		return Identity{}, Relationship{}, nil, ErrStaleRelationship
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

func (s *Service) Relationships(ctx context.Context, query RelationshipQuery) ([]RelationshipSummary, error) {
	if s == nil || query.Offset < 0 || query.Limit <= 0 || query.Limit > 100 || len(strings.TrimSpace(query.Text)) > 200 {
		return nil, ErrInvalidRelationship
	}
	return s.store.ListPeerRelationships(ctx, s.dollID, query)
}

func (s *Service) Relationship(ctx context.Context, id ID) (Relationship, *RelationshipDescription, error) {
	if s == nil || !validID(id) {
		return Relationship{}, nil, ErrInvalidRelationship
	}
	return s.store.LoadPeerRelationship(ctx, s.dollID, id)
}

func (s *Service) ReviseRelationship(ctx context.Context, request RelationshipRevisionRequest) (Relationship, RelationshipDescription, error) {
	if s == nil || !validID(request.PeerID) || strings.TrimSpace(request.Content) == "" {
		return Relationship{}, RelationshipDescription{}, ErrInvalidRelationship
	}
	content := strings.TrimSpace(request.Content)
	if EstimatedRelationshipTokens(content) > s.maxRelationshipTokens {
		return Relationship{}, RelationshipDescription{}, ErrRelationshipTooLarge
	}
	next := RelationshipDescription{SchemaVersion: SchemaVersion, PeerID: request.PeerID, Revision: 1, Content: content, UpdatedAt: s.clock().UTC(), AuthoredBy: "doll", Provenance: strings.TrimSpace(request.Provenance)}
	if next.Provenance == "" {
		next.Provenance = "doll-cognition"
	}
	if err := next.Validate(); err != nil {
		return Relationship{}, RelationshipDescription{}, err
	}
	relationship, next, replaced, err := s.store.ReplacePeerRelationshipDescription(ctx, s.dollID, request.PeerID, request.ExpectedStateRevision, next)
	if err != nil {
		return Relationship{}, RelationshipDescription{}, err
	}
	if !replaced {
		return Relationship{}, RelationshipDescription{}, ErrStaleRelationship
	}
	return relationship, next, nil
}

func (s *Service) EndRelationship(ctx context.Context, id ID, expectedRevision uint64) (Relationship, error) {
	if s == nil || !validID(id) {
		return Relationship{}, ErrInvalidRelationship
	}
	relationship, changed, err := s.store.EndPeerRelationship(ctx, s.dollID, id, expectedRevision, s.clock().UTC())
	if err != nil {
		return Relationship{}, err
	}
	if !changed {
		return Relationship{}, ErrStaleRelationship
	}
	return relationship, nil
}

func (s *Service) MaxRelationshipTokens() int { return s.maxRelationshipTokens }
