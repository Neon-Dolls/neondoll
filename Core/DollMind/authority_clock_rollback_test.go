package dollmind

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	communication "github.com/Neon-Dolls/neondoll/Core/Communication"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
)

func TestToolExecutorAuthoritySurvivesClockRollbackAndRestart(t *testing.T) {
	base := time.Unix(1_840_000_000, 0).UTC()
	clock := base
	path := filepath.Join(t.TempDir(), "core.db")
	store, service, actorCtx := rollbackAuthorityService(t, path, &clock, true)
	prohibition, err := service.IssuePrimaryAuthorityAuthenticated(actorCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: peer.ActionScope{Capability: communication.Capability, Operation: communication.OperationSendText, Resource: "recipient"}})
	if err != nil {
		t.Fatal(err)
	}
	expires := base.Add(30 * time.Minute)
	if _, err = service.IssuePrimaryAuthorityAuthenticated(actorCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectAllow, Action: peer.ActionScope{Capability: "test.echo", Operation: "run"}, ExpiresAt: &expires}); err != nil {
		t.Fatal(err)
	}

	executor, sender, candidate := rollbackExecutor(t, store, service)
	assertRollbackSendDenied(t, executor, sender, "at-issuance")
	clock = base.Add(time.Hour)
	assertExpiredAllowanceNeedsApproval(t, executor, candidate, "after-expiry")
	clock = base.Add(-time.Hour)
	assertRollbackSendDenied(t, executor, sender, "rolled-back")
	assertExpiredAllowanceNeedsApproval(t, executor, candidate, "rolled-back-expiry")

	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, service, actorCtx = rollbackAuthorityService(t, path, &clock, false)
	defer store.Close()
	executor, sender, candidate = rollbackExecutor(t, store, service)
	assertRollbackSendDenied(t, executor, sender, "restart-while-behind")
	assertExpiredAllowanceNeedsApproval(t, executor, candidate, "restart-expiry")

	clock = base.Add(2 * time.Hour)
	if _, err = service.IssuePrimaryAuthorityAuthenticated(actorCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectRevoke, RevokesDecisionID: prohibition.DecisionID}); err != nil {
		t.Fatal(err)
	}
	tool := communicationTool()
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "caught-up", Name: tool.Name, Arguments: map[string]any{"recipient_principal_id": "recipient", "text": "now allowed"}}, &tool)
	if result.Status != inference.ToolResultSuccess || len(sender.requests) != 1 {
		t.Fatalf("caught-up result=%+v requests=%+v", result, sender.requests)
	}
}

func rollbackAuthorityService(t *testing.T, path string, clock *time.Time, initialize bool) (persistence.Store, *peer.Service, context.Context) {
	t.Helper()
	store, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if initialize {
		state := dollstate.NewDollState()
		state.Identity = dollstate.Identity{DollID: "doll", CanonicalName: "doll"}
		if err = store.SaveDoll(context.Background(), &state); err != nil {
			t.Fatal(err)
		}
	}
	service, err := peer.NewService(store.(peer.Store), "doll", peer.WithClock(func() time.Time { return *clock }))
	if err != nil {
		t.Fatal(err)
	}
	evidenceID := peer.GatewayEvidenceID("gateway", "test", "primary")
	if initialize {
		evidence, observeErr := service.ObserveGateway(context.Background(), "gateway", "test", "primary", *clock)
		if observeErr != nil {
			t.Fatal(observeErr)
		}
		identity := peer.Identity{SchemaVersion: peer.SchemaVersion, ID: "primary", CreatedAt: *clock}
		if _, err = service.Establish(context.Background(), identity, peer.BindingRequest{BindingID: "binding", PeerID: identity.ID, EvidenceID: evidence.EvidenceID}); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err = service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, Provenance: "test"}); err != nil {
			t.Fatal(err)
		}
		event := peer.PrimaryEvent{SchemaVersion: peer.SchemaVersion, EventID: "primary-event", Type: peer.PrimaryEstablish, At: *clock, TieBreaker: "test", ActorKind: peer.ActorPeer, ActorPeerID: identity.ID, PeerID: identity.ID, Assurance: peer.AssuranceReverified, Provenance: "test"}
		if _, err = store.(peer.Store).ApplyPrimaryEvent(context.Background(), "doll", event, ""); err != nil {
			t.Fatal(err)
		}
	}
	evidence, err := store.(peer.Store).LoadPeerEvidence(context.Background(), "doll", evidenceID)
	if err != nil {
		t.Fatal(err)
	}
	attribution := peer.NewInteractionAttribution(evidence)
	attribution.SetInitialRecognized("primary", "binding")
	return store, service, peer.WithInteractionAttribution(context.Background(), attribution)
}

func rollbackExecutor(t *testing.T, store persistence.Store, service *peer.Service) (*ToolExecutor, *communicationSender, *resolverBody) {
	t.Helper()
	registry := body.NewRegistry()
	candidate := &resolverBody{id: "rollback-body"}
	if err := registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	guard := &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{candidate.id: {Decision: body.AuthorityAllow}}}
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: "test.echo", Operation: "run", Decision: actionpolicy.DecisionRequireApproval, Reason: "approval required"}})
	if err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, guard), policy, "doll", WithPeerRelationships(service))
	sender := &communicationSender{result: communication.Result{DeliveryID: "delivery", Status: "accepted"}}
	executor.SetCommunicationSender(sender)
	_ = store
	return executor, sender, candidate
}

func assertRollbackSendDenied(t *testing.T, executor *ToolExecutor, sender *communicationSender, id string) {
	t.Helper()
	tool := communicationTool()
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: id, Name: tool.Name, Arguments: map[string]any{"recipient_principal_id": "recipient", "text": "must not send"}}, &tool)
	if result.Error == nil || result.Error.Code != "action_denied" || len(sender.requests) != 0 {
		t.Fatalf("%s result=%+v requests=%+v", id, result, sender.requests)
	}
}

func assertExpiredAllowanceNeedsApproval(t *testing.T, executor *ToolExecutor, candidate *resolverBody, id string) {
	t.Helper()
	tool := echoTool("")
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: id, Name: tool.Name}, tool)
	if result.Error == nil || result.Error.Code != "approval_required" || candidate.executions != 0 {
		t.Fatalf("%s result=%+v executions=%d", id, result, candidate.executions)
	}
}
