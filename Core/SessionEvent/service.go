package sessionevent

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/google/uuid"
)

type Store interface {
	CreateDelivery(context.Context, *Delivery) error
	CreatePermissionDelivery(context.Context, *Delivery, PermissionPresentation) error
	UpdateDelivery(context.Context, string, DeliveryStatus, string, time.Time) (*Delivery, error)
	LoadDelivery(context.Context, string) (*Delivery, error)
	ListPendingDeliveries(context.Context) ([]*Delivery, error)
	LoadPermissionPresentation(context.Context, string) (*PermissionPresentation, error)
}

// Transport is implemented by the future Gateway host and interactive Body
// adapters. A stable Delivery ID permits transport-side deduplication.
type Transport interface {
	DeliverSessionEvent(context.Context, session.Owner, Delivery) error
}

type terminalDeliveryError struct{ error }

// TerminalDeliveryError marks an adapter error as non-retryable. Ordinary
// transport errors remain pending and are retried with the stable delivery ID.
func TerminalDeliveryError(err error) error {
	if err == nil {
		return nil
	}
	return terminalDeliveryError{error: err}
}

func (terminalDeliveryError) Terminal() bool  { return true }
func (e terminalDeliveryError) Unwrap() error { return e.error }

func isTerminalDeliveryError(err error) bool {
	var terminal interface{ Terminal() bool }
	return errors.As(err, &terminal) && terminal.Terminal()
}

type Clock interface{ Now() time.Time }
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type Service struct {
	store        Store
	sessions     session.Service
	participants session.TrustedParticipantService
	routes       externalidentity.PrincipalDirectory
	transport    Transport
	clock        Clock
}

func New(store Store, sessions session.Service, participants session.ParticipantService, transport Transport, routes externalidentity.PrincipalDirectory) (*Service, error) {
	return NewWithClock(store, sessions, participants, transport, routes, realClock{})
}

func NewWithClock(store Store, sessions session.Service, participants session.ParticipantService, transport Transport, routes externalidentity.PrincipalDirectory, clock Clock) (*Service, error) {
	trusted, ok := participants.(session.TrustedParticipantService)
	if store == nil || sessions == nil || !ok || transport == nil || routes == nil || clock == nil {
		return nil, ErrTransportUnavailable
	}
	return &Service{store: store, sessions: sessions, participants: trusted, transport: transport, routes: routes, clock: clock}, nil
}

func (s *Service) Emit(ctx context.Context, event Event, targetPrincipalID string) (*Delivery, error) {
	return s.emit(ctx, event, targetPrincipalID, "", nil)
}

func (s *Service) EmitToRoute(ctx context.Context, event Event, targetPrincipalID string, route *session.ParticipantSource) (*Delivery, error) {
	return s.emit(ctx, event, targetPrincipalID, "", route)
}

func (s *Service) EmitPermission(ctx context.Context, event Event, targetPrincipalID, requestID string) (*Delivery, error) {
	if strings.TrimSpace(requestID) == "" || event.Type != TypePermissionRequested || event.Correlation.RequestID != requestID {
		return nil, ErrInvalidEvent
	}
	return s.emit(ctx, event, targetPrincipalID, requestID, nil)
}

func (s *Service) emit(ctx context.Context, event Event, targetPrincipalID, requestID string, route *session.ParticipantSource) (*Delivery, error) {
	if err := event.Validate(); err != nil {
		return nil, err
	}
	resolved, err := s.sessions.Lookup(ctx, event.SessionID)
	if err != nil || resolved.Status != session.StatusActive {
		return nil, ErrSessionUnavailable
	}
	if targetPrincipalID != "" {
		var routeErr error
		if route == nil {
			route, routeErr = s.selectRoute(ctx, event.SessionID, resolved.Owner, targetPrincipalID)
		} else {
			routeErr = s.validateRoute(ctx, event.SessionID, resolved.Owner, targetPrincipalID, *route)
		}
		if routeErr != nil {
			return nil, ErrRecipientUnavailable
		}
	}
	now := s.clock.Now().UTC()
	if event.ID == "" {
		event.ID = uuid.NewString()
	}
	delivery := &Delivery{ID: uuid.NewString(), Event: event, TargetPrincipalID: targetPrincipalID, Owner: resolved.Owner,
		Route: route, Status: DeliveryPending, CreatedAt: now, UpdatedAt: now}
	var createErr error
	if requestID == "" {
		createErr = s.store.CreateDelivery(ctx, delivery)
	} else {
		createErr = s.store.CreatePermissionDelivery(ctx, delivery, PermissionPresentation{
			RequestID: requestID, SessionID: event.SessionID, DeliveryID: delivery.ID, CreatedAt: now,
		})
	}
	if createErr != nil {
		return nil, createErr
	}
	return s.attempt(ctx, delivery)
}

func (s *Service) RetryDelivery(ctx context.Context, id string) (*Delivery, error) {
	delivery, err := s.GetDelivery(ctx, id)
	if err != nil {
		return nil, err
	}
	if delivery.Status != DeliveryPending {
		return delivery, nil
	}
	return s.attempt(ctx, delivery)
}

func (s *Service) ReplayPending(ctx context.Context) ([]*Delivery, error) {
	return s.replayPending(ctx, false)
}

// ReplayPendingNonPermission replays ordinary Session events while leaving
// permission deliveries to PermissionBridge, which revalidates current
// allegiance before retrying an existing presentation.
func (s *Service) ReplayPendingNonPermission(ctx context.Context) ([]*Delivery, error) {
	return s.replayPending(ctx, true)
}

func (s *Service) replayPending(ctx context.Context, skipPermissions bool) ([]*Delivery, error) {
	pending, err := s.store.ListPendingDeliveries(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]*Delivery, 0, len(pending))
	for _, delivery := range pending {
		if skipPermissions && delivery.Event.Type == TypePermissionRequested {
			continue
		}
		updated, attemptErr := s.attempt(ctx, delivery)
		if attemptErr != nil && updated == nil {
			return nil, attemptErr
		}
		result = append(result, updated)
	}
	return result, nil
}

func (s *Service) GetDelivery(ctx context.Context, id string) (*Delivery, error) {
	if strings.TrimSpace(id) == "" {
		return nil, ErrInvalidEvent
	}
	return s.store.LoadDelivery(ctx, id)
}

func (s *Service) attempt(ctx context.Context, delivery *Delivery) (*Delivery, error) {
	resolved, err := s.sessions.Lookup(ctx, delivery.Event.SessionID)
	if err != nil || resolved.Status != session.StatusActive || resolved.Owner != delivery.Owner {
		updated, updateErr := s.store.UpdateDelivery(ctx, delivery.ID, DeliveryFailed, ErrSessionUnavailable.Error(), s.clock.Now().UTC())
		if updateErr != nil {
			return nil, updateErr
		}
		return updated, ErrSessionUnavailable
	}
	if delivery.TargetPrincipalID != "" {
		if delivery.Route == nil || s.validateRoute(ctx, delivery.Event.SessionID, delivery.Owner, delivery.TargetPrincipalID, *delivery.Route) != nil {
			return s.recordAttempt(ctx, delivery, ErrRecipientUnavailable, true)
		}
	}
	if err := s.transport.DeliverSessionEvent(ctx, delivery.Owner, *delivery); err != nil {
		return s.recordAttempt(ctx, delivery, err, isTerminalDeliveryError(err))
	}
	updated, err := s.store.UpdateDelivery(ctx, delivery.ID, DeliveryAccepted, "", s.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *Service) selectRoute(ctx context.Context, sessionID session.ID, owner session.Owner, principalID string) (*session.ParticipantSource, error) {
	sources, err := s.participants.ListParticipantSources(ctx, sessionID, principalID)
	if err != nil {
		return nil, err
	}
	for index := range sources {
		if s.validateRoute(ctx, sessionID, owner, principalID, sources[index]) == nil {
			route := sources[index]
			return &route, nil
		}
	}
	return nil, ErrRecipientUnavailable
}

func (s *Service) validateRoute(ctx context.Context, sessionID session.ID, owner session.Owner, principalID string, route session.ParticipantSource) error {
	if route.SessionID != sessionID || owner.Kind != session.OwnerGateway || route.GatewayInstanceID != owner.InstanceID || route.PrincipalID != principalID {
		return ErrRecipientUnavailable
	}
	sources, err := s.participants.ListParticipantSources(ctx, route.SessionID, principalID)
	if err != nil {
		return ErrRecipientUnavailable
	}
	found := false
	for _, current := range sources {
		if current == route {
			found = true
			break
		}
	}
	if !found {
		return ErrRecipientUnavailable
	}
	identity := externalidentity.Identity{GatewayInstanceID: externalidentity.GatewayInstanceID(route.GatewayInstanceID), Platform: route.Platform, SubjectID: route.SubjectID}
	if err := s.routes.ValidateRoute(ctx, identity, externalidentity.PrincipalID(principalID), peer.ScopeConversation, peer.AssuranceAccount); err != nil {
		return ErrRecipientUnavailable
	}
	return nil
}

func (s *Service) recordAttempt(ctx context.Context, delivery *Delivery, attemptErr error, terminal bool) (*Delivery, error) {
	status := DeliveryPending
	if terminal {
		status = DeliveryFailed
	}
	updated, err := s.store.UpdateDelivery(ctx, delivery.ID, status, attemptErr.Error(), s.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	return updated, attemptErr
}
