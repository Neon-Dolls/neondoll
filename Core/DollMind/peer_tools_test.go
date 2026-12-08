package dollmind

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
	permissionrequest "github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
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
	service, err := peer.NewService(store.(peer.Store), "doll", peer.WithRelationshipMaxTokens(30), peer.WithCredentialKey(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), actionpolicy.Default(), "doll", WithPeerRelationships(service))
	return executor, service, store
}

func TestCredentialToolFailsClosedBeforeApprovalPersistence(t *testing.T) {
	_, service, store := peerToolExecutor(t)
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), policy, "doll",
		WithPeerRelationships(service), WithPermissionRequests(requests, "primary", time.Hour))
	var tool *inference.Tool
	for i := range executor.Tools() {
		candidate := executor.Tools()[i]
		if candidate.Name == "core.peers__confirm_primary_decision" {
			tool = &candidate
			break
		}
	}
	if tool == nil {
		t.Fatal("confirmation tool not registered")
	}
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "confirm", Name: tool.Name, Arguments: map[string]any{"decision_id": "prepared", "credential": "must-not-persist"}}, tool)
	if result.Error == nil || result.Error.Code != "approval_unavailable_for_secret" || result.Error.PermissionRequestID != "" {
		t.Fatalf("result=%+v", result)
	}
	pending, err := requests.ListPending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("persisted secret-bearing approvals=%d", len(pending))
	}
}

func TestSharedToolExecutorConfirmsPreparedPrimaryWithPassphraseAndTOTP(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method peer.CredentialMethod
		value  string
		proof  func(time.Time) string
	}{{"passphrase", peer.CredentialPassphrase, "a sufficiently long secret", func(time.Time) string { return "a sufficiently long secret" }}, {"totp", peer.CredentialTOTP, "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP", func(at time.Time) string { return toolTOTPCode("JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP", at) }}} {
		t.Run(tc.name, func(t *testing.T) {
			executor, service, store := peerToolExecutor(t)
			defer store.Close()
			at := time.Now().UTC()
			e, _ := service.ObserveGateway(context.Background(), "gateway", "telegram", tc.name, at)
			identity, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: e.EvidenceID, Provenance: "test"})
			if err != nil {
				t.Fatal(err)
			}
			resolution, _ := service.ResolveEvidenceID(context.Background(), e.EvidenceID)
			a := peer.NewInteractionAttribution(e)
			a.SetInitialRecognized(identity.ID, resolution.Binding.BindingID)
			ctx := peer.WithInteractionAttribution(context.Background(), a)
			enroll := executor.ExecuteCall(ctx, inference.ToolCall{ID: "enroll", Arguments: map[string]any{"method": string(tc.method), "credential": tc.value}}, findPeerTool(t, executor, peerOperationEnrollCredential))
			if enroll.Status != inference.ToolResultSuccess {
				t.Fatalf("enroll=%+v", enroll)
			}
			prepare := executor.ExecuteCall(ctx, inference.ToolCall{ID: "prepare", Arguments: map[string]any{"operation": "establish", "expected_event_id": ""}}, findPeerTool(t, executor, peerOperationPreparePrimaryDecision))
			if prepare.Status != inference.ToolResultSuccess {
				t.Fatalf("prepare=%+v", prepare)
			}
			confirm := executor.ExecuteCall(ctx, inference.ToolCall{ID: "confirm", Arguments: map[string]any{"decision_id": prepare.Result["decision_id"], "credential": tc.proof(at)}}, findPeerTool(t, executor, peerOperationConfirmPrimaryDecision))
			if confirm.Status != inference.ToolResultSuccess {
				t.Fatalf("confirm=%+v", confirm)
			}
		})
	}
}
func toolTOTPCode(secret string, at time.Time) string {
	seed, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(at.Unix()/30))
	mac := hmac.New(sha1.New, seed)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff)%1000000)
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
		{ToolCalls: []inference.ToolCall{{ID: "relationship-revision", Name: "core.peers__revise_relationship", Arguments: map[string]any{"peer_id": string(identity.ID), "expected_state_revision": float64(1), "content": "We have learned to address disagreements with patient candor."}}}},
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
	listed := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "list", Arguments: map[string]any{"limit": float64(10)}}, findPeerTool(t, executor, peerOperationList))
	items := listed.Result["peers"].([]map[string]any)
	if listed.Status != inference.ToolResultSuccess || len(items) != 1 || items[0]["state_revision"] != uint64(1) {
		t.Fatalf("list=%+v", listed)
	}
	if _, leaked := items[0]["content"]; leaked {
		t.Fatalf("list leaked relationship prose: %+v", items[0])
	}
	revision := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "revise", Arguments: map[string]any{"peer_id": string(id), "expected_state_revision": float64(1), "content": "We speak candidly and leave room for uncertainty."}}, findPeerTool(t, executor, peerOperationRevise))
	if revision.Status != inference.ToolResultSuccess || revision.Result["state_revision"] != uint64(2) {
		t.Fatalf("revise=%+v", revision)
	}
	read := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "read", Arguments: map[string]any{"peer_id": string(id)}}, findPeerTool(t, executor, peerOperationRead))
	if read.Status != inference.ToolResultSuccess || read.Result["state_revision"] != uint64(2) {
		t.Fatalf("read=%+v", read)
	}
	ended := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "end", Arguments: map[string]any{"peer_id": string(id), "expected_state_revision": float64(2)}}, findPeerTool(t, executor, peerOperationEnd))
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

func TestCognitivePeerRecognitionInputAndCanonicalReestablishment(t *testing.T) {
	executor, service, store := peerToolExecutor(t)
	defer store.Close()
	tool := findPeerTool(t, executor, peerOperationRecognize)
	for name, args := range map[string]map[string]any{"neither": {}, "both": {"evidence_id": "e", "peer_id": "p", "expected_state_revision": float64(1)}, "missing-peer": {"peer_id": "missing", "expected_state_revision": float64(0)}} {
		result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: name, Arguments: args}, tool)
		if result.Status != inference.ToolResultFailure {
			t.Fatalf("%s=%+v", name, result)
		}
	}
	evidence, _ := service.ObserveGateway(context.Background(), "gateway", "telegram", "known", time.Now().UTC())
	identity, relationship, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	relationship, err = service.EndRelationship(context.Background(), identity.ID, relationship.StateRevision)
	if err != nil {
		t.Fatal(err)
	}
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "reestablish", Arguments: map[string]any{"peer_id": string(identity.ID), "expected_state_revision": float64(relationship.StateRevision)}}, tool)
	if result.Status != inference.ToolResultSuccess || result.Result["state_revision"] != relationship.StateRevision+1 || result.Result["authority_granted"] != false {
		t.Fatalf("reestablish=%+v", result)
	}
}

func TestRecognitionOfOtherEvidenceDoesNotReplaceCurrentAttribution(t *testing.T) {
	executor, service, store := peerToolExecutor(t)
	defer store.Close()
	current, _ := service.ObserveGateway(context.Background(), "gateway", "telegram", "current", time.Now().UTC())
	other, _ := service.ObserveGateway(context.Background(), "gateway", "telegram", "other", time.Now().UTC())
	attribution := peer.NewInteractionAttribution(current)
	registrations := 0
	if err := attribution.AuthorizeRegistration(context.Background(), func(context.Context, peer.ID) error { registrations++; return nil }); err != nil {
		t.Fatal(err)
	}
	ctx := peer.WithInteractionAttribution(context.Background(), attribution)
	result := executor.ExecuteCall(ctx, inference.ToolCall{ID: "other", Arguments: map[string]any{"evidence_id": other.EvidenceID}}, findPeerTool(t, executor, peerOperationRecognize))
	if result.Status != inference.ToolResultSuccess {
		t.Fatalf("recognize other=%+v", result)
	}
	if snapshot := attribution.Snapshot(); snapshot.PeerID != "" || snapshot.EvidenceID != current.EvidenceID || registrations != 0 {
		t.Fatalf("attribution replaced=%+v registrations=%d", snapshot, registrations)
	}
}
