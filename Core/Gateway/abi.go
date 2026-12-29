// Package gateway hosts Core-managed Gateway instances and defines their
// transport-neutral ABI. Gateway authentication is installation/runtime
// ownership by Core; event payload fields never select an instance identity.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	"github.com/Neon-Dolls/neondoll/Core/Interaction"
	"github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
)

const (
	LegacySessionEventVersion     = 0
	StructuredSessionEventVersion = 1
	WASMEnvelopeVersion0          = 0
	WASMTypeSessionEvent          = "session.event"
)

var (
	ErrInvalidAdapter    = errors.New("gateway: invalid adapter")
	ErrAlreadyRegistered = errors.New("gateway: instance already registered")
	ErrUnavailable       = errors.New("gateway: instance unavailable")
	ErrUnsupportedABI    = errors.New("gateway: structured Session events unsupported")
	ErrUnsupportedOwner  = errors.New("gateway: unsupported Session owner")
	ErrHostNotConfigured = errors.New("gateway: host not configured")
)

// VerifiedSender is produced by a platform adapter after platform-level
// verification. Role, principal, and authority claims remain untrusted.
type VerifiedSender struct {
	Platform  string            `json:"platform"`
	SubjectID string            `json:"subject_id"`
	Claims    map[string]string `json:"claims,omitempty"`
}

// OutboundEnvelope deliberately uses the existing Telegram WASM host/guest
// envelope shape (v/type/payload). The payload is the canonical Core delivery;
// its DeliveryID remains the adapter deduplication key.
type OutboundEnvelope struct {
	Version uint32          `json:"v"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func NewOutboundEnvelope(delivery sessionevent.Delivery) (OutboundEnvelope, error) {
	payload, err := json.Marshal(delivery)
	if err != nil {
		return OutboundEnvelope{}, fmt.Errorf("gateway: encode Session delivery: %w", err)
	}
	return OutboundEnvelope{Version: WASMEnvelopeVersion0, Type: WASMTypeSessionEvent, Payload: payload}, nil
}

func (e OutboundEnvelope) DecodeDelivery() (sessionevent.Delivery, error) {
	if e.Version != WASMEnvelopeVersion0 || e.Type != WASMTypeSessionEvent || !json.Valid(e.Payload) {
		return sessionevent.Delivery{}, ErrInvalidAdapter
	}
	var delivery sessionevent.Delivery
	if err := json.Unmarshal(e.Payload, &delivery); err != nil || strings.TrimSpace(delivery.ID) == "" {
		return sessionevent.Delivery{}, ErrInvalidAdapter
	}
	return delivery, nil
}

type PlatformResponse struct {
	SessionID session.ID    `json:"session_id"`
	Event     *events.Event `json:"event,omitempty"`
}

// Ingress is bound by Host to one configured Gateway instance. Adapters never
// pass their own instance ID or claim another Gateway's Session ownership.
type Ingress interface {
	HandleLegacy(context.Context, session.ID, VerifiedSender, *events.Event) (*events.Event, error)
	HandlePlatformMessage(context.Context, string, VerifiedSender, *events.Event) (*PlatformResponse, error)
	HandleSessionEvent(context.Context, VerifiedSender, sessionevent.Event) (*permissionrequest.Request, error)
}

// Adapter is the Core-managed Gateway ABI. Existing text-only Gateways use
// LegacySessionEventVersion and retain HandleLegacy support. Structured outbound and
// decision events require StructuredSessionEventVersion.
type Adapter interface {
	InstanceID() externalidentity.GatewayInstanceID
	SessionEventVersion() int
	Start(context.Context, Ingress) error
	Deliver(context.Context, OutboundEnvelope) error
	Stop(context.Context) error
}

type boundIngress struct {
	version         int
	gateway         externalidentity.GatewayInstanceID
	sessions        session.Service
	ingress         *interaction.GatewayIngress
	replay          ReplayFunc
	responseEmitter ResponseEmitter
}

func (b *boundIngress) ObservationOnly() bool {
	return b != nil && b.ingress != nil && b.ingress.ObservationOnly()
}

// EmitInteractionResponse stages a Core response through the durable Session
// event transport. The Session was selected by Core for this bound Gateway;
// adapters cannot supply a trusted Gateway identity through the payload.
func (b *boundIngress) EmitInteractionResponse(ctx context.Context, sessionID session.ID, response *events.Event) error {
	if b.responseEmitter == nil || response == nil {
		return ErrHostNotConfigured
	}
	if _, err := b.ExternalConversationRef(ctx, sessionID); err != nil {
		return err
	}
	return b.responseEmitter(ctx, sessionID, response)
}

func (b *boundIngress) HandlePlatformMessage(ctx context.Context, conversationRef string, sender VerifiedSender, event *events.Event) (*PlatformResponse, error) {
	if event == nil {
		return nil, ErrHostNotConfigured
	}
	resolved, err := b.ResolvePlatformSession(ctx, conversationRef)
	if err != nil {
		return nil, err
	}
	response, err := b.HandleLegacy(ctx, resolved, sender, event)
	if err != nil {
		return nil, err
	}
	return &PlatformResponse{SessionID: resolved, Event: response}, nil
}

// ResolvePlatformSession creates or resumes the active Session owned by this
// authenticated Gateway instance. Adapters use it for structured inbound
// events that must not be interpreted as model input.
func (b *boundIngress) ResolvePlatformSession(ctx context.Context, conversationRef string) (session.ID, error) {
	if b.sessions == nil || strings.TrimSpace(conversationRef) == "" {
		return "", ErrHostNotConfigured
	}
	owner := session.Owner{Kind: session.OwnerGateway, InstanceID: string(b.gateway)}
	resolved, err := b.sessions.Resume(ctx, session.ResumeRequest{Owner: owner, ExternalConversationRef: conversationRef})
	if errors.Is(err, session.ErrNotFound) {
		resolved, err = b.sessions.Create(ctx, session.CreateRequest{Owner: owner, ExternalConversationRef: conversationRef})
		if errors.Is(err, session.ErrConversationInUse) {
			resolved, err = b.sessions.Resume(ctx, session.ResumeRequest{Owner: owner, ExternalConversationRef: conversationRef})
		}
	}
	if err != nil {
		return "", err
	}
	return resolved.ID, nil
}

// ExternalConversationRef returns restart-safe transport routing only when the Session is
// active and still owned by this authenticated Gateway instance.
func (b *boundIngress) ExternalConversationRef(ctx context.Context, sessionID session.ID) (string, error) {
	if b.sessions == nil || strings.TrimSpace(string(sessionID)) == "" {
		return "", ErrHostNotConfigured
	}
	resolved, err := b.sessions.Lookup(ctx, sessionID)
	if err != nil {
		return "", err
	}
	want := session.Owner{Kind: session.OwnerGateway, InstanceID: string(b.gateway)}
	if resolved.Status != session.StatusActive || resolved.Owner != want || strings.TrimSpace(resolved.ExternalConversationRef) == "" {
		return "", ErrUnavailable
	}
	return resolved.ExternalConversationRef, nil
}

func (b *boundIngress) HandleLegacy(ctx context.Context, sessionID session.ID, sender VerifiedSender, event *events.Event) (*events.Event, error) {
	response, err := b.ingress.HandleVerifiedInteraction(ctx, sessionID, interaction.VerifiedExternalSender{
		Platform: sender.Platform, SubjectID: sender.SubjectID, Claims: sender.Claims,
	}, event)
	if err != nil {
		return nil, err
	}
	if err := b.replay(ctx); err != nil {
		return nil, err
	}
	return response, nil
}

func (b *boundIngress) HandleSessionEvent(ctx context.Context, sender VerifiedSender, event sessionevent.Event) (*permissionrequest.Request, error) {
	if b.version < StructuredSessionEventVersion {
		return nil, ErrUnsupportedABI
	}
	request, err := b.ingress.HandleSessionEvent(ctx, interaction.VerifiedExternalSender{
		Platform: sender.Platform, SubjectID: sender.SubjectID, Claims: sender.Claims,
	}, event)
	if err != nil {
		return nil, err
	}
	if err := b.replay(ctx); err != nil {
		return nil, err
	}
	return request, nil
}
