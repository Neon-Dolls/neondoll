package interaction

import (
	"context"
	"io"
	"strings"
	"testing"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	session "github.com/Neon-Dolls/neondoll/Core/Session"
	events "github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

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
	relationships, err := peerService.Relationships(context.Background(), 0, 10)
	if err != nil || len(relationships) != 1 {
		t.Fatalf("relationships=%+v err=%v", relationships, err)
	}

	event = events.NewDollMessage("event-2", "peer-doll", "Hello again.")
	if _, err = ingress.HandleVerifiedInteraction(context.Background(), created.ID, VerifiedExternalSender{Platform: "telegram", SubjectID: "person-42"}, &event); err != nil {
		t.Fatal(err)
	}
	latest := strings.Join(messageContents(provider.requests[len(provider.requests)-1].Messages), "\n")
	if !strings.Contains(latest, string(relationships[0].PeerID)) || !strings.Contains(latest, "thoughtful conversation") {
		t.Fatalf("recognized context unavailable: %s", latest)
	}
}
