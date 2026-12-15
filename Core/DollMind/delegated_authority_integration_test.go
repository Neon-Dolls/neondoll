package dollmind

import (
	"context"
	"path/filepath"
	"strings"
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

func TestDelegatedAuthorityProductionPathAndPrimaryPrecedence(t *testing.T) {
	clock := time.Unix(1_850_000_000, 0).UTC()
	path := filepath.Join(t.TempDir(), "core.db")
	store, service, primaryCtx, ordinaryCtx, otherCtx := delegatedAuthorityFixture(t, path, &clock, true)
	defer store.Close()
	executor := NewToolExecutor(body.NewRegistry(), body.NewGuard(body.NewRegistry(), &recordingAuthority{}), actionpolicy.Default(), "doll", WithPeerRelationships(service))
	sender := &communicationSender{result: communication.Result{DeliveryID: "delivery", Status: "accepted"}}
	executor.SetCommunicationSender(sender)

	delegateTool := peerDelegateAuthorityTool()
	delegated := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: "delegate", Name: delegateTool.Name, Arguments: map[string]any{
		"grantee_peer_id": "ordinary", "capability": communication.Capability, "operation": communication.OperationSendText,
		"resource": "recipient-a", "credential": "a sufficiently long bootstrap passphrase",
	}}, &delegateTool)
	if delegated.Status != inference.ToolResultSuccess {
		t.Fatalf("delegate=%+v", delegated)
	}
	unauthorizedGrant := executor.ExecuteCall(otherCtx, inference.ToolCall{ID: "not-primary", Name: delegateTool.Name, Arguments: map[string]any{
		"grantee_peer_id": "ordinary", "capability": communication.Capability, "operation": communication.OperationSendText,
		"resource": "recipient-z", "credential": "a sufficiently long bootstrap passphrase",
	}}, &delegateTool)
	if unauthorizedGrant.Status != inference.ToolResultFailure {
		t.Fatalf("ordinary grant=%+v", unauthorizedGrant)
	}

	authorityTool := peerAuthorityDecisionTool()
	ordinaryDeny := executor.ExecuteCall(ordinaryCtx, inference.ToolCall{ID: "ordinary-deny", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "prohibit", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-a",
	}}, &authorityTool)
	if ordinaryDeny.Status != inference.ToolResultSuccess {
		t.Fatalf("ordinary deny=%+v", ordinaryDeny)
	}
	assertDelegatedSend(t, executor, sender, "recipient-a", false)
	assertDelegatedSend(t, executor, sender, "recipient-b", true)
	decisionID := ordinaryDeny.Result["decision_id"].(string)
	revokedOwn := executor.ExecuteCall(ordinaryCtx, inference.ToolCall{ID: "ordinary-revoke", Name: authorityTool.Name, Arguments: map[string]any{"effect": "revoke", "revokes_decision_id": decisionID}}, &authorityTool)
	if revokedOwn.Status != inference.ToolResultSuccess {
		t.Fatalf("ordinary revoke=%+v", revokedOwn)
	}
	assertDelegatedSend(t, executor, sender, "recipient-a", true)
	ordinaryDeny = executor.ExecuteCall(ordinaryCtx, inference.ToolCall{ID: "ordinary-deny-again", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "prohibit", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-a",
	}}, &authorityTool)
	if ordinaryDeny.Status != inference.ToolResultSuccess {
		t.Fatalf("ordinary deny again=%+v", ordinaryDeny)
	}

	wrongScope := executor.ExecuteCall(ordinaryCtx, inference.ToolCall{ID: "wrong-scope", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "prohibit", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-b",
	}}, &authorityTool)
	if wrongScope.Status != inference.ToolResultFailure {
		t.Fatalf("wrong scope=%+v", wrongScope)
	}
	wrongPeer := executor.ExecuteCall(otherCtx, inference.ToolCall{ID: "wrong-peer", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "allow", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-a",
	}}, &authorityTool)
	if wrongPeer.Status != inference.ToolResultFailure {
		t.Fatalf("wrong peer=%+v", wrongPeer)
	}

	primaryAllow := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: "primary-allow", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "allow", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-a",
	}}, &authorityTool)
	if primaryAllow.Status != inference.ToolResultSuccess {
		t.Fatalf("primary allow=%+v", primaryAllow)
	}
	ordinaryLaterDeny := executor.ExecuteCall(ordinaryCtx, inference.ToolCall{ID: "ordinary-later-deny", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "prohibit", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-a",
	}}, &authorityTool)
	if ordinaryLaterDeny.Status != inference.ToolResultSuccess {
		t.Fatalf("later deny=%+v", ordinaryLaterDeny)
	}
	assertDelegatedSend(t, executor, sender, "recipient-a", true)

	// The inverse precedence direction uses a second exact resource.
	second := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: "delegate-b", Name: delegateTool.Name, Arguments: map[string]any{
		"grantee_peer_id": "ordinary", "capability": communication.Capability, "operation": communication.OperationSendText,
		"resource": "recipient-b", "credential": "a sufficiently long bootstrap passphrase",
	}}, &delegateTool)
	if second.Status != inference.ToolResultSuccess {
		t.Fatalf("delegate b=%+v", second)
	}
	primaryDeny := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: "primary-deny", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "prohibit", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-b",
	}}, &authorityTool)
	if primaryDeny.Status != inference.ToolResultSuccess {
		t.Fatalf("primary deny=%+v", primaryDeny)
	}
	ordinaryAllow := executor.ExecuteCall(ordinaryCtx, inference.ToolCall{ID: "ordinary-allow", Name: authorityTool.Name, Arguments: map[string]any{
		"effect": "allow", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient-b",
	}}, &authorityTool)
	if ordinaryAllow.Status != inference.ToolResultSuccess {
		t.Fatalf("ordinary allow=%+v", ordinaryAllow)
	}
	assertDelegatedSend(t, executor, sender, "recipient-b", false)
}

func TestDelegationGrantAcceptsTOTPAndConsumesStepAtomically(t *testing.T) {
	clock := time.Unix(1_852_000_000, 0).UTC()
	store, service, primaryCtx, _, _ := delegatedAuthorityFixture(t, filepath.Join(t.TempDir(), "core.db"), &clock, true)
	defer store.Close()
	const seed = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	if _, err := service.EnrollCredentialAuthenticated(primaryCtx, peer.CredentialTOTP, seed, "a sufficiently long bootstrap passphrase", ""); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(body.NewRegistry(), body.NewGuard(body.NewRegistry(), &recordingAuthority{}), actionpolicy.Default(), "doll", WithPeerRelationships(service))
	tool := peerDelegateAuthorityTool()
	code := toolTOTPCode(seed, clock)
	call := inference.ToolCall{ID: "totp-grant", Name: tool.Name, Arguments: map[string]any{"grantee_peer_id": "ordinary", "capability": communication.Capability, "operation": communication.OperationSendText, "resource": "recipient", "credential": code}}
	if result := executor.ExecuteCall(primaryCtx, call, &tool); result.Status != inference.ToolResultSuccess {
		t.Fatalf("grant=%+v", result)
	}
	call.ID, call.Arguments["resource"] = "totp-replay", "recipient-2"
	if result := executor.ExecuteCall(primaryCtx, call, &tool); result.Status != inference.ToolResultFailure {
		t.Fatalf("replayed TOTP=%+v", result)
	}
	delegations, err := service.AuthorityDelegations(context.Background())
	if err != nil || len(delegations) != 1 {
		t.Fatalf("delegations=%+v err=%v", delegations, err)
	}
}

func TestReservedAuthorityManagementScopesCannotBeRecorded(t *testing.T) {
	clock := time.Unix(1_853_000_000, 0).UTC()
	store, service, primaryCtx, _, _ := delegatedAuthorityFixture(t, filepath.Join(t.TempDir(), "core.db"), &clock, true)
	defer store.Close()
	executor := NewToolExecutor(body.NewRegistry(), body.NewGuard(body.NewRegistry(), &recordingAuthority{}), actionpolicy.Default(), "doll", WithPeerRelationships(service))
	authorityTool, delegationTool := peerAuthorityDecisionTool(), peerDelegateAuthorityTool()
	reserved := []struct{ name, operation string }{
		{"authority decision", peer.AuthorityManagementDecisionOperation},
		{"delegation grant", peer.AuthorityManagementDelegateOperation},
		{"delegation revocation", peer.AuthorityManagementRevocationOperation},
	}
	for _, scope := range reserved {
		for _, effect := range []string{"allow", "prohibit"} {
			t.Run(scope.name+"/"+effect, func(t *testing.T) {
				result := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: scope.operation + "-" + effect, Name: authorityTool.Name, Arguments: map[string]any{
					"effect": effect, "capability": peer.AuthorityManagementCapability, "operation": scope.operation,
				}}, &authorityTool)
				if result.Status != inference.ToolResultFailure || result.Error == nil || !strings.Contains(result.Error.Message, "reserved for authority management") {
					t.Fatalf("result=%+v", result)
				}
			})
		}
		t.Run(scope.name+"/delegate", func(t *testing.T) {
			result := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: scope.operation + "-delegate", Name: delegationTool.Name, Arguments: map[string]any{
				"grantee_peer_id": "ordinary", "capability": peer.AuthorityManagementCapability, "operation": scope.operation,
				"credential": "a sufficiently long bootstrap passphrase",
			}}, &delegationTool)
			if result.Status != inference.ToolResultFailure || result.Error == nil || !strings.Contains(result.Error.Message, "reserved for authority management") {
				t.Fatalf("result=%+v", result)
			}
		})
	}
	if decisions, err := service.AuthorityDecisions(context.Background()); err != nil || len(decisions) != 0 {
		t.Fatalf("decisions=%+v err=%v", decisions, err)
	}
	if delegations, err := service.AuthorityDelegations(context.Background()); err != nil || len(delegations) != 0 {
		t.Fatalf("delegations=%+v err=%v", delegations, err)
	}

	positive := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: "supported-grant", Name: delegationTool.Name, Arguments: map[string]any{
		"grantee_peer_id": "ordinary", "capability": communication.Capability, "operation": communication.OperationSendText,
		"resource": "recipient", "credential": "a sufficiently long bootstrap passphrase",
	}}, &delegationTool)
	if positive.Status != inference.ToolResultSuccess {
		t.Fatalf("positive grant=%+v", positive)
	}
	delegationID := positive.Result["delegation_id"].(string)
	revokeTool := peerRevokeDelegationTool()
	revoked := executor.ExecuteCall(primaryCtx, inference.ToolCall{ID: "supported-revoke", Name: revokeTool.Name, Arguments: map[string]any{
		"delegation_id": delegationID, "credential": "a sufficiently long bootstrap passphrase",
	}}, &revokeTool)
	if revoked.Status != inference.ToolResultSuccess {
		t.Fatalf("positive revoke=%+v", revoked)
	}
	delegations, err := service.AuthorityDelegations(context.Background())
	if err != nil || len(delegations) != 1 || delegations[0].RevokedAt == nil {
		t.Fatalf("delegations=%+v err=%v", delegations, err)
	}
}

func TestDelegationExpiryRevocationAndRestart(t *testing.T) {
	clock := time.Unix(1_851_000_000, 0).UTC()
	path := filepath.Join(t.TempDir(), "core.db")
	store, service, primaryCtx, ordinaryCtx, _ := delegatedAuthorityFixture(t, path, &clock, true)
	expires := clock.Add(time.Hour)
	grant, err := service.GrantDelegationAuthenticated(primaryCtx, peer.DelegationRequest{GranteePeerID: "ordinary", Action: peer.ActionScope{Capability: communication.Capability, Operation: communication.OperationSendText, Resource: "recipient"}, ExpiresAt: &expires}, "a sufficiently long bootstrap passphrase")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.IssueAuthorityAuthenticated(ordinaryCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: grant.Action}); err != nil {
		t.Fatal(err)
	}
	result, err := service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: grant.Action})
	if err != nil || result.Effect != peer.EffectiveProhibit {
		t.Fatalf("active=%+v err=%v", result, err)
	}
	clock = expires.Add(time.Second)
	result, err = service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: grant.Action})
	if err != nil || result.Effect != peer.EffectiveAllow || !result.DefaultAutonomy {
		t.Fatalf("expired=%+v err=%v", result, err)
	}
	store.Close()
	store, service, primaryCtx, ordinaryCtx, _ = delegatedAuthorityFixture(t, path, &clock, false)
	defer store.Close()
	result, err = service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: grant.Action})
	if err != nil || result.Effect != peer.EffectiveAllow {
		t.Fatalf("restart expired=%+v err=%v", result, err)
	}

	// A new generation can be granted; it does not reactivate the old decision.
	newGrant, err := service.GrantDelegationAuthenticated(primaryCtx, peer.DelegationRequest{GranteePeerID: "ordinary", Action: grant.Action}, "a sufficiently long bootstrap passphrase")
	if err != nil {
		t.Fatal(err)
	}
	result, _ = service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: grant.Action})
	if result.Effect != peer.EffectiveAllow || !result.DefaultAutonomy {
		t.Fatalf("old decision reactivated=%+v", result)
	}
	newDecision, err := service.IssueAuthorityAuthenticated(ordinaryCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: grant.Action})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.RevokeDelegationAuthenticated(primaryCtx, newGrant.DelegationID, "a sufficiently long bootstrap passphrase"); err != nil {
		t.Fatal(err)
	}
	if _, err = service.IssueAuthorityAuthenticated(ordinaryCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectRevoke, RevokesDecisionID: newDecision.DecisionID}); err == nil {
		t.Fatal("ordinary revocation succeeded after delegation revocation")
	}
	delegations, err := service.AuthorityDelegations(context.Background())
	if err != nil || len(delegations) != 2 || delegations[1].RevokedAt == nil {
		t.Fatalf("delegations=%+v err=%v", delegations, err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, service, _, _, _ = delegatedAuthorityFixture(t, path, &clock, false)
	defer store.Close()
	result, err = service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: grant.Action})
	if err != nil || result.Effect != peer.EffectiveAllow || !result.DefaultAutonomy {
		t.Fatalf("revocation restart=%+v err=%v", result, err)
	}
	delegations, err = service.AuthorityDelegations(context.Background())
	if err != nil || len(delegations) != 2 || delegations[1].RevokedAt == nil {
		t.Fatalf("restart delegations=%+v err=%v", delegations, err)
	}
}

func delegatedAuthorityFixture(t *testing.T, path string, clock *time.Time, initialize bool) (persistence.Store, *peer.Service, context.Context, context.Context, context.Context) {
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
	service, err := peer.NewService(store.(peer.Store), "doll", peer.WithClock(func() time.Time { return *clock }), peer.WithCredentialKey(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if initialize {
		primaryEvidence, e := service.ObserveGateway(context.Background(), "gateway", "test", "primary", *clock)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: primaryEvidence.EvidenceID, Passphrase: "a sufficiently long bootstrap passphrase"}); e != nil {
			t.Fatal(e)
		}
		for _, id := range []string{"ordinary", "other"} {
			evidence, observeErr := service.ObserveGateway(context.Background(), "gateway", "test", id, *clock)
			if observeErr != nil {
				t.Fatal(observeErr)
			}
			identity := peer.Identity{SchemaVersion: peer.SchemaVersion, ID: peer.ID(id), CreatedAt: *clock}
			if _, observeErr = service.Establish(context.Background(), identity, peer.BindingRequest{BindingID: "binding-" + id, PeerID: identity.ID, EvidenceID: evidence.EvidenceID}); observeErr != nil {
				t.Fatal(observeErr)
			}
			if _, _, _, observeErr = service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, Provenance: "test"}); observeErr != nil {
				t.Fatal(observeErr)
			}
		}
	}
	contextFor := func(subject string) context.Context {
		evidenceID := peer.GatewayEvidenceID("gateway", "test", subject)
		evidence, loadErr := store.(peer.Store).LoadPeerEvidence(context.Background(), "doll", evidenceID)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		resolution, resolveErr := service.ResolveEvidenceID(context.Background(), evidenceID)
		if resolveErr != nil || resolution.Binding == nil {
			t.Fatalf("resolution=%+v err=%v", resolution, resolveErr)
		}
		attribution := peer.NewInteractionAttribution(evidence)
		attribution.SetInitialRecognized(resolution.PeerID, resolution.Binding.BindingID)
		return peer.WithInteractionAttribution(context.Background(), attribution)
	}
	return store, service, contextFor("primary"), contextFor("ordinary"), contextFor("other")
}

func assertDelegatedSend(t *testing.T, executor *ToolExecutor, sender *communicationSender, recipient string, allowed bool) {
	t.Helper()
	before := len(sender.requests)
	tool := communicationTool()
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "send-" + recipient, Name: tool.Name, Arguments: map[string]any{"recipient_principal_id": recipient, "text": "hello"}}, &tool)
	if allowed && (result.Status != inference.ToolResultSuccess || len(sender.requests) != before+1) {
		t.Fatalf("allowed %s result=%+v sends=%d", recipient, result, len(sender.requests))
	}
	if !allowed && (result.Status != inference.ToolResultFailure || len(sender.requests) != before) {
		t.Fatalf("denied %s result=%+v sends=%d", recipient, result, len(sender.requests))
	}
}
