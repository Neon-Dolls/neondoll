package persistence_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
)

func authorityFixture(t *testing.T) (interface{ Close() error }, *peer.Service, context.Context, time.Time, string) {
	t.Helper()
	now := time.Unix(1_810_000_000, 0).UTC()
	key := make([]byte, 32)
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return now }), peer.WithCredentialKey(key))
	evidence := observeAt(t, service, "gateway", "primary", now)
	result, err := service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: evidence.EvidenceID, Passphrase: "a sufficiently long bootstrap passphrase"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := service.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	if err != nil || resolution.Binding == nil {
		t.Fatalf("resolution=%+v err=%v", resolution, err)
	}
	ctx := attributed(context.Background(), evidence, result.PeerID, resolution.Binding.BindingID)
	return store, service, ctx, now, path
}

func TestPrimaryAuthorityAppendReconcileExpiryRevocationAndRestart(t *testing.T) {
	store, service, ctx, now, path := authorityFixture(t)
	action := peer.ActionScope{Capability: "core.test", Operation: "write"}
	prohibit, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: action})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Reconcile(ctx, peer.AuthorityQuery{Action: action, At: now})
	if err != nil || result.Effect != peer.EffectiveProhibit || result.BasisDecisionID != prohibit.DecisionID {
		t.Fatalf("prohibit result=%+v err=%v", result, err)
	}
	allow, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectAllow, Action: action})
	if err != nil {
		t.Fatal(err)
	}
	result, _ = service.Reconcile(ctx, peer.AuthorityQuery{Action: action, At: now})
	if result.Effect != peer.EffectiveAllow || result.BasisDecisionID != allow.DecisionID || result.DefaultAutonomy {
		t.Fatalf("allow result=%+v", result)
	}
	expires := now.Add(time.Hour)
	expiring, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: peer.ActionScope{Capability: "core.test", Operation: "temporary"}, ExpiresAt: &expires})
	if err != nil || expiring.ExpiresAt == nil {
		t.Fatalf("expiry decision=%+v err=%v", expiring, err)
	}
	result, _ = service.Reconcile(ctx, peer.AuthorityQuery{Action: expiring.Action, At: expires.Add(time.Second)})
	if result.Effect != peer.EffectiveAllow || !result.DefaultAutonomy {
		t.Fatalf("expired result=%+v", result)
	}
	if _, err = service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectRevoke, RevokesDecisionID: allow.DecisionID}); err != nil {
		t.Fatal(err)
	}
	result, _ = service.Reconcile(ctx, peer.AuthorityQuery{Action: action, At: now})
	if result.Effect != peer.EffectiveProhibit || result.BasisDecisionID != prohibit.DecisionID {
		t.Fatalf("revoked fallback=%+v", result)
	}
	store.Close()
	reopened, restarted := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return now }), peer.WithCredentialKey(make([]byte, 32)))
	defer reopened.Close()
	records, err := restarted.AuthorityDecisions(context.Background())
	if err != nil || len(records) != 4 {
		t.Fatalf("records=%+v err=%v", records, err)
	}
}

func TestOnlyCurrentAuthenticatedPrimaryCanIssueAuthority(t *testing.T) {
	store, service, primaryCtx, now, _ := authorityFixture(t)
	defer store.Close()
	evidence := observeAt(t, service, "gateway", "ordinary", now)
	identity, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, _ := service.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	ordinary := attributed(context.Background(), evidence, identity.ID, resolution.Binding.BindingID)
	_, err = service.IssuePrimaryAuthorityAuthenticated(ordinary, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: peer.ActionScope{Capability: "core.test", Operation: "write"}})
	if !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("ordinary issuer err=%v", err)
	}
	if records, _ := service.AuthorityDecisions(context.Background()); len(records) != 0 {
		t.Fatalf("ordinary write persisted: %+v", records)
	}
	state, err := service.Primary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, err = service.RequestPrimaryRelease(context.Background(), state.LastEventID, "release for authority test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.ExecutePrimaryDecisionAuthenticated(primaryCtx, peer.OperationPrimaryRelease, "", state.LastEventID, "a sufficiently long bootstrap passphrase"); err != nil {
		t.Fatal(err)
	}
	_, err = service.IssuePrimaryAuthorityAuthenticated(primaryCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectAllow, Action: peer.ActionScope{Capability: "core.test", Operation: "write"}})
	if !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("former Primary issuer err=%v", err)
	}
	_, err = service.GrantDelegationAuthenticated(primaryCtx, peer.DelegationRequest{GranteePeerID: identity.ID, Action: peer.ActionScope{Capability: "core.test", Operation: "write"}}, "a sufficiently long bootstrap passphrase")
	if !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("former Primary delegation err=%v", err)
	}
}

func TestUnsupportedResourceScopedDecisionIsRejected(t *testing.T) {
	store, service, ctx, _, _ := authorityFixture(t)
	defer store.Close()
	_, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: peer.ActionScope{Capability: "core.memory", Operation: "remember", Resource: "model-supplied"}})
	if !errors.Is(err, peer.ErrInvalidDecision) {
		t.Fatalf("err=%v", err)
	}
	if records, _ := service.AuthorityDecisions(context.Background()); len(records) != 0 {
		t.Fatalf("persisted=%+v", records)
	}
}

func TestDelegationAppendFailureRollsBackTOTPConsumption(t *testing.T) {
	store, service, primaryCtx, now, path := authorityFixture(t)
	defer store.Close()
	evidence := observeAt(t, service, "gateway", "delegate", now)
	identity, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	const seed = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	if _, err = service.EnrollCredentialAuthenticated(primaryCtx, peer.CredentialTOTP, seed, "a sufficiently long bootstrap passphrase", ""); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_delegation_insert BEFORE INSERT ON peer_authority_delegation_events BEGIN SELECT RAISE(FAIL,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	request := peer.DelegationRequest{GranteePeerID: identity.ID, Action: peer.ActionScope{Capability: "core.test", Operation: "write"}}
	code := totpCode(seed, now)
	if _, err = service.GrantDelegationAuthenticated(primaryCtx, request, code); err == nil {
		t.Fatal("injected append succeeded")
	}
	if _, err = db.Exec(`DROP TRIGGER reject_delegation_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err = service.GrantDelegationAuthenticated(primaryCtx, request, code); err != nil {
		t.Fatalf("TOTP was consumed by rolled-back append: %v", err)
	}
	events, err := store.(interface {
		ListAuthorityDelegationEvents(context.Context, string) ([]peer.DelegationEvent, error)
	}).ListAuthorityDelegationEvents(context.Background(), "doll")
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%+v err=%v", events, err)
	}
}

func TestRevocationOrderingSurvivesBackwardClockAndRestart(t *testing.T) {
	now := time.Unix(1_820_000_000, 0).UTC()
	clock := now
	key := make([]byte, 32)
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return clock }), peer.WithCredentialKey(key))
	evidence := observeAt(t, service, "gateway", "primary", now)
	bootstrap, err := service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: evidence.EvidenceID, Passphrase: "a sufficiently long bootstrap passphrase"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, _ := service.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	ctx := attributed(context.Background(), evidence, bootstrap.PeerID, resolution.Binding.BindingID)
	action := peer.ActionScope{Capability: "core.test", Operation: "target"}
	clock = now.Add(2 * time.Hour)
	target, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: action})
	if err != nil {
		t.Fatal(err)
	}
	clock = now.Add(time.Hour)
	revocation, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectRevoke, RevokesDecisionID: target.DecisionID})
	if err != nil {
		t.Fatal(err)
	}
	if revocation.IssuedAt.Before(target.IssuedAt) {
		t.Fatalf("target=%s revocation=%s", target.IssuedAt, revocation.IssuedAt)
	}
	result, err := service.Reconcile(context.Background(), peer.AuthorityQuery{Action: action, At: now.Add(3 * time.Hour)})
	if err != nil || result.Effect != peer.EffectiveAllow {
		t.Fatalf("revoked=%+v err=%v", result, err)
	}
	unrelated, err := service.Reconcile(context.Background(), peer.AuthorityQuery{Action: peer.ActionScope{Capability: "core.test", Operation: "unrelated"}, At: now.Add(3 * time.Hour)})
	if err != nil || unrelated.Effect != peer.EffectiveAllow || !unrelated.DefaultAutonomy {
		t.Fatalf("unrelated=%+v err=%v", unrelated, err)
	}
	store.Close()
	reopened, restarted := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return clock }), peer.WithCredentialKey(key))
	defer reopened.Close()
	result, err = restarted.Reconcile(context.Background(), peer.AuthorityQuery{Action: action, At: now.Add(3 * time.Hour)})
	if err != nil || result.Effect != peer.EffectiveAllow {
		t.Fatalf("reopened=%+v err=%v", result, err)
	}
}

func TestAuthorityAppendUsesChronologicalFractionalTimestampOrder(t *testing.T) {
	base := time.Unix(1_830_000_000, 0).UTC()
	clock := base
	key := make([]byte, 32)
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return clock }), peer.WithCredentialKey(key))
	evidence := observeAt(t, service, "gateway", "primary", base)
	bootstrap, err := service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: evidence.EvidenceID, Passphrase: "a sufficiently long bootstrap passphrase"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, _ := service.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	ctx := attributed(context.Background(), evidence, bootstrap.PeerID, resolution.Binding.BindingID)
	action := peer.ActionScope{Capability: "core.test", Operation: "fractional-order"}
	clock = base.Add(100 * time.Millisecond) // RFC3339Nano ends in .1Z.
	if _, err = service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectAllow, Action: action}); err != nil {
		t.Fatal(err)
	}
	clock = base.Add(110 * time.Millisecond) // RFC3339Nano ends in .11Z and is truly later.
	latest, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: action})
	if err != nil {
		t.Fatal(err)
	}
	clock = base.Add(50 * time.Millisecond)
	superseding, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectAllow, Action: action})
	if err != nil {
		t.Fatal(err)
	}
	if !superseding.IssuedAt.Equal(latest.IssuedAt) {
		t.Fatalf("latest=%s superseding=%s", latest.IssuedAt.Format(time.RFC3339Nano), superseding.IssuedAt.Format(time.RFC3339Nano))
	}
	result, err := service.Reconcile(context.Background(), peer.AuthorityQuery{Action: action, At: base.Add(time.Second)})
	if err != nil || result.Effect != peer.EffectiveAllow || result.BasisDecisionID != superseding.DecisionID {
		t.Fatalf("superseding=%+v err=%v", result, err)
	}
	clock = base.Add(40 * time.Millisecond)
	if _, err = service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectRevoke, RevokesDecisionID: superseding.DecisionID}); err != nil {
		t.Fatal(err)
	}
	result, err = service.Reconcile(context.Background(), peer.AuthorityQuery{Action: action, At: base.Add(time.Second)})
	if err != nil || result.Effect != peer.EffectiveProhibit || result.BasisDecisionID != latest.DecisionID {
		t.Fatalf("revoked=%+v err=%v", result, err)
	}
	store.Close()
	reopened, restarted := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return clock }), peer.WithCredentialKey(key))
	defer reopened.Close()
	result, err = restarted.Reconcile(context.Background(), peer.AuthorityQuery{Action: action, At: base.Add(time.Second)})
	if err != nil || result.Effect != peer.EffectiveProhibit || result.BasisDecisionID != latest.DecisionID {
		t.Fatalf("reopened=%+v err=%v", result, err)
	}
}

func TestAuthorityAppendRejectsExpiryAtOrBeforeLiveTimeFloor(t *testing.T) {
	ten := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	clock := ten
	key := make([]byte, 32)
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openWithOptions(t, path, "doll", peer.WithClock(func() time.Time { return clock }), peer.WithCredentialKey(key))
	defer store.Close()
	evidence := observeAt(t, service, "gateway", "primary", ten)
	bootstrap, err := service.BootstrapPrimary(context.Background(), peer.BootstrapPrimaryRequest{EvidenceID: evidence.EvidenceID, Passphrase: "a sufficiently long bootstrap passphrase"})
	if err != nil {
		t.Fatal(err)
	}
	resolution, _ := service.ResolveEvidenceID(context.Background(), evidence.EvidenceID)
	ctx := attributed(context.Background(), evidence, bootstrap.PeerID, resolution.Binding.BindingID)
	baselineAction := peer.ActionScope{Capability: "core.test", Operation: "baseline"}
	if _, err = service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: baselineAction}); err != nil {
		t.Fatal(err)
	}
	clock = ten.Add(time.Hour)
	if _, err = service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: baselineAction}); err != nil {
		t.Fatal(err)
	}
	clock = ten.Add(15 * time.Minute)
	tenThirty := ten.Add(30 * time.Minute)
	eleven := ten.Add(time.Hour)
	requests := []peer.PrimaryAuthorityRequest{
		{Effect: peer.EffectProhibit, Action: peer.ActionScope{Capability: "core.test", Operation: "short-prohibition"}, ExpiresAt: &tenThirty},
		{Effect: peer.EffectAllow, Action: peer.ActionScope{Capability: "core.test", Operation: "short-allowance"}, ExpiresAt: &tenThirty},
		{Effect: peer.EffectProhibit, Action: peer.ActionScope{Capability: "core.test", Operation: "equal-floor"}, ExpiresAt: &eleven},
	}
	for _, request := range requests {
		if _, issueErr := service.IssuePrimaryAuthorityAuthenticated(ctx, request); !errors.Is(issueErr, peer.ErrInvalidDecision) || !strings.Contains(issueErr.Error(), "live authority time floor") {
			t.Fatalf("request=%+v err=%v", request, issueErr)
		}
	}
	if records, listErr := service.AuthorityDecisions(context.Background()); listErr != nil || len(records) != 1 {
		t.Fatalf("rejected append changed history: records=%+v err=%v", records, listErr)
	}
	elevenThirty := ten.Add(90 * time.Minute)
	acceptedAction := peer.ActionScope{Capability: "core.test", Operation: "valid-timed-prohibition"}
	accepted, err := service.IssuePrimaryAuthorityAuthenticated(ctx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: acceptedAction, ExpiresAt: &elevenThirty})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.ReconcileCurrent(context.Background(), peer.AuthorityQuery{Action: acceptedAction})
	if err != nil || result.Effect != peer.EffectiveProhibit || result.BasisDecisionID != accepted.DecisionID {
		t.Fatalf("accepted decision not immediately effective: result=%+v err=%v", result, err)
	}
}
