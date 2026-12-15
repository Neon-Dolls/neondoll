package dollmind

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Config"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type permissionPolicy struct {
	mu       sync.Mutex
	decision actionpolicy.Decision
}

type mutablePermissionClock struct{ now *time.Time }

func (clock mutablePermissionClock) Now() time.Time { return *clock.now }

type advanceClockAuthority struct {
	now *time.Time
	to  time.Time
}

func (authority *advanceClockAuthority) Evaluate(body.AuthorityRequest) body.AuthorityResult {
	*authority.now = authority.to
	return body.AuthorityResult{Decision: body.AuthorityAllow}
}

func TestOneTimeApprovalConsumptionBindsPersistedRequestAndSurvivesRestart(t *testing.T) {
	database := filepath.Join(t.TempDir(), "core.db")
	store, err := persistence.NewStore(database)
	if err != nil {
		t.Fatal(err)
	}
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	primary := testPrimaryService(t, store, "doll", "owner")
	candidate := &resolverBody{id: "one-time"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"one-time": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(primary), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "caller-tool-id", Arguments: map[string]any{"value": "persisted"}}, echoTool(""))
	if result.Error == nil || result.Error.PermissionRequestID == "" {
		t.Fatalf("approval result=%#v", result)
	}
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	approved, err := requests.Approve(context.Background(), id, "owner")
	if err != nil {
		t.Fatal(err)
	}
	// A caller-controlled continuation copy cannot change the persisted action.
	approved.Arguments = json.RawMessage(`{"value":"altered"}`)
	approved.Correlation.ToolCallID = "altered-attempt"
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 || candidate.lastArguments["value"] != "persisted" {
		t.Fatalf("executions=%d arguments=%#v", candidate.executions, candidate.lastArguments)
	}
	decisions, err := primary.AuthorityDecisions(context.Background())
	if err != nil || len(decisions) != 1 || decisions[0].Use != peer.GrantOneTime || decisions[0].CorrelationID != string(id) {
		t.Fatalf("decisions=%#v error=%v", decisions, err)
	}
	authority, err := primary.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: peer.ActionScope{Capability: "test.echo", Operation: "run"}, CorrelationID: string(id), AttemptID: "another-attempt", RequireExplicitApproval: true})
	if err != nil || authority.Effect != peer.EffectiveRequireApproval {
		t.Fatalf("spent authority=%#v error=%v", authority, err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := persistence.NewStore(database)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restartedRequests := permissionrequest.New(reopened.(permissionrequest.Store), policy)
	restartedPrimary, err := peer.NewService(reopened.(peer.Store), "doll")
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"one-time": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(restartedPrimary), WithPermissionRequests(restartedRequests, time.Hour))
	if err = restarted.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 {
		t.Fatalf("restart replay dispatched %d times", candidate.executions)
	}
}

func TestReusableApprovalSurvivesRestartAndRemainsExactScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	service := testPrimaryService(t, store, "doll", "owner")
	candidate := &resolverBody{id: "reusable"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	authority := &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"reusable": {Decision: body.AuthorityAllow}}}
	executor := NewToolExecutor(registry, body.NewGuard(registry, authority), policy, "doll", WithPeerRelationships(service), WithPermissionRequests(requests, time.Hour))
	first := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "first"}, echoTool(""))
	id := permissionrequest.ID(first.Error.PermissionRequestID)
	now := time.Now().UTC()
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "test", "owner", now)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := service.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	if err != nil || resolved.Binding == nil {
		t.Fatalf("resolution=%#v error=%v", resolved, err)
	}
	attribution := peer.NewInteractionAttribution(evidence)
	attribution.SetInitialRecognized("owner", resolved.Binding.BindingID)
	authenticated := peer.WithInteractionAttribution(context.Background(), attribution)
	grant, err := service.ApprovePermissionForFutureAuthenticated(authenticated, string(id), nil)
	if err != nil || grant.Use != peer.GrantReusable || grant.ExpiresAt != nil {
		t.Fatalf("grant=%#v error=%v", grant, err)
	}
	approved, err := requests.Get(context.Background(), id)
	if err != nil || approved.ApprovalUse != peer.GrantReusable {
		t.Fatalf("approved=%#v error=%v", approved, err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 {
		t.Fatalf("initial executions=%d", candidate.executions)
	}
	if records, listErr := service.AuthorityDecisions(context.Background()); listErr != nil || len(records) != 1 || records[0].DecisionID != grant.DecisionID {
		t.Fatalf("reusable continuation created extra authority records: %#v error=%v", records, listErr)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restartedService, err := peer.NewService(reopened.(peer.Store), "doll")
	if err != nil {
		t.Fatal(err)
	}
	restartedRequests := permissionrequest.New(reopened.(permissionrequest.Store), policy)
	restarted := NewToolExecutor(registry, body.NewGuard(registry, authority), policy, "doll", WithPeerRelationships(restartedService), WithPermissionRequests(restartedRequests, time.Hour))
	second := restarted.ExecuteCall(context.Background(), inference.ToolCall{ID: "second"}, echoTool(""))
	if second.Status != inference.ToolResultSuccess || candidate.executions != 2 {
		t.Fatalf("second=%#v executions=%d", second, candidate.executions)
	}
	different := echoTool("")
	different.OperationID = "other"
	different.Name = "test.echo__other"
	result := restarted.ExecuteCall(context.Background(), inference.ToolCall{ID: "different"}, different)
	if result.Error == nil || result.Error.Code != "approval_required" {
		t.Fatalf("different scope=%#v", result)
	}
	refreshed, err := restartedService.ObserveGateway(context.Background(), "gateway", "test", "owner", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := restartedService.ResolveEvidenceID(context.Background(), refreshed.EvidenceID)
	if err != nil || resolution.Binding == nil {
		t.Fatal(err)
	}
	restartedAttribution := peer.NewInteractionAttribution(refreshed)
	restartedAttribution.SetInitialRecognized("owner", resolution.Binding.BindingID)
	if _, err = restartedService.IssuePrimaryAuthorityAuthenticated(peer.WithInteractionAttribution(context.Background(), restartedAttribution), peer.PrimaryAuthorityRequest{Effect: peer.EffectRevoke, RevokesDecisionID: grant.DecisionID}); err != nil {
		t.Fatal(err)
	}
	afterRevoke := restarted.ExecuteCall(context.Background(), inference.ToolCall{ID: "after-revoke"}, echoTool(""))
	if afterRevoke.Error == nil || afterRevoke.Error.Code != "approval_required" {
		t.Fatalf("revoked grant result=%#v", afterRevoke)
	}
}

func TestReusableFinalDispatchExpiryPersistsAuthorityClockAcrossRollbackAndRestart(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second)
	clock := base
	path := filepath.Join(t.TempDir(), "core.db")
	store, service, authenticated := rollbackAuthorityService(t, path, &clock, true)
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.NewWithClock(store.(permissionrequest.Store), policy, mutablePermissionClock{now: &clock})
	candidate := &resolverBody{id: "expiry-race"}
	registry := body.NewRegistry()
	if err := registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	expires := base.Add(30 * time.Minute)
	guardAuthority := &advanceClockAuthority{now: &clock, to: expires.Add(time.Minute)}
	executor := NewToolExecutor(registry, body.NewGuard(registry, guardAuthority), policy, "doll", WithPeerRelationships(service), WithPermissionRequests(requests, time.Hour))
	first := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "expiry-race-request"}, echoTool(""))
	if first.Error == nil || first.Error.PermissionRequestID == "" {
		t.Fatalf("request=%#v", first)
	}
	id := permissionrequest.ID(first.Error.PermissionRequestID)
	grant, err := service.ApprovePermissionForFutureAuthenticated(authenticated, string(id), &expires)
	if err != nil || grant.ExpiresAt == nil {
		t.Fatalf("grant=%#v error=%v", grant, err)
	}
	approved, err := requests.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 0 {
		t.Fatalf("expired final check dispatched %d times", candidate.executions)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}

	clock = base.Add(-time.Hour)
	reopened, restartedService, _ := rollbackAuthorityService(t, path, &clock, false)
	defer reopened.Close()
	restartedRequests := permissionrequest.NewWithClock(reopened.(permissionrequest.Store), policy, mutablePermissionClock{now: &clock})
	restarted := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{candidate.id: {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(restartedService), WithPermissionRequests(restartedRequests, time.Hour))
	rolledBack := restarted.ExecuteCall(context.Background(), inference.ToolCall{ID: "after-rollback"}, echoTool(""))
	if rolledBack.Error == nil || rolledBack.Error.Code != "approval_required" || candidate.executions != 0 {
		t.Fatalf("rollback result=%#v executions=%d", rolledBack, candidate.executions)
	}
	clock = expires.Add(time.Minute)
	advanced := restarted.ExecuteCall(context.Background(), inference.ToolCall{ID: "after-catch-up"}, echoTool(""))
	if advanced.Error == nil || advanced.Error.Code != "approval_required" || candidate.executions != 0 {
		t.Fatalf("advanced result=%#v executions=%d", advanced, candidate.executions)
	}
}

func TestApprovedContinuationBodyUnavailableAtGuardDoesNotSpendApproval(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	primary := testPrimaryService(t, store, "doll", "owner")
	candidate := &resolverBody{id: "guard-unavailable", unavailableOnGuard: true}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"guard-unavailable": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(primary), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "guard-race"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	approved, err := requests.Approve(context.Background(), id, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	stored, err := requests.Get(context.Background(), id)
	if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationReady {
		t.Fatalf("stored=%#v error=%v", stored, err)
	}
	if candidate.executions != 0 {
		t.Fatalf("executions=%d", candidate.executions)
	}
	if decisions, err := primary.AuthorityDecisions(context.Background()); err != nil || len(decisions) != 0 {
		t.Fatalf("decisions=%#v error=%v", decisions, err)
	}
}

func TestApprovedContinuationFallbackUsesOneConsumption(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	primary := testPrimaryService(t, store, "doll", "owner")
	first := &resolverBody{id: "a-fails", executionError: errors.New("reported failure")}
	second := &resolverBody{id: "b-succeeds"}
	registry := body.NewRegistry()
	if err = registry.Register(first); err != nil {
		t.Fatal(err)
	}
	if err = registry.Register(second); err != nil {
		t.Fatal(err)
	}
	authority := &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"a-fails": {Decision: body.AuthorityAllow}, "b-succeeds": {Decision: body.AuthorityAllow}}}
	executor := NewToolExecutor(registry, body.NewGuard(registry, authority), policy, "doll", WithPeerRelationships(primary), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "fallback"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	approved, err := requests.Approve(context.Background(), id, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if first.executions != 1 || second.executions != 1 {
		t.Fatalf("executions first=%d second=%d", first.executions, second.executions)
	}
	stored, err := requests.Get(context.Background(), id)
	if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationSucceeded {
		t.Fatalf("stored=%#v error=%v", stored, err)
	}
	decisions, err := primary.AuthorityDecisions(context.Background())
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions=%#v error=%v", decisions, err)
	}
}

func TestRolledBackDispatchCommitRetriesWithoutRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	primary := testPrimaryService(t, store, "doll", "owner")
	candidate := &resolverBody{id: "retry-after-rollback"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"retry-after-rollback": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(primary), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "rollback"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	approved, err := requests.Approve(context.Background(), id, "owner")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_consumption BEFORE INSERT ON peer_approval_consumptions BEGIN SELECT RAISE(FAIL,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	stored, err := requests.Get(context.Background(), id)
	if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationReady || candidate.executions != 0 {
		t.Fatalf("stored=%#v executions=%d error=%v", stored, candidate.executions, err)
	}
	if decisions, _ := primary.AuthorityDecisions(context.Background()); len(decisions) != 0 {
		t.Fatalf("rolled-back decisions=%#v", decisions)
	}
	if _, err = db.Exec(`DROP TRIGGER reject_consumption`); err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 {
		t.Fatalf("executions=%d", candidate.executions)
	}
}

func TestStartupReplayStalePrimaryDoesNotBlockLaterApproval(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	service := testPrimaryService(t, store, "doll", "owner")
	candidate := &resolverBody{id: "valid-after-stale"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"valid-after-stale": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(service), WithPermissionRequests(requests, time.Hour))
	notifier := &permissionNotifier{failures: 100}
	executor.SetPermissionResolutionNotifier(notifier)
	staleResult := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "stale"}, echoTool(""))
	staleID := permissionrequest.ID(staleResult.Error.PermissionRequestID)
	if _, err = requests.Approve(context.Background(), staleID, "owner"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "test", "next-primary", now)
	if err != nil {
		t.Fatal(err)
	}
	next, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.Primary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	event := peer.PrimaryEvent{SchemaVersion: peer.SchemaVersion, EventID: "test-transfer", Type: peer.PrimaryTransfer, At: now.Add(time.Second), TieBreaker: "test-transfer", ActorKind: peer.ActorPeer, ActorPeerID: state.PeerID, PeerID: state.PeerID, TargetPeerID: next.ID, Assurance: peer.AssuranceReverified, Provenance: "test"}
	if _, err = store.(peer.Store).ApplyPrimaryEvent(context.Background(), "doll", event, state.LastEventID); err != nil {
		t.Fatal(err)
	}
	validResult := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "valid"}, echoTool(""))
	validID := permissionrequest.ID(validResult.Error.PermissionRequestID)
	if _, err = requests.Approve(context.Background(), validID, string(next.ID)); err != nil {
		t.Fatal(err)
	}
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	stale, err := requests.Get(context.Background(), staleID)
	if err != nil || stale.ContinuationStatus != permissionrequest.ContinuationFailed || stale.NotificationStatus != permissionrequest.NotificationPending {
		t.Fatalf("stale=%#v error=%v", stale, err)
	}
	valid, err := requests.Get(context.Background(), validID)
	if err != nil || valid.ContinuationStatus != permissionrequest.ContinuationSucceeded || candidate.executions != 1 {
		t.Fatalf("valid=%#v executions=%d error=%v", valid, candidate.executions, err)
	}
	decisions, err := service.AuthorityDecisions(context.Background())
	if err != nil || len(decisions) != 1 || decisions[0].CorrelationID != string(validID) {
		t.Fatalf("decisions=%#v error=%v", decisions, err)
	}
	notifier.mu.Lock()
	notifier.failures = 0
	notifier.mu.Unlock()
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 {
		t.Fatalf("notification retry redispatched action %d times", candidate.executions)
	}
	delivered := false
	notifier.mu.Lock()
	deliveredRequests := append([]permissionrequest.ID(nil), notifier.requests...)
	notifier.mu.Unlock()
	for _, id := range deliveredRequests {
		delivered = delivered || id == staleID
	}
	if !delivered {
		t.Fatalf("stale outcome was not delivered after notifier recovery: %#v", deliveredRequests)
	}
}

func TestTransientPrimaryStateReadFailureLeavesApprovalRetryable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	primary := testPrimaryService(t, store, "doll", "owner")
	candidate := &resolverBody{id: "primary-read-retry"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"primary-read-retry": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(primary), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "primary-read"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	approved, err := requests.Approve(context.Background(), id, "owner")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var stateJSON string
	if err = db.QueryRow(`SELECT state_json FROM peer_primary_state WHERE doll_id='doll'`).Scan(&stateJSON); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE peer_primary_state SET state_json='{' WHERE doll_id='doll'`); err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	stored, err := requests.Get(context.Background(), id)
	if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationReady || stored.NotificationStatus != permissionrequest.NotificationNone || candidate.executions != 0 {
		t.Fatalf("stored=%#v executions=%d error=%v", stored, candidate.executions, err)
	}
	if decisions, _ := primary.AuthorityDecisions(context.Background()); len(decisions) != 0 {
		t.Fatalf("read failure spent approval: %#v", decisions)
	}
	if _, err = db.Exec(`UPDATE peer_primary_state SET state_json=? WHERE doll_id='doll'`, stateJSON); err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 {
		t.Fatalf("executions=%d", candidate.executions)
	}
}

func (policy *permissionPolicy) Evaluate(actionpolicy.Request) actionpolicy.Result {
	policy.mu.Lock()
	defer policy.mu.Unlock()
	return actionpolicy.Result{Decision: policy.decision, Message: "Owner approval required"}
}

func (policy *permissionPolicy) set(decision actionpolicy.Decision) {
	policy.mu.Lock()
	policy.decision = decision
	policy.mu.Unlock()
}

type permissionNotifier struct {
	mu       sync.Mutex
	requests []permissionrequest.ID
	outcomes []permissionrequest.ContinuationOutcome
	failures int
}

type recoveryStore struct {
	permissionrequest.Store
	mu        sync.Mutex
	calls     int
	active    int
	maxActive int
	failures  int
	started   chan struct{}
	startOnce sync.Once
	release   chan struct{}
}

var errInjectedNotificationRequeue = errors.New("injected notification requeue persistence failure")

type dispatchNotificationFailureStore struct {
	permissionrequest.Store
	branch      string
	failRequeue bool
}

func (store *dispatchNotificationFailureStore) CommitPermissionContinuationDispatch(ctx context.Context, id permissionrequest.ID, at time.Time) (*peer.ApprovalConsumption, error) {
	if store.branch == "stale" {
		return nil, peer.ErrStalePrimary
	}
	consumption, err := store.Store.(permissionrequest.DispatchStore).CommitPermissionContinuationDispatch(ctx, id, at)
	if err != nil {
		return nil, err
	}
	return consumption, errors.New("injected uncertain commit result")
}

func (store *dispatchNotificationFailureStore) CommitReusablePermissionContinuationDispatch(ctx context.Context, id permissionrequest.ID, at time.Time) error {
	return store.Store.(permissionrequest.DispatchStore).CommitReusablePermissionContinuationDispatch(ctx, id, at)
}

func (store *dispatchNotificationFailureStore) ReleasePermissionOutcomeNotification(ctx context.Context, id permissionrequest.ID, message string, at time.Time) (bool, error) {
	if store.failRequeue {
		return false, errInjectedNotificationRequeue
	}
	return store.Store.ReleasePermissionOutcomeNotification(ctx, id, message, at)
}

func TestDispatchFailureNotificationReplayClassification(t *testing.T) {
	for _, test := range []struct {
		name        string
		branch      string
		failRequeue bool
	}{
		{name: "stale durably requeued", branch: "stale"},
		{name: "stale requeue persistence failure", branch: "stale", failRequeue: true},
		{name: "ambiguous durably requeued", branch: "ambiguous"},
		{name: "ambiguous requeue persistence failure", branch: "ambiguous", failRequeue: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer base.Close()
			policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
			wrapped := &dispatchNotificationFailureStore{Store: base.(permissionrequest.Store), branch: test.branch, failRequeue: test.failRequeue}
			requests := permissionrequest.New(wrapped, policy)
			primary := testPrimaryService(t, base, "doll", "owner")
			candidate := &resolverBody{id: body.BodyID("never-dispatch-" + test.branch)}
			registry := body.NewRegistry()
			if err = registry.Register(candidate); err != nil {
				t.Fatal(err)
			}
			authority := &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{candidate.id: {Decision: body.AuthorityAllow}}}
			executor := NewToolExecutor(registry, body.NewGuard(registry, authority), policy, "doll", WithPeerRelationships(primary), WithPermissionRequests(requests, time.Hour))
			executor.SetPermissionResolutionNotifier(&permissionNotifier{failures: 100})
			result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "notification-" + test.branch}, echoTool(""))
			id := permissionrequest.ID(result.Error.PermissionRequestID)
			if _, err = requests.Approve(context.Background(), id, "owner"); err != nil {
				t.Fatal(err)
			}
			err = executor.ReplayPermissionResolutions(context.Background())
			if test.failRequeue {
				if !errors.Is(err, errInjectedNotificationRequeue) {
					t.Fatalf("error=%v, want persistence failure", err)
				}
			} else if err != nil {
				t.Fatalf("durably requeued delivery blocked replay: %v", err)
			}
			if candidate.executions != 0 {
				t.Fatalf("action dispatched %d times", candidate.executions)
			}
		})
	}
}

func (store *recoveryStore) RecoverInterruptedPermissionContinuations(ctx context.Context, result json.RawMessage, at time.Time) (int64, error) {
	store.mu.Lock()
	store.calls++
	store.active++
	if store.active > store.maxActive {
		store.maxActive = store.active
	}
	fail := store.failures > 0
	if fail {
		store.failures--
	}
	started, release := store.started, store.release
	store.mu.Unlock()
	if started != nil {
		store.startOnce.Do(func() { close(started) })
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			store.finishRecoveryCall()
			return 0, ctx.Err()
		}
	}
	defer store.finishRecoveryCall()
	if fail {
		return 0, errors.New("transient recovery failure")
	}
	return store.Store.RecoverInterruptedPermissionContinuations(ctx, result, at)
}

func (store *recoveryStore) finishRecoveryCall() {
	store.mu.Lock()
	store.active--
	store.mu.Unlock()
}

func (store *recoveryStore) snapshot() (calls, maxActive int) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.calls, store.maxActive
}

func newRecoveryExecutor(t *testing.T, store permissionrequest.Store) (*ToolExecutor, *permissionrequest.Manager) {
	t.Helper()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store, policy)
	registry := body.NewRegistry()
	return NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), policy, "doll",
		WithPermissionRequests(requests, time.Hour)), requests
}

func (notifier *permissionNotifier) NotifyPermissionResolution(_ context.Context, _ string, request *permissionrequest.Request, outcome permissionrequest.ContinuationOutcome) error {
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if notifier.failures > 0 {
		notifier.failures--
		return errors.New("cognition unavailable")
	}
	notifier.requests = append(notifier.requests, request.ID)
	notifier.outcomes = append(notifier.outcomes, outcome)
	return nil
}

func TestPermissionOutcomeNotificationRetriesWithoutRepeatingExecution(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	candidate := &resolverBody{id: "once"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"once": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(testPrimaryService(t, store, "doll", "owner")), WithPermissionRequests(requests, time.Hour))
	notifier := &permissionNotifier{failures: 1}
	executor.SetPermissionResolutionNotifier(notifier)
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "call"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	resolved, err := requests.Approve(context.Background(), id, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), resolved); err == nil {
		t.Fatal("expected notification failure")
	}
	if candidate.executions != 1 {
		t.Fatalf("executions=%d", candidate.executions)
	}
	stored, err := requests.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ContinuationStatus != permissionrequest.ContinuationSucceeded || stored.NotificationStatus != permissionrequest.NotificationPending {
		t.Fatalf("stored=%#v", stored)
	}
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 {
		t.Fatalf("notification retry repeated execution: %d", candidate.executions)
	}
	stored, err = requests.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.NotificationStatus != permissionrequest.NotificationDelivered || len(notifier.outcomes) != 1 {
		t.Fatalf("stored=%#v outcomes=%#v", stored, notifier.outcomes)
	}
	if err = executor.HandlePermissionResolution(context.Background(), resolved); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 || len(notifier.outcomes) != 1 {
		t.Fatalf("replay executions=%d outcomes=%d", candidate.executions, len(notifier.outcomes))
	}
}

func TestPermissionRecoveryInitializationRetriesAfterFailure(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	wrapped := &recoveryStore{Store: store.(permissionrequest.Store), failures: 1}
	executor, _ := newRecoveryExecutor(t, wrapped)
	if err = executor.ReplayPermissionResolutions(context.Background()); err == nil {
		t.Fatal("first recovery unexpectedly succeeded")
	}
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls, _ := wrapped.snapshot(); calls != 2 {
		t.Fatalf("recovery calls=%d, want failed attempt plus one success", calls)
	}
}

func TestPermissionRecoveryInitializationRetriesAfterCanceledContext(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	wrapped := &recoveryStore{Store: store.(permissionrequest.Store)}
	executor, _ := newRecoveryExecutor(t, wrapped)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err = executor.ReplayPermissionResolutions(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled recovery error=%v", err)
	}
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls, _ := wrapped.snapshot(); calls != 2 {
		t.Fatalf("recovery calls=%d, want retry after cancellation", calls)
	}
}

func TestPermissionRecoveryInitializationSerializesConcurrentCallers(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	wrapped := &recoveryStore{Store: store.(permissionrequest.Store), started: make(chan struct{}), release: make(chan struct{})}
	executor, _ := newRecoveryExecutor(t, wrapped)
	errorsSeen := make(chan error, 8)
	for range 8 {
		go func() { errorsSeen <- executor.ReplayPermissionResolutions(context.Background()) }()
	}
	select {
	case <-wrapped.started:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not start")
	}
	close(wrapped.release)
	for range 8 {
		if replayErr := <-errorsSeen; replayErr != nil {
			t.Fatal(replayErr)
		}
	}
	if calls, maxActive := wrapped.snapshot(); calls != 1 || maxActive != 1 {
		t.Fatalf("recovery calls=%d max concurrent=%d, want 1/1", calls, maxActive)
	}
}

func TestRestartMarksClaimedApprovedContinuationAmbiguousWithoutReexecution(t *testing.T) {
	database := filepath.Join(t.TempDir(), "core.db")
	store, err := persistence.NewStore(database)
	if err != nil {
		t.Fatal(err)
	}
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	candidate := &resolverBody{id: "must-not-replay"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"must-not-replay": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPeerRelationships(testPrimaryService(t, store, "doll", "owner")), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "call"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	if _, err = requests.Approve(context.Background(), id, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err = requests.ClaimContinuation(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err = requests.CommitContinuationDispatch(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := persistence.NewStore(database)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restartedRequests := permissionrequest.New(reopened.(permissionrequest.Store), policy)
	restarted := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"must-not-replay": {Decision: body.AuthorityAllow}}}), policy, "doll", WithPermissionRequests(restartedRequests, time.Hour))
	notifier := &permissionNotifier{}
	restarted.SetPermissionResolutionNotifier(notifier)
	var wg sync.WaitGroup
	errorsSeen := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errorsSeen <- restarted.ReplayPermissionResolutions(context.Background())
		}()
	}
	wg.Wait()
	close(errorsSeen)
	for replayErr := range errorsSeen {
		if replayErr != nil {
			t.Fatal(replayErr)
		}
	}
	if candidate.executions != 0 {
		t.Fatalf("ambiguous action replayed %d times", candidate.executions)
	}
	stored, err := restartedRequests.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var outcome permissionrequest.ContinuationOutcome
	if err = json.Unmarshal(stored.ContinuationResult, &outcome); err != nil {
		t.Fatal(err)
	}
	if stored.ContinuationStatus != permissionrequest.ContinuationFailed || outcome.ErrorCode != "execution_outcome_ambiguous" {
		t.Fatalf("recovered continuation=%#v outcome=%#v", stored, outcome)
	}
	if len(notifier.outcomes) != 1 {
		t.Fatalf("outcome notifications=%d, want 1", len(notifier.outcomes))
	}
}

func TestApprovedContinuationWaitsForTemporarilyUnavailableBody(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	registry := body.NewRegistry()
	authority := &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{"returning": {Decision: body.AuthorityAllow}}}
	executor := NewToolExecutor(registry, body.NewGuard(registry, authority), policy, "doll", WithPeerRelationships(testPrimaryService(t, store, "doll", "owner")), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "call"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	approved, err := requests.Approve(context.Background(), id, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	stored, err := requests.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ContinuationStatus != permissionrequest.ContinuationReady {
		t.Fatalf("unavailable continuation status=%q, want ready", stored.ContinuationStatus)
	}
	candidate := &resolverBody{id: "returning"}
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	notifier := &permissionNotifier{}
	executor.SetPermissionResolutionNotifier(notifier)
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 1 {
		t.Fatalf("executions after Body return=%d, want 1", candidate.executions)
	}
	stored, err = requests.Get(context.Background(), id)
	if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationSucceeded {
		t.Fatalf("completed continuation=%#v error=%v", stored, err)
	}
}

func TestRestartSafelyRecoversClaimedDeniedContinuation(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	candidate := &resolverBody{id: "never-run"}
	registry := body.NewRegistry()
	if err = registry.Register(candidate); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), policy, "doll",
		WithPeerRelationships(testPrimaryService(t, store, "doll", "owner")), WithPermissionRequests(requests, time.Hour))
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "denied-call"}, echoTool(""))
	id := permissionrequest.ID(result.Error.PermissionRequestID)
	if _, err = requests.Deny(context.Background(), id, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err = requests.ClaimContinuation(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	notifier := &permissionNotifier{}
	executor.SetPermissionResolutionNotifier(notifier)
	if err = executor.ReplayPermissionResolutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if candidate.executions != 0 {
		t.Fatalf("denied continuation executed %d times", candidate.executions)
	}
	stored, err := requests.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var outcome permissionrequest.ContinuationOutcome
	if err = json.Unmarshal(stored.ContinuationResult, &outcome); err != nil {
		t.Fatal(err)
	}
	if stored.ContinuationStatus != permissionrequest.ContinuationFailed || outcome.ErrorCode != "primary_denied" {
		t.Fatalf("denied recovery=%#v outcome=%#v", stored, outcome)
	}
}

func TestPulseAutonomousActionCreatesDurableApprovalAndResumesAfterRestart(t *testing.T) {
	database := filepath.Join(t.TempDir(), "core.db")
	store, err := persistence.NewStore(database)
	if err != nil {
		t.Fatal(err)
	}
	policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
	requests := permissionrequest.New(store.(permissionrequest.Store), policy)
	bodyFixture := &resolverBody{id: "approval-body"}
	registry := body.NewRegistry()
	if err = registry.Register(bodyFixture); err != nil {
		t.Fatal(err)
	}
	authority := &recordingAuthority{results: map[body.BodyID]body.AuthorityResult{
		bodyFixture.id: {Decision: body.AuthorityAllow},
	}}
	executor := NewToolExecutor(registry, body.NewGuard(registry, authority), policy, "autonomous-doll",
		WithPeerRelationships(testPrimaryService(t, store, "autonomous-doll", "owner")), WithPermissionRequests(requests, time.Hour))
	provider := &toolContextProvider{responses: []*inference.Response{
		{Content: `{"summary":"act autonomously","matters":true,"reason":"goal requires action"}`},
		{ToolCalls: []inference.ToolCall{{ID: "pulse-action", Name: "test.echo__run", Arguments: map[string]any{"value": "hello"}}}},
		{Content: makePlanJSON("approval requested")},
	}}
	model := testModelConfiguration("permission-plan", inference.DefaultModelContextBudget())
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "autonomous-doll", CanonicalName: "Autonomous"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), &orientMockAPI{state: state},
		WithModelConfiguration(model),
		WithTaskModelConfiguration(config.InferenceTaskOrient, provider, model),
		WithTaskModelConfiguration(config.InferenceTaskPlan, provider, model),
		WithToolExecutor(executor))
	if err = scheduler.EnterPulseWake(context.Background(), pulse.PulseWake{Pressure: 0.9, EffectivePressure: 0.8}); err != nil {
		t.Fatal(err)
	}
	if bodyFixture.executions != 0 {
		t.Fatalf("Body executed before approval %d times", bodyFixture.executions)
	}
	pending, err := requests.ListPending(context.Background())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%#v error=%v", pending, err)
	}
	request := pending[0]
	if request.Correlation.CognitiveRunID == "" || request.Correlation.ToolCallID != "pulse-action" || request.ContinuationStatus != permissionrequest.ContinuationWaiting {
		t.Fatalf("request=%#v", request)
	}
	if len(provider.requests) != 3 || len(messageToolResults(provider.requests[2].Messages)) != 1 {
		t.Fatalf("provider requests=%#v", provider.requests)
	}
	toolResult := messageToolResults(provider.requests[2].Messages)[0]
	if toolResult.Error == nil || toolResult.Error.PermissionRequestID != string(request.ID) {
		t.Fatalf("approval tool result=%#v", toolResult)
	}

	approved, err := requests.Approve(context.Background(), request.ID, "owner")
	if err != nil || approved.ContinuationStatus != permissionrequest.ContinuationReady {
		t.Fatalf("approved=%#v error=%v", approved, err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := persistence.NewStore(database)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restartedRequests := permissionrequest.New(reopened.(permissionrequest.Store), policy)
	restartedExecutor := NewToolExecutor(registry, body.NewGuard(registry, authority), policy, "autonomous-doll",
		WithPermissionRequests(restartedRequests, time.Hour))
	notifier := &permissionNotifier{}
	restartedExecutor.SetPermissionResolutionNotifier(notifier)
	if err = restartedExecutor.ResumeReadyPermissions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if bodyFixture.executions != 1 {
		t.Fatalf("approved Body executions=%d", bodyFixture.executions)
	}
	if err = restartedExecutor.HandlePermissionResolution(context.Background(), approved); err != nil {
		t.Fatal(err)
	}
	if bodyFixture.executions != 1 {
		t.Fatalf("replayed decision executed Body %d times", bodyFixture.executions)
	}
	stored, err := restartedRequests.Get(context.Background(), request.ID)
	if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationSucceeded {
		t.Fatalf("stored=%#v error=%v", stored, err)
	}
	if len(notifier.outcomes) != 1 || !notifier.outcomes[0].Success {
		t.Fatalf("notifications=%#v", notifier.outcomes)
	}
}

func TestPermissionContinuationRechecksPolicyAndDenialNeverDispatches(t *testing.T) {
	for _, test := range []struct {
		name     string
		decision permissionrequest.Decision
		mutate   actionpolicy.Decision
		code     string
	}{
		{name: "primary denial", decision: permissionrequest.DecisionDeny, mutate: actionpolicy.DecisionRequireApproval, code: "primary_denied"},
		{name: "policy becomes prohibited", decision: permissionrequest.DecisionApprove, mutate: actionpolicy.DecisionDeny, code: "action_denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			policy := &permissionPolicy{decision: actionpolicy.DecisionRequireApproval}
			requests := permissionrequest.New(store.(permissionrequest.Store), policy)
			candidate := &resolverBody{id: "never-execute"}
			registry := body.NewRegistry()
			if err = registry.Register(candidate); err != nil {
				t.Fatal(err)
			}
			executor := NewToolExecutor(registry, body.NewGuard(registry, &recordingAuthority{}), policy, "doll",
				WithPeerRelationships(testPrimaryService(t, store, "doll", "owner")), WithPermissionRequests(requests, time.Hour))
			notifier := &permissionNotifier{}
			executor.SetPermissionResolutionNotifier(notifier)
			result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "call"}, echoTool(""))
			if result.Error == nil || result.Error.PermissionRequestID == "" {
				t.Fatalf("request result=%#v", result)
			}
			id := permissionrequest.ID(result.Error.PermissionRequestID)
			policy.set(test.mutate)
			var resolved *permissionrequest.Request
			if test.decision == permissionrequest.DecisionApprove {
				resolved, err = requests.Approve(context.Background(), id, "owner")
			} else {
				resolved, err = requests.Deny(context.Background(), id, "owner")
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = executor.HandlePermissionResolution(context.Background(), resolved); err != nil {
				t.Fatal(err)
			}
			if candidate.executions != 0 {
				t.Fatalf("prohibited action executed %d times", candidate.executions)
			}
			stored, err := requests.Get(context.Background(), id)
			if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationFailed {
				t.Fatalf("stored=%#v error=%v", stored, err)
			}
			var outcome permissionrequest.ContinuationOutcome
			if err = json.Unmarshal(stored.ContinuationResult, &outcome); err != nil || outcome.ErrorCode != test.code {
				t.Fatalf("outcome=%#v error=%v", outcome, err)
			}
			if len(notifier.outcomes) != 1 || notifier.outcomes[0].ErrorCode != test.code {
				t.Fatalf("notifications=%#v", notifier.outcomes)
			}
		})
	}
}
