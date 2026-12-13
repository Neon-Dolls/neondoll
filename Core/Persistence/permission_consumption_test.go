package persistence_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	permissionrequest "github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
)

type approvalPolicy struct{}

func (approvalPolicy) Evaluate(actionpolicy.Request) actionpolicy.Result {
	return actionpolicy.Result{Decision: actionpolicy.DecisionRequireApproval}
}

func TestPermissionDispatchConsumptionRollbackIsAtomic(t *testing.T) {
	store, service, _, now, path := authorityFixture(t)
	defer store.Close()
	primary, err := service.Primary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	manager := permissionrequest.New(store.(permissionrequest.Store), approvalPolicy{})
	arguments, _ := json.Marshal(map[string]any{"value": "kept"})
	request, err := manager.Create(context.Background(), permissionrequest.CreateRequest{DollID: "doll", RecipientPeerID: string(primary.PeerID),
		Origin: permissionrequest.OriginPolicyRequired, Action: "test.echo__run", Capability: "test.echo", Operation: "run",
		Arguments: arguments, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Approve(context.Background(), request.ID, string(primary.PeerID)); err != nil {
		t.Fatal(err)
	}
	if _, err = manager.ClaimContinuation(context.Background(), request.ID); err != nil {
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
	if _, err = manager.CommitContinuationDispatch(context.Background(), request.ID); err == nil {
		t.Fatal("injected consumption commit succeeded")
	}
	stored, err := manager.Get(context.Background(), request.ID)
	if err != nil || stored.ContinuationStatus != permissionrequest.ContinuationClaimed {
		t.Fatalf("request=%#v error=%v", stored, err)
	}
	decisions, err := service.AuthorityDecisions(context.Background())
	if err != nil || len(decisions) != 0 {
		t.Fatalf("rolled-back decisions=%#v error=%v", decisions, err)
	}
	if _, err = db.Exec(`DROP TRIGGER reject_consumption`); err != nil {
		t.Fatal(err)
	}
	consumption, err := manager.CommitContinuationDispatch(context.Background(), request.ID)
	if err != nil || consumption.DecisionID != permissionrequest.ApprovalDecisionID(request.ID) {
		t.Fatalf("consumption=%#v error=%v", consumption, err)
	}
	authority, err := service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: peer.ActionScope{Capability: "test.echo", Operation: "run"}, CorrelationID: string(request.ID), AttemptID: permissionrequest.ExecutionAttemptID(request.ID), RequireExplicitApproval: true})
	if err != nil || authority.Effect != peer.EffectiveRequireApproval {
		t.Fatalf("spent authority=%#v error=%v", authority, err)
	}
}

func TestReusablePermissionGrantRollbackIsAtomic(t *testing.T) {
	store, service, authenticated, now, path := authorityFixture(t)
	defer store.Close()
	primary, err := service.Primary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	manager := permissionrequest.New(store.(permissionrequest.Store), approvalPolicy{})
	arguments, _ := json.Marshal(map[string]any{"value": "kept"})
	request, err := manager.Create(context.Background(), permissionrequest.CreateRequest{DollID: "doll", RecipientPeerID: string(primary.PeerID), Origin: permissionrequest.OriginPolicyRequired,
		Action: "test.echo__run", Capability: "test.echo", Operation: "run", Arguments: arguments, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_reusable_permission BEFORE INSERT ON peer_authority_decisions BEGIN SELECT RAISE(FAIL,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = service.ApprovePermissionForFutureAuthenticated(authenticated, string(request.ID), nil); err == nil {
		t.Fatal("injected reusable grant succeeded")
	}
	stored, err := manager.Get(context.Background(), request.ID)
	if err != nil || stored.Status != permissionrequest.StatusPending || stored.ApprovalUse != "" {
		t.Fatalf("stored=%#v error=%v", stored, err)
	}
	if records, _ := service.AuthorityDecisions(context.Background()); len(records) != 0 {
		t.Fatalf("partial authority records=%#v", records)
	}
}

func TestReusablePermissionExplicitExpiryStopsApprovalReuse(t *testing.T) {
	store, service, authenticated, now, _ := authorityFixture(t)
	defer store.Close()
	primary, err := service.Primary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	manager := permissionrequest.New(store.(permissionrequest.Store), approvalPolicy{})
	arguments, _ := json.Marshal(map[string]any{"value": "kept"})
	request, err := manager.Create(context.Background(), permissionrequest.CreateRequest{DollID: "doll", RecipientPeerID: string(primary.PeerID), Origin: permissionrequest.OriginPolicyRequired,
		Action: "test.echo__run", Capability: "test.echo", Operation: "run", Arguments: arguments, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	expires := now.Add(30 * time.Minute)
	grant, err := service.ApprovePermissionForFutureAuthenticated(authenticated, string(request.ID), &expires)
	if err != nil || grant.ExpiresAt == nil || !grant.ExpiresAt.Equal(expires) {
		t.Fatalf("grant=%#v error=%v", grant, err)
	}
	query := peer.AuthorityQuery{Action: peer.ActionScope{Capability: "test.echo", Operation: "run"}, RequireExplicitApproval: true, At: now}
	result, err := service.Reconcile(context.Background(), query)
	if err != nil || result.Effect != peer.EffectiveAllow || result.DefaultAutonomy {
		t.Fatalf("active=%#v error=%v", result, err)
	}
	query.At = expires
	result, err = service.Reconcile(context.Background(), query)
	if err != nil || result.Effect != peer.EffectiveRequireApproval {
		t.Fatalf("expired=%#v error=%v", result, err)
	}
}
