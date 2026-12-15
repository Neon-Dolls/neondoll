package sessionevent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/Core/Session"
)

type PermissionBridge struct {
	requests     *permissionrequest.Manager
	principals   externalidentity.PrincipalDirectory
	sessions     session.Service
	participants session.ParticipantService
	delivery     *Service
	resolution   permissionrequest.ResolutionHandler
	authority    PermissionDecisionAuthority
}

type PermissionDecisionAuthority interface {
	AuthorizePermissionDecision(context.Context, externalidentity.Principal) error
}

type PrimaryAllegiance interface {
	Primary(context.Context) (peer.PrimaryState, error)
}
type PrimaryAuthority struct{ allegiance PrimaryAllegiance }

func NewPrimaryAuthority(allegiance PrimaryAllegiance) PrimaryAuthority {
	return PrimaryAuthority{allegiance: allegiance}
}
func (a PrimaryAuthority) AuthorizePermissionDecision(ctx context.Context, principal externalidentity.Principal) error {
	if a.allegiance == nil {
		return permissionrequest.ErrUnauthorized
	}
	state, err := a.allegiance.Primary(ctx)
	if err != nil || state.PeerID == "" || externalidentity.PrincipalID(state.PeerID) != principal.ID {
		return permissionrequest.ErrUnauthorized
	}
	return nil
}

func (a PrimaryAuthority) ApprovePermissionForFuture(ctx context.Context, requestID string, expiresAt *time.Time) error {
	service, ok := a.allegiance.(interface {
		ApprovePermissionForFutureAuthenticated(context.Context, string, *time.Time) (peer.AuthorityDecision, error)
	})
	if !ok {
		return permissionrequest.ErrUnauthorized
	}
	_, err := service.ApprovePermissionForFutureAuthenticated(ctx, requestID, expiresAt)
	return err
}

func NewPermissionBridge(requests *permissionrequest.Manager, principals externalidentity.PrincipalDirectory, authority PermissionDecisionAuthority, sessions session.Service, participants session.ParticipantService, delivery *Service, resolution ...permissionrequest.ResolutionHandler) (*PermissionBridge, error) {
	if requests == nil || principals == nil || authority == nil || sessions == nil || participants == nil || delivery == nil {
		return nil, ErrInvalidEvent
	}
	if len(resolution) > 1 {
		return nil, ErrInvalidEvent
	}
	bridge := &PermissionBridge{requests: requests, principals: principals, authority: authority, sessions: sessions, participants: participants, delivery: delivery}
	if len(resolution) == 1 {
		bridge.resolution = resolution[0]
	}
	return bridge, nil
}

// Present emits a structured permission request to one active Session in
// which its original recipient Peer participates. Current Primary allegiance
// is checked independently and never rewrites that durable attribution.
func (b *PermissionBridge) Present(ctx context.Context, requestID permissionrequest.ID) (*Delivery, error) {
	request, err := b.requests.Get(ctx, requestID)
	if err != nil {
		return nil, err
	}
	if request.Status == permissionrequest.StatusExpired {
		return nil, permissionrequest.ErrExpired
	}
	if request.Status != permissionrequest.StatusPending {
		return nil, permissionrequest.ErrInvalidTransition
	}
	principal, err := b.principals.LookupPrincipal(ctx, externalidentity.PrincipalID(request.RecipientPeerID))
	if err != nil || b.authority.AuthorizePermissionDecision(ctx, principal) != nil {
		return nil, permissionrequest.ErrUnauthorized
	}
	if presentation, loadErr := b.delivery.store.LoadPermissionPresentation(ctx, string(requestID)); loadErr == nil {
		return b.delivery.RetryDelivery(ctx, presentation.DeliveryID)
	} else if !errors.Is(loadErr, ErrPresentationNotFound) {
		return nil, loadErr
	}
	bindings, err := b.participants.ListParticipantSessions(ctx, request.RecipientPeerID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(bindings, func(i, j int) bool { return string(bindings[i].SessionID) < string(bindings[j].SessionID) })
	var selected session.ID
	for _, binding := range bindings {
		candidate, lookupErr := b.sessions.Lookup(ctx, binding.SessionID)
		if lookupErr == nil && candidate.Status == session.StatusActive {
			if request.Correlation.SessionID == string(candidate.ID) {
				selected = candidate.ID
				break
			}
			if selected == "" {
				selected = candidate.ID
			}
		}
	}
	if selected == "" {
		return nil, ErrRecipientUnavailable
	}
	question := request.Question
	if question == "" {
		question = request.Action
	}
	payload := PermissionRequestedPayload{
		RequestID: string(request.ID), Question: question, Origin: string(request.Origin), ExpiresAt: request.ExpiresAt,
		Action:  ActionDetails{Action: request.Action, Capability: request.Capability, Operation: request.Operation, Arguments: request.Arguments},
		Choices: permissionChoices(request),
	}
	correlation := Correlation{RequestID: string(request.ID), TurnID: request.Correlation.TurnID,
		ToolCallID: request.Correlation.ToolCallID, CognitiveRunID: request.Correlation.CognitiveRunID}
	event, err := NewEvent(selected, TypePermissionRequested, payload, correlation, b.delivery.clock.Now())
	if err != nil {
		return nil, err
	}
	return b.delivery.EmitPermission(ctx, event, request.RecipientPeerID, string(request.ID))
}

func permissionChoices(request *permissionrequest.Request) []permissionrequest.Decision {
	choices := []permissionrequest.Decision{permissionrequest.DecisionDeny, permissionrequest.DecisionApprove}
	if request == nil || request.Capability == "" || request.Operation == "" {
		return choices
	}
	var arguments map[string]any
	if len(request.Arguments) == 0 || json.Unmarshal(request.Arguments, &arguments) != nil {
		return choices
	}
	scope, err := peer.CanonicalActionScope(request.Capability, request.Operation, arguments)
	if err != nil || peer.ValidateNonReservedAuthorityTarget(scope) != nil {
		return choices
	}
	return append(choices, permissionrequest.DecisionApproveFuture)
}

// Decide records one structured decision. When production supplies a
// resolution handler, the durable decision is immediately offered to that
// handler; claim semantics in PermissionRequest prevent repeated decisions
// from executing the action twice.
func (b *PermissionBridge) Decide(ctx context.Context, sessionID session.ID, acting externalidentity.Principal, payload PermissionDecidedPayload) (*permissionrequest.Request, error) {
	if err := b.principals.ValidatePrincipal(ctx, acting, peer.ScopeConversation, peer.AssuranceAccount); err != nil || b.authority.AuthorizePermissionDecision(ctx, acting) != nil {
		return nil, permissionrequest.ErrUnauthorized
	}
	bindings, err := b.participants.ListParticipants(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	bound := false
	for _, binding := range bindings {
		if binding.PrincipalID == string(acting.ID) {
			bound = true
			break
		}
	}
	if !bound {
		return nil, permissionrequest.ErrUnauthorized
	}
	presentation, err := b.delivery.store.LoadPermissionPresentation(ctx, payload.RequestID)
	if err != nil {
		return nil, permissionrequest.ErrUnauthorized
	}
	if presentation.SessionID != sessionID {
		return nil, permissionrequest.ErrUnauthorized
	}
	request, err := b.requests.Get(ctx, permissionrequest.ID(payload.RequestID))
	if err != nil {
		return nil, err
	}
	if request.Status == permissionrequest.StatusExpired {
		return nil, permissionrequest.ErrExpired
	}
	if request.RecipientPeerID != string(acting.ID) {
		return nil, permissionrequest.ErrUnauthorized
	}
	switch payload.Decision {
	case permissionrequest.DecisionApprove:
		resolved, resolveErr := b.requests.Approve(ctx, request.ID, string(acting.ID))
		if resolveErr == nil && b.resolution != nil {
			resolveErr = b.resolution.HandlePermissionResolution(ctx, resolved)
		}
		return resolved, resolveErr
	case permissionrequest.DecisionApproveFuture:
		reusable, ok := b.authority.(interface {
			ApprovePermissionForFuture(context.Context, string, *time.Time) error
		})
		if !ok {
			return nil, permissionrequest.ErrInvalidRequest
		}
		if resolveErr := reusable.ApprovePermissionForFuture(ctx, string(request.ID), payload.ExpiresAt); resolveErr != nil {
			return nil, resolveErr
		}
		resolved, resolveErr := b.requests.Get(ctx, request.ID)
		if resolveErr == nil && b.resolution != nil {
			resolveErr = b.resolution.HandlePermissionResolution(ctx, resolved)
		}
		return resolved, resolveErr
	case permissionrequest.DecisionDeny:
		resolved, resolveErr := b.requests.Deny(ctx, request.ID, string(acting.ID))
		if resolveErr == nil && b.resolution != nil {
			resolveErr = b.resolution.HandlePermissionResolution(ctx, resolved)
		}
		return resolved, resolveErr
	default:
		return nil, permissionrequest.ErrInvalidRequest
	}
}

func DecodePermissionDecision(event Event) (PermissionDecidedPayload, error) {
	if event.Type != TypePermissionDecided || event.Validate() != nil {
		return PermissionDecidedPayload{}, ErrInvalidEvent
	}
	var payload PermissionDecidedPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return PermissionDecidedPayload{}, ErrInvalidEvent
	}
	return payload, nil
}
