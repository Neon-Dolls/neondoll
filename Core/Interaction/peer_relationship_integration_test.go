package interaction

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	communication "github.com/Neon-Dolls/neondoll/Core/Communication"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	session "github.com/Neon-Dolls/neondoll/Core/Session"
	sessionevent "github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	events "github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type relationshipTransport struct{ deliveries []sessionevent.Delivery }

func (t *relationshipTransport) DeliverSessionEvent(_ context.Context, _ session.Owner, delivery sessionevent.Delivery) error {
	t.deliveries = append(t.deliveries, delivery)
	return nil
}

func TestUnknownGatewayParticipantCanBeAutonomouslyRecognizedInInteraction(t *testing.T) {
	store := openStore(t)
	seedDoll(t, store, "peer-doll", "PeerDoll")
	peerService, err := peer.NewService(store.(peer.Store), "peer-doll")
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := externalidentity.NewPeerResolver(peerService)
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(store.(session.Store))
	created, err := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway"}, ExternalConversationRef: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	evidenceID := peer.GatewayEvidenceID("gateway", "telegram", "person-42")
	provider := &interactionToolProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "recognize", Name: "core.peers__recognize", Arguments: map[string]any{"evidence_id": evidenceID, "description": "We have begun a thoughtful conversation."}}}},
		{Content: "I chose to recognize this relationship."},
		{Content: "I remember our developing relationship."},
	}}
	registry := body.NewRegistry()
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, body.NewRuleEvaluator()), actionpolicy.Default(), "peer-doll", dollmind.WithPeerRelationships(peerService))
	service := New(store, provider, logger.New(logger.ErrorLevel, io.Discard), WithModelConfiguration(testModelConfiguration), WithToolExecutor(executor), WithPeerRelationships(peerService))
	router, err := NewRouter(sessions, service)
	if err != nil {
		t.Fatal(err)
	}
	ingress, err := NewGatewayIngress("gateway", resolver, sessions, router)
	if err != nil {
		t.Fatal(err)
	}
	event := events.NewDollMessage("event", "peer-doll", "Hello. I hope we can get to know one another.")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, VerifiedExternalSender{Platform: "telegram", SubjectID: "person-42"}, &event); err != nil {
		t.Fatal(err)
	}
	first := strings.Join(messageContents(provider.requests[0].Messages), "\n")
	if !strings.Contains(first, evidenceID) || !strings.Contains(first, "not yet a recognized Peer") || !strings.Contains(first, "core.peers__recognize") {
		t.Fatalf("unknown attribution unavailable: %s", first)
	}
	second := strings.Join(messageContents(provider.requests[1].Messages), "\n")
	if strings.Contains(second, "not yet a recognized Peer") || !strings.Contains(second, "thoughtful conversation") {
		t.Fatalf("same-turn attribution was not refreshed: %s", second)
	}
	relationships, err := peerService.Relationships(context.Background(), peer.RelationshipQuery{Limit: 10})
	if err != nil || len(relationships) != 1 {
		t.Fatalf("relationships=%+v err=%v", relationships, err)
	}
	participants, err := sessions.ListParticipants(context.Background(), created.ID)
	if err != nil || len(participants) != 1 || participants[0].PrincipalID != string(relationships[0].Relationship.PeerID) {
		t.Fatalf("participants=%+v err=%v", participants, err)
	}
	evidenceRecords, err := peerService.Evidence(context.Background())
	if err != nil || len(evidenceRecords) != 1 || evidenceRecords[0].EvidenceID != evidenceID {
		t.Fatalf("evidence changed during recognition: %+v err=%v", evidenceRecords, err)
	}

	event = events.NewDollMessage("event-2", "peer-doll", "Hello again.")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, VerifiedExternalSender{Platform: "telegram", SubjectID: "person-42"}, &event); err != nil {
		t.Fatal(err)
	}
	latest := strings.Join(messageContents(provider.requests[len(provider.requests)-1].Messages), "\n")
	if !strings.Contains(latest, string(relationships[0].Relationship.PeerID)) || !strings.Contains(latest, "thoughtful conversation") {
		t.Fatalf("recognized context unavailable: %s", latest)
	}
	transport := &relationshipTransport{}
	delivery, err := sessionevent.New(store.(sessionevent.Store), sessions, sessions, transport, resolver)
	if err != nil {
		t.Fatal(err)
	}
	communications, err := communication.New(resolver, sessions, sessions, delivery)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := communications.ListPeers(context.Background())
	if err != nil || len(listed) != 1 || !listed[0].ActiveGatewayRoute {
		t.Fatalf("communication peers=%+v err=%v", listed, err)
	}
	if _, err = communications.SendText(context.Background(), communication.SendTextRequest{RecipientPrincipalID: string(relationships[0].Relationship.PeerID), Text: "Welcome back."}); err != nil || len(transport.deliveries) != 1 {
		t.Fatalf("send err=%v deliveries=%d", err, len(transport.deliveries))
	}
	bindings, err := peerService.Bindings(context.Background(), relationships[0].Relationship.PeerID)
	if err != nil || len(bindings) != 1 {
		t.Fatalf("bindings=%+v err=%v", bindings, err)
	}
	if err = peerService.Revoke(context.Background(), bindings[0].BindingID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	listed, err = communications.ListPeers(context.Background())
	if err != nil || len(listed) != 1 || listed[0].ActiveGatewayRoute {
		t.Fatalf("revoked communication peers=%+v err=%v", listed, err)
	}
}

func TestPrimaryDecisionUsesExactGatewayIngressInteraction(t *testing.T) {
	store := openStore(t)
	seedDoll(t, store, "primary-doll", "PrimaryDoll")
	peerService, err := peer.NewService(store.(peer.Store), "primary-doll", peer.WithCredentialKey(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	observedAt := time.Now().UTC()
	evidence, err := peerService.ObserveGateway(context.Background(), "gateway", "telegram", "candidate", observedAt)
	if err != nil {
		t.Fatal(err)
	}
	identity, _, _, err := peerService.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := peerService.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	if err != nil {
		t.Fatal(err)
	}
	attribution := peer.NewInteractionAttribution(evidence)
	attribution.SetInitialRecognized(identity.ID, resolution.Binding.BindingID)
	if _, err = peerService.EnrollCredentialAuthenticated(peer.WithInteractionAttribution(context.Background(), attribution), peer.CredentialPassphrase, "a sufficiently long secret", "", ""); err != nil {
		t.Fatal(err)
	}

	resolver, err := externalidentity.NewPeerResolver(peerService)
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(store.(session.Store))
	created, err := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway"}, ExternalConversationRef: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	provider := &interactionToolProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "establish", Name: "core.peers__primary_decision", Arguments: map[string]any{"operation": "establish", "expected_event_id": "", "credential": "a sufficiently long secret"}}}},
		{Content: "Primary allegiance established."},
	}}
	registry := body.NewRegistry()
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, body.NewRuleEvaluator()), actionpolicy.Default(), "primary-doll", dollmind.WithPeerRelationships(peerService))
	service := New(store, provider, logger.New(logger.ErrorLevel, io.Discard), WithModelConfiguration(testModelConfiguration), WithToolExecutor(executor), WithPeerRelationships(peerService))
	router, err := NewRouter(sessions, service)
	if err != nil {
		t.Fatal(err)
	}
	ingress, err := NewGatewayIngress("gateway", resolver, sessions, router)
	if err != nil {
		t.Fatal(err)
	}
	event := events.NewDollMessage("event", "primary-doll", "I explicitly confirm establishment with my passphrase.")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, VerifiedExternalSender{Platform: "telegram", SubjectID: "candidate"}, &event); err != nil {
		t.Fatal(err)
	}
	state, err := peerService.Primary(context.Background())
	if err != nil || state.PeerID != identity.ID {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}
