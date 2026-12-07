package dollmind

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func peerToolExecutor(t *testing.T) (*ToolExecutor, *peer.Service, persistence.Store) {
	t.Helper()
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	state := dollstate.NewDollState()
	state.Identity = dollstate.Identity{DollID: "doll", CanonicalName: "Doll"}
	if err = store.SaveDoll(context.Background(), &state); err != nil {
		t.Fatal(err)
	}
	service, err := peer.NewService(store.(peer.Store), "doll", peer.WithRelationshipMaxTokens(30))
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), actionpolicy.Default(), "doll", WithPeerRelationships(service))
	return executor, service, store
}

func TestReflectionCanReviseCanonicalRelationship(t *testing.T) {
	executor, service, store := peerToolExecutor(t)
	defer store.Close()
	evidence, _ := service.ObserveGateway(context.Background(), "gateway", "telegram", "reflection-peer", time.Now().UTC())
	identity, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, InitialDescription: "We are newly acquainted."})
	if err != nil {
		t.Fatal(err)
	}
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "relationship-revision", Name: "core.peers__revise_relationship", Arguments: map[string]any{"peer_id": string(identity.ID), "expected_revision": float64(1), "content": "We have learned to address disagreements with patient candor."}}}},
		{Content: "I reconsidered how this relationship has developed."},
	}}
	mind := &mockMindAPI{s: &dollstate.DollState{Identity: dollstate.Identity{DollID: "doll"}}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), mind, WithToolExecutor(executor))
	if _, err = scheduler.Reflect(context.Background(), reflectionSignal("relationship-reflection")); err != nil {
		t.Fatal(err)
	}
	_, description, err := service.Relationship(context.Background(), identity.ID)
	if err != nil || description == nil || description.Revision != 2 {
		t.Fatalf("description=%+v err=%v", description, err)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("reflection requests=%d", len(provider.requests))
	}
}

func findPeerTool(t *testing.T, executor *ToolExecutor, operation string) *inference.Tool {
	t.Helper()
	for _, tool := range executor.Tools() {
		if tool.CapabilityID == peerCapability && tool.OperationID == operation {
			return &tool
		}
	}
	t.Fatalf("missing %s", operation)
	return nil
}

func TestCognitivePeerRecognitionRevisionAndEnding(t *testing.T) {
	executor, service, store := peerToolExecutor(t)
	defer store.Close()
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "42", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "recognize", Arguments: map[string]any{"evidence_id": evidence.EvidenceID, "description": "We are learning how to collaborate."}}, findPeerTool(t, executor, peerOperationRecognize))
	if result.Status != inference.ToolResultSuccess || result.Result["authority_granted"] != false {
		t.Fatalf("recognize=%+v", result)
	}
	id := result.Result["peer_id"].(peer.ID)
	revision := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "revise", Arguments: map[string]any{"peer_id": string(id), "expected_revision": float64(1), "content": "We speak candidly and leave room for uncertainty."}}, findPeerTool(t, executor, peerOperationRevise))
	if revision.Status != inference.ToolResultSuccess || revision.Result["revision"] != uint64(2) {
		t.Fatalf("revise=%+v", revision)
	}
	read := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "read", Arguments: map[string]any{"peer_id": string(id)}}, findPeerTool(t, executor, peerOperationRead))
	if read.Status != inference.ToolResultSuccess || read.Result["revision"] != uint64(2) {
		t.Fatalf("read=%+v", read)
	}
	ended := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "end", Arguments: map[string]any{"peer_id": string(id), "expected_revision": float64(2)}}, findPeerTool(t, executor, peerOperationEnd))
	if ended.Status != inference.ToolResultSuccess || ended.Result["identity_preserved"] != true {
		t.Fatalf("end=%+v", ended)
	}
	if _, err = service.Identity(context.Background(), id); err != nil {
		t.Fatalf("identity removed: %v", err)
	}
}

func TestCognitivePeerRecognitionRejectsFabricatedEvidence(t *testing.T) {
	executor, service, store := peerToolExecutor(t)
	defer store.Close()
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "bad", Arguments: map[string]any{"evidence_id": "fabricated"}}, findPeerTool(t, executor, peerOperationRecognize))
	if result.Status != inference.ToolResultFailure {
		t.Fatalf("fabricated=%+v", result)
	}
	identities, _ := service.Identities(context.Background())
	if len(identities) != 0 {
		t.Fatalf("partial identities=%+v", identities)
	}
}
