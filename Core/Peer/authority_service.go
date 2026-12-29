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
	AppendOrdinaryAuthorityDecision(context.Context, string, AuthorityDecision, InteractionAttributionSnapshot) (AuthorityDecision, error)
	AppendPrimaryDelegationEvent(context.Context, string, DelegationEvent, string, InteractionAttributionSnapshot, CredentialAuthorization) (DelegationEvent, error)
	ListAuthorityDecisions(context.Context, string) ([]AuthorityDecision, error)
	ListAuthorityDelegationEvents(context.Context, string) ([]DelegationEvent, error)
	LoadAuthorityStateAt(context.Context, string, time.Time) ([]AuthorityDecision, []Delegation, []ApprovalConsumption, time.Time, error)
	AppendPermissionReusableAuthority(context.Context, string, string, *time.Time, string, InteractionAttributionSnapshot, time.Time) (AuthorityDecision, error)
}

type pendingAuthorityStore interface {
	PendingAuthorityVerification(context.Context, string, AuthoritySubject, ActionScope, time.Time) ([]string, error)
}

type importedAuthorityResolutionStore interface {
	ListPendingImportedAuthority(context.Context, string) ([]AuthorityDecision, error)
	ResolvePendingImportedAuthority(context.Context, string, string, string, string, string, InteractionAttributionSnapshot, time.Time) error
}

func (s *Service) PendingImportedAuthority(ctx context.Context) ([]AuthorityDecision, error) {
	store, ok := s.store.(importedAuthorityResolutionStore)
	if s == nil || !ok {
		return nil, ErrInvalidDecision
	}
	return store.ListPendingImportedAuthority(ctx, s.dollID)
}

// ResolveImportedAuthorityAuthenticated records an explicit destination trust
// decision. "dismiss" leaves no active decision; "supersede" requires the
// authenticated Primary to have already issued a destination decision for the
// exact imported scope. Imported grants are never activated in place.
func (s *Service) ResolveImportedAuthorityAuthenticated(ctx context.Context, recordID, resolution, resolutionDecisionID string) error {
	store, ok := s.store.(importedAuthorityResolutionStore)
	if s == nil || !ok {
		return ErrInvalidDecision
	}
	actor, err := s.authenticatedCredentialActor(ctx)
	if err != nil {
		return err
	}
	state, err := s.Primary(ctx)
	if err != nil || state.PeerID == "" || state.PeerID != actor.PeerID {
		return ErrInsufficientAssurance
	}
	return store.ResolvePendingImportedAuthority(ctx, s.dollID, strings.TrimSpace(recordID), strings.TrimSpace(resolution), strings.TrimSpace(resolutionDecisionID), state.LastEventID, actor, s.clock().UTC())
}

func PermissionReusableDecisionID(requestID string) string {
	return "permission-reusable:" + strings.TrimSpace(requestID)
}

// ApprovePermissionForFutureAuthenticated atomically resolves the persisted
// permission request and appends its exact-scope reusable Primary grant.
func (s *Service) ApprovePermissionForFutureAuthenticated(ctx context.Context, requestID string, expiresAt *time.Time) (AuthorityDecision, error) {
	store, ok := s.store.(authorityStore)
	if s == nil || !ok || strings.TrimSpace(requestID) == "" {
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
	return store.AppendPermissionReusableAuthority(ctx, s.dollID, requestID, expiresAt, state.LastEventID, actor, s.clock().UTC())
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

type DelegationRequest struct {
	GranteePeerID ID
	Action        ActionScope
	ExpiresAt     *time.Time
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
	if request.Effect != EffectRevoke {
		if err = ValidateNonReservedAuthorityTarget(action); err != nil {
			return AuthorityDecision{}, err
		}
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

// IssueAuthorityAuthenticated derives the issuer role from canonical current
// allegiance. Primary decisions use the M8.1 path; ordinary decisions are
// transactionally constrained by an active exact-scope delegation.
func (s *Service) IssueAuthorityAuthenticated(ctx context.Context, request PrimaryAuthorityRequest) (AuthorityDecision, error) {
	actor, err := s.authenticatedCredentialActor(ctx)
	if err != nil {
		return AuthorityDecision{}, err
	}
	state, err := s.Primary(ctx)
	if err != nil {
		return AuthorityDecision{}, err
	}
	if state.PeerID == actor.PeerID {
		return s.IssuePrimaryAuthorityAuthenticated(ctx, request)
	}
	store, ok := s.store.(authorityStore)
	if !ok {
		return AuthorityDecision{}, ErrInvalidDecision
	}
	action := ActionScope{Capability: strings.TrimSpace(request.Action.Capability), Operation: strings.TrimSpace(request.Action.Operation), Resource: strings.TrimSpace(request.Action.Resource)}
	if request.Effect == EffectRevoke {
		records, listErr := store.ListAuthorityDecisions(ctx, s.dollID)
		if listErr != nil {
			return AuthorityDecision{}, listErr
		}
		found := false
		for _, record := range records {
			if record.DecisionID == request.RevokesDecisionID {
				if record.IssuerRoleAtIssue != IssuerPeer || record.IssuerPeerID != actor.PeerID {
					return AuthorityDecision{}, ErrInsufficientAssurance
				}
				action, found = record.Action, true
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
	if request.Effect != EffectRevoke {
		if err = ValidateNonReservedAuthorityTarget(action); err != nil {
			return AuthorityDecision{}, err
		}
	}
	now, id := s.clock().UTC(), uuid.NewString()
	decision := AuthorityDecision{SchemaVersion: SchemaVersion, DecisionID: id, IssuerPeerID: actor.PeerID, IssuerRoleAtIssue: IssuerPeer,
		Subject: AuthoritySubject{DollID: s.dollID}, Action: action, Effect: request.Effect,
		RevokesDecisionID: strings.TrimSpace(request.RevokesDecisionID), IssuedAt: now, ExpiresAt: request.ExpiresAt, TieBreaker: id,
		Provenance: "authenticated-delegate:" + actor.EvidenceID + ":binding:" + actor.BindingID, Assurance: AssuranceAccount}
	if request.Effect == EffectAllow {
		decision.Use = GrantReusable
	}
	if err = decision.Validate(); err != nil {
		return AuthorityDecision{}, err
	}
	return store.AppendOrdinaryAuthorityDecision(ctx, s.dollID, decision, actor)
}

func (s *Service) GrantDelegationAuthenticated(ctx context.Context, request DelegationRequest, credential string) (DelegationEvent, error) {
	if !validID(request.GranteePeerID) {
		return DelegationEvent{}, ErrInvalidDecision
	}
	return s.changeDelegationAuthenticated(ctx, DelegationGranted, "", request, credential)
}

func (s *Service) RevokeDelegationAuthenticated(ctx context.Context, delegationID, credential string) (DelegationEvent, error) {
	store, ok := s.store.(authorityStore)
	if !ok {
		return DelegationEvent{}, ErrInvalidDecision
	}
	events, err := store.ListAuthorityDelegationEvents(ctx, s.dollID)
	if err != nil {
		return DelegationEvent{}, err
	}
	delegations, err := ReplayDelegations(events)
	if err != nil {
		return DelegationEvent{}, err
	}
	for _, value := range delegations {
		if value.DelegationID == delegationID && value.RevokedAt == nil {
			return s.changeDelegationAuthenticated(ctx, DelegationRevoked, delegationID, DelegationRequest{GranteePeerID: value.GranteePeerID, Action: value.Action}, credential)
		}
	}
	return DelegationEvent{}, fmt.Errorf("%w: unknown or inactive delegation", ErrInvalidDecision)
}

func (s *Service) changeDelegationAuthenticated(ctx context.Context, kind DelegationEventType, delegationID string, request DelegationRequest, credential string) (DelegationEvent, error) {
	store, ok := s.store.(authorityStore)
	if s == nil || !ok {
		return DelegationEvent{}, ErrInvalidDecision
	}
	actor, err := s.authenticatedCredentialActor(ctx)
	if err != nil {
		return DelegationEvent{}, err
	}
	state, err := s.Primary(ctx)
	if err != nil || state.PeerID == "" || state.PeerID != actor.PeerID {
		return DelegationEvent{}, ErrInsufficientAssurance
	}
	action := ActionScope{Capability: strings.TrimSpace(request.Action.Capability), Operation: strings.TrimSpace(request.Action.Operation), Resource: strings.TrimSpace(request.Action.Resource)}
	if err = ValidateEnforceableActionScope(action); err != nil {
		return DelegationEvent{}, err
	}
	if kind == DelegationGranted {
		if err = ValidateNonReservedAuthorityTarget(action); err != nil {
			return DelegationEvent{}, err
		}
	}
	verified, step, err := s.verifyCredential(ctx, actor.PeerID, credential)
	if err != nil {
		return DelegationEvent{}, err
	}
	now, eventID := s.clock().UTC(), uuid.NewString()
	if delegationID == "" {
		delegationID = uuid.NewString()
	}
	event := DelegationEvent{SchemaVersion: SchemaVersion, EventID: eventID, Type: kind, DelegationID: delegationID,
		GrantorPeerID: actor.PeerID, GranteePeerID: request.GranteePeerID, Subject: AuthoritySubject{DollID: s.dollID}, Action: action,
		At: now, ExpiresAt: request.ExpiresAt, TieBreaker: eventID, VerifiedAt: now, Assurance: AssuranceReverified,
		Provenance: "credential-verified-interaction:" + actor.EvidenceID + ":binding:" + actor.BindingID}
	if err = event.Validate(); err != nil {
		return DelegationEvent{}, err
	}
	auth := CredentialAuthorization{CredentialID: verified.CredentialID, CredentialSecret: verified.Secret, TOTPStep: step, Nonce: uuid.NewString(),
		Operation:    map[DelegationEventType]ProtectedOperation{DelegationGranted: OperationDelegationGrant, DelegationRevoked: OperationDelegationRevoke}[kind],
		TargetPeerID: request.GranteePeerID, ExpectedEventID: state.LastEventID, BindingID: actor.BindingID, EvidenceID: actor.EvidenceID,
		AuthenticatedAt: actor.AuthenticatedAt, ExpiresAt: now.Add(DefaultVerificationTTL)}
	return store.AppendPrimaryDelegationEvent(ctx, s.dollID, event, state.LastEventID, actor, auth)
}

func (s *Service) AuthorityDelegations(ctx context.Context) ([]Delegation, error) {
	store, ok := s.store.(authorityStore)
	if !ok {
		return nil, ErrInvalidDecision
	}
	events, err := store.ListAuthorityDelegationEvents(ctx, s.dollID)
	if err != nil {
		return nil, err
	}
	return ReplayDelegations(events)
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
	delegations, err := s.AuthorityDelegations(ctx)
	if err != nil {
		return AuthorityResult{}, err
	}
	return ReconcileAuthority(records, delegations, nil, query)
}

// ReconcileCurrent is the live execution boundary. Unlike portable replay,
// it uses a durable Core-owned high-water time so wall-clock rollback cannot
// make already committed records appear to be from the future.
func (s *Service) ReconcileCurrent(ctx context.Context, query AuthorityQuery) (AuthorityResult, error) {
	store, ok := s.store.(authorityStore)
	if s == nil || !ok {
		return AuthorityResult{}, ErrInvalidDecision
	}
	records, delegations, consumptions, effectiveAt, err := store.LoadAuthorityStateAt(ctx, s.dollID, s.clock().UTC())
	if err != nil {
		return AuthorityResult{}, err
	}
	query.Subject.DollID = s.dollID
	query.At = effectiveAt
	result, err := ReconcileAuthority(records, delegations, consumptions, query)
	if err != nil {
		return AuthorityResult{}, err
	}
	if pendingStore, supported := s.store.(pendingAuthorityStore); supported {
		pending, pendingErr := pendingStore.PendingAuthorityVerification(ctx, s.dollID, query.Subject, query.Action, effectiveAt)
		if pendingErr != nil {
			return AuthorityResult{}, pendingErr
		}
		if len(pending) > 0 && result.Effect != EffectiveProhibit {
			return AuthorityResult{Effect: EffectivePendingVerification, BasisDecisionID: pending[0]}, nil
		}
	}
	return result, nil
}
