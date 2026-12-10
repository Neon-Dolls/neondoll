package peer

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

type authorityStore interface {
	AppendPrimaryAuthorityDecision(context.Context, string, AuthorityDecision, string, InteractionAttributionSnapshot) (AuthorityDecision, error)
	ListAuthorityDecisions(context.Context, string) ([]AuthorityDecision, error)
	LoadAuthorityDecisionsAt(context.Context, string, time.Time) ([]AuthorityDecision, time.Time, error)
}

// PrimaryAuthorityRequest contains only the decision content the authenticated
// Primary may choose. Core derives identity, role, assurance, time, ordering,
// and provenance from trusted runtime state.
type PrimaryAuthorityRequest struct {
	Effect            AuthorityEffect
	Action            ActionScope
	ExpiresAt         *time.Time
	RevokesDecisionID string
}

func (s *Service) IssuePrimaryAuthorityAuthenticated(ctx context.Context, request PrimaryAuthorityRequest) (AuthorityDecision, error) {
	store, ok := s.store.(authorityStore)
	if s == nil || !ok {
		return AuthorityDecision{}, ErrInvalidDecision
	}
	actor, err := s.authenticatedCredentialActor(ctx)
	if err != nil {
		return AuthorityDecision{}, err
	}
	state, err := s.Primary(ctx)
	if err != nil || state.PeerID == "" || state.PeerID != actor.PeerID {
		return AuthorityDecision{}, ErrInsufficientAssurance
	}
	now := s.clock().UTC()
	action := ActionScope{Capability: strings.TrimSpace(request.Action.Capability), Operation: strings.TrimSpace(request.Action.Operation), Resource: strings.TrimSpace(request.Action.Resource)}
	if request.Effect == EffectRevoke {
		records, listErr := store.ListAuthorityDecisions(ctx, s.dollID)
		if listErr != nil {
			return AuthorityDecision{}, listErr
		}
		found := false
		for _, record := range records {
			if record.DecisionID == request.RevokesDecisionID {
				action = record.Action
				found = true
				break
			}
		}
		if !found {
			return AuthorityDecision{}, fmt.Errorf("%w: unknown revocation target", ErrInvalidDecision)
		}
	}
	if err = ValidateEnforceableActionScope(action); err != nil {
		return AuthorityDecision{}, err
	}
	id := uuid.NewString()
	decision := AuthorityDecision{SchemaVersion: SchemaVersion, DecisionID: id, IssuerPeerID: actor.PeerID, IssuerRoleAtIssue: IssuerPrimaryPeer,
		Subject: AuthoritySubject{DollID: s.dollID}, Action: action, Effect: request.Effect, RevokesDecisionID: strings.TrimSpace(request.RevokesDecisionID),
		IssuedAt: now, ExpiresAt: request.ExpiresAt, TieBreaker: id, Provenance: "authenticated-interaction:" + actor.EvidenceID + ":binding:" + actor.BindingID, Assurance: AssuranceAccount}
	if request.Effect == EffectAllow {
		decision.Use = GrantReusable
	}
	if err = decision.Validate(); err != nil {
		return AuthorityDecision{}, err
	}
	decision, err = store.AppendPrimaryAuthorityDecision(ctx, s.dollID, decision, state.LastEventID, actor)
	if err != nil {
		return AuthorityDecision{}, err
	}
	return decision, nil
}

func (s *Service) AuthorityDecisions(ctx context.Context) ([]AuthorityDecision, error) {
	store, ok := s.store.(authorityStore)
	if s == nil || !ok {
		return nil, ErrInvalidDecision
	}
	return store.ListAuthorityDecisions(ctx, s.dollID)
}

func (s *Service) Reconcile(ctx context.Context, query AuthorityQuery) (AuthorityResult, error) {
	records, err := s.AuthorityDecisions(ctx)
	if err != nil {
		return AuthorityResult{}, err
	}
	query.Subject.DollID = s.dollID
	return ReconcileAuthority(records, nil, nil, query)
}

// ReconcileCurrent is the live execution boundary. Unlike portable replay,
// it uses a durable Core-owned high-water time so wall-clock rollback cannot
// make already committed records appear to be from the future.
func (s *Service) ReconcileCurrent(ctx context.Context, query AuthorityQuery) (AuthorityResult, error) {
	store, ok := s.store.(authorityStore)
	if s == nil || !ok {
		return AuthorityResult{}, ErrInvalidDecision
	}
	records, effectiveAt, err := store.LoadAuthorityDecisionsAt(ctx, s.dollID, s.clock().UTC())
	if err != nil {
		return AuthorityResult{}, err
	}
	query.Subject.DollID = s.dollID
	query.At = effectiveAt
	return ReconcileAuthority(records, nil, nil, query)
}
