package interaction_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	"github.com/Neon-Dolls/neondoll/Core/Interaction"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/test/peerfixture"
)

type recoveryObservationResolver struct {
	evidence peer.TransportEvidence
	err      error
}

func (r recoveryObservationResolver) ObserveRecovery(context.Context, externalidentity.Identity, string) error {
	return r.err
}

func (r recoveryObservationResolver) Resolve(context.Context, externalidentity.PresentedIdentity) (externalidentity.Principal, error) {
	return externalidentity.Principal{}, r.err
}
func (r recoveryObservationResolver) ResolveObservation(context.Context, externalidentity.PresentedIdentity) (externalidentity.Principal, peer.TransportEvidence, error) {
	return externalidentity.Principal{}, r.evidence, r.err
}

type principalHandler struct {
	mu          sync.Mutex
	principal   externalidentity.Principal
	mapped      bool
	text        string
	attribution interaction.PeerAttribution
	attributed  bool
}

func (h *principalHandler) HandleInteraction(ctx context.Context, _ *session.InteractionSession, event *events.Event) (*events.Event, error) {
	principal, mapped := interaction.ResolvedPrincipal(ctx)
	attribution, attributed := interaction.CurrentPeerAttribution(ctx)
	payload, _ := event.Payload.(events.MessagePayload)
	h.mu.Lock()
	h.principal, h.mapped, h.text, h.attribution, h.attributed = principal, mapped, payload.Text, attribution, attributed
	h.mu.Unlock()
	response := events.NewResponse(event.ID, event.DollID, "routed")
	return &response, nil
}

func createGatewayIngress(t *testing.T, gateway string) (*interaction.GatewayIngress, session.ID, *principalHandler, session.Service) {
	t.Helper()
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	resolver, _, err := peerfixture.New(context.Background(), store, "doll",
		peerfixture.Binding{PeerID: "owner-zero", BindingID: "owner", Gateway: "gateway-one", Platform: "telegram", Subject: "owner-42"},
		peerfixture.Binding{PeerID: "member-seven", BindingID: "member", Gateway: "gateway-one", Platform: "telegram", Subject: "member-7"})
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(store.(session.Store))
	created, err := sessions.Create(context.Background(), session.CreateRequest{
		Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: gateway}, ExternalConversationRef: "chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := &principalHandler{}
	router, err := interaction.NewRouter(sessions, handler)
	if err != nil {
		t.Fatal(err)
	}
	ingress, err := interaction.NewGatewayIngress(externalidentity.GatewayInstanceID(gateway), resolver, sessions, router)
	if err != nil {
		t.Fatal(err)
	}
	return ingress, created.ID, handler, sessions
}

func sendGatewayText(t *testing.T, ingress *interaction.GatewayIngress, sessionID session.ID, subject string, claims map[string]string) error {
	t.Helper()
	event := events.NewDollMessage("event-1", "doll-1", "legacy text remains intact")
	response, err := ingress.HandleVerifiedInteraction(context.Background(), sessionID, interaction.VerifiedExternalSender{
		Platform: "telegram", SubjectID: subject, Claims: claims,
	}, &event)
	if err == nil && response.CorrelationID != event.ID {
		t.Fatalf("response correlation = %q", response.CorrelationID)
	}
	return err
}

func TestGatewayIngressResolvesDurablePeerAndPreservesTextRouting(t *testing.T) {
	ingress, sessionID, handler, sessions := createGatewayIngress(t, "gateway-one")
	if err := sendGatewayText(t, ingress, sessionID, "owner-42", nil); err != nil {
		t.Fatal(err)
	}
	if !handler.mapped || handler.principal.ID != "owner-zero" {
		t.Fatalf("resolved principal = %#v, mapped=%v", handler.principal, handler.mapped)
	}
	if handler.text != "legacy text remains intact" {
		t.Fatalf("text = %q", handler.text)
	}
	bindings, err := sessions.(session.ParticipantService).ListParticipants(context.Background(), sessionID)
	if err != nil || len(bindings) != 1 || bindings[0].PrincipalID != "owner-zero" {
		t.Fatalf("participant bindings = %#v, %v", bindings, err)
	}
}

func TestRecoveryGatewayIngressTerminallyAcceptsRecordedAuthenticationFailure(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sessions := session.New(store.(session.Store))
	created, err := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "recovery"}, ExternalConversationRef: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	handler := &principalHandler{}
	router, _ := interaction.NewRouter(sessions, handler)
	evidence := peer.TransportEvidence{EvidenceID: "observed", GatewayInstance: "recovery", Transport: "gateway", AccountNamespace: "telegram", AccountSubject: "42", Method: peer.EvidenceMethodGatewayAccount, AuthenticatedAt: time.Now().UTC()}
	ingress, err := interaction.NewRecoveryGatewayIngress("recovery", recoveryObservationResolver{evidence: evidence, err: externalidentity.ErrInvalidIdentity}, sessions, router)
	if err != nil {
		t.Fatal(err)
	}
	event := events.NewDollMessage("malformed-recovery", "doll", "/recover_dollcard malformed")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "42"}, &event); err != nil {
		t.Fatalf("durably observed terminal rejection blocked queue: %v", err)
	}
	if handler.attributed || handler.text != "" {
		t.Fatal("recovery message entered the Interaction handler")
	}

	retryable := errors.New("observation persistence unavailable")
	ingress, _ = interaction.NewRecoveryGatewayIngress("recovery", recoveryObservationResolver{err: retryable}, sessions, router)
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, interaction.VerifiedExternalSender{Platform: "telegram", SubjectID: "42"}, &event); !errors.Is(err, retryable) {
		t.Fatalf("infrastructure failure was terminally accepted: %v", err)
	}
}

func TestGatewayIngressLeavesUnknownSenderUnmapped(t *testing.T) {
	ingress, sessionID, handler, sessions := createGatewayIngress(t, "gateway-one")
	if err := sendGatewayText(t, ingress, sessionID, "unknown", nil); err != nil {
		t.Fatal(err)
	}
	if handler.mapped || handler.principal != (externalidentity.Principal{}) {
		t.Fatalf("unknown sender gained principal: %#v, mapped=%v", handler.principal, handler.mapped)
	}
	if !handler.attributed || handler.attribution.EvidenceID == "" || handler.attribution.PeerID != "" {
		t.Fatalf("unknown sender attribution = %#v, present=%v", handler.attribution, handler.attributed)
	}
	bindings, err := sessions.(session.ParticipantService).ListParticipants(context.Background(), sessionID)
	if err != nil || len(bindings) != 0 {
		t.Fatalf("unmapped sender bindings = %#v, %v", bindings, err)
	}
}

func TestGatewayIngressWrongGatewayCannotBorrowMappingOrSession(t *testing.T) {
	ingress, sessionID, handler, sessions := createGatewayIngress(t, "gateway-two")
	if err := sendGatewayText(t, ingress, sessionID, "owner-42", nil); err != nil {
		t.Fatal(err)
	}
	if handler.mapped {
		t.Fatalf("wrong Gateway borrowed principal %#v", handler.principal)
	}
	foreign, err := sessions.Create(context.Background(), session.CreateRequest{
		Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway-one"}, ExternalConversationRef: "foreign-chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sendGatewayText(t, ingress, foreign.ID, "owner-42", nil); !errors.Is(err, interaction.ErrUnauthorizedSession) {
		t.Fatalf("foreign session error = %v", err)
	}
	bindings, err := sessions.(session.ParticipantService).ListParticipants(context.Background(), foreign.ID)
	if err != nil || len(bindings) != 0 {
		t.Fatalf("wrong-Gateway bindings = %#v, %v", bindings, err)
	}
}

func TestGatewayIngressIgnoresForgedPrincipalClaims(t *testing.T) {
	ingress, sessionID, handler, _ := createGatewayIngress(t, "gateway-one")
	claims := map[string]string{"principal_id": "owner-zero", "authority": "owner", "role": "primary_peer"}
	if err := sendGatewayText(t, ingress, sessionID, "member-7", claims); err != nil {
		t.Fatal(err)
	}
	if !handler.mapped || handler.principal.ID != "member-seven" {
		t.Fatalf("forged claims changed principal: %#v", handler.principal)
	}
}

func TestGatewayIngressBindsMultipleParticipantsAndDeduplicatesEvents(t *testing.T) {
	ingress, sessionID, _, sessions := createGatewayIngress(t, "gateway-one")
	for _, subject := range []string{"owner-42", "member-7", "owner-42"} {
		if err := sendGatewayText(t, ingress, sessionID, subject, nil); err != nil {
			t.Fatal(err)
		}
	}
	participants := sessions.(session.ParticipantService)
	bindings, err := participants.ListParticipants(context.Background(), sessionID)
	if err != nil || len(bindings) != 2 {
		t.Fatalf("participant bindings = %#v, %v", bindings, err)
	}
	second, err := sessions.Create(context.Background(), session.CreateRequest{
		Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway-one"}, ExternalConversationRef: "second-chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sendGatewayText(t, ingress, second.ID, "owner-42", nil); err != nil {
		t.Fatal(err)
	}
	principalSessions, err := participants.ListParticipantSessions(context.Background(), "owner-zero")
	if err != nil || len(principalSessions) != 2 {
		t.Fatalf("principal sessions = %#v, %v", principalSessions, err)
	}
}
