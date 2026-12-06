package persistence_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
	_ "modernc.org/sqlite"
)

func openPeerStore(t *testing.T, path string) (persistence.Store, *peer.Service) {
	t.Helper()
	store, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	state := dollstate.NewDollState()
	state.Identity = dollstate.Identity{DollID: "doll-a", CanonicalName: "A"}
	if err := store.SaveDoll(context.Background(), &state); err != nil {
		store.Close()
		t.Fatal(err)
	}
	service, err := peer.NewService(store.(peer.Store), "doll-a")
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	return store, service
}

func peerIdentity(id string) peer.Identity {
	return peer.Identity{SchemaVersion: peer.SchemaVersion, ID: peer.ID(id), CreatedAt: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)}
}

func peerBinding(id, peerID, gateway, subject string) peer.Binding {
	now := time.Now().UTC().Add(-time.Minute)
	fresh := now.Add(24 * time.Hour)
	return peer.Binding{SchemaVersion: peer.SchemaVersion, BindingID: id, PeerID: peer.ID(peerID),
		Claim:        peer.Claim{Namespace: "telegram", Subject: subject},
		Evidence:     peer.TransportEvidence{EvidenceID: "evidence-" + id, GatewayInstance: gateway, Transport: "gateway", AccountNamespace: "telegram", AccountSubject: subject, Method: "trusted_gateway_account", AuthenticatedAt: now, FreshUntil: &fresh},
		Verification: peer.Verification{Method: "explicit_binding", Scope: []string{peer.ScopeConversation}, Assurance: peer.AssuranceAccount, VerifiedAt: now, FreshUntil: &fresh, Provenance: "test-ceremony"}}
}

func observed(gateway, subject string) peer.TransportEvidence {
	return peer.TransportEvidence{EvidenceID: "observed-" + gateway + "-" + subject, GatewayInstance: gateway, Transport: "gateway", AccountNamespace: "telegram", AccountSubject: subject, Method: "trusted_gateway_account", AuthenticatedAt: time.Now().UTC()}
}

func TestPeerIdentityBindingsSurviveRestartAndRemainGatewayIsolated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openPeerStore(t, path)
	if err := service.Establish(context.Background(), peerIdentity("peer-1"), peerBinding("b1", "peer-1", "gateway-a", "42")); err != nil {
		t.Fatal(err)
	}
	if err := service.Bind(context.Background(), peerBinding("b2", "peer-1", "gateway-b", "99")); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store, service = openPeerStore(t, path)
	defer store.Close()
	for _, ev := range []peer.TransportEvidence{observed("gateway-a", "42"), observed("gateway-b", "99")} {
		resolution, err := service.Resolve(context.Background(), ev, peer.ScopeConversation, peer.AssuranceAccount)
		if err != nil || resolution.Status != peer.ResolutionVerified || resolution.PeerID != "peer-1" {
			t.Fatalf("resolution = %+v, %v", resolution, err)
		}
	}
	resolution, err := service.Resolve(context.Background(), observed("gateway-other", "42"), peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || resolution.Status != peer.ResolutionUnknown {
		t.Fatalf("cross-gateway resolution = %+v, %v", resolution, err)
	}
}

func TestUnknownEvidenceIsDurableButDoesNotCreatePeer(t *testing.T) {
	store, service := openPeerStore(t, filepath.Join(t.TempDir(), "core.db"))
	defer store.Close()
	ev := observed("gateway-a", "unknown")
	if err := service.Observe(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	resolution, err := service.Resolve(context.Background(), ev, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || resolution.Status != peer.ResolutionUnknown || resolution.PeerID != "" {
		t.Fatalf("resolution=%+v err=%v", resolution, err)
	}
	identities, _ := service.Identities(context.Background())
	if len(identities) != 0 {
		t.Fatalf("unknown created identities: %+v", identities)
	}
	evidence, _ := service.Evidence(context.Background())
	if len(evidence) != 1 || evidence[0].EvidenceID != ev.EvidenceID {
		t.Fatalf("evidence=%+v", evidence)
	}
}

func TestConcurrentBindingConflictDoesNotReassignIdentity(t *testing.T) {
	store, service := openPeerStore(t, filepath.Join(t.TempDir(), "core.db"))
	defer store.Close()
	for _, id := range []string{"peer-a", "peer-b"} {
		if err := service.Create(context.Background(), peerIdentity(id)); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"peer-a", "peer-b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			errs <- service.Bind(context.Background(), peerBinding("binding-"+id, id, "gateway", "same"))
		}(id)
	}
	close(start)
	wg.Wait()
	close(errs)
	success, conflict := 0, 0
	for err := range errs {
		if err == nil {
			success++
		} else if errors.Is(err, peer.ErrBindingConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("success=%d conflict=%d", success, conflict)
	}
	resolution, err := service.Resolve(context.Background(), observed("gateway", "same"), peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || resolution.Status != peer.ResolutionVerified {
		t.Fatalf("resolution=%+v err=%v", resolution, err)
	}
}

func TestPeerEstablishmentRollsBackOnBindingPersistenceFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openPeerStore(t, path)
	defer store.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_peer_binding BEFORE INSERT ON peer_bindings BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if err = service.Establish(context.Background(), peerIdentity("peer-fail"), peerBinding("fail", "peer-fail", "gateway", "42")); err == nil {
		t.Fatal("establishment unexpectedly succeeded")
	}
	if _, err = service.Identity(context.Background(), "peer-fail"); !errors.Is(err, peer.ErrIdentityNotFound) {
		t.Fatalf("identity published after rollback: %v", err)
	}
}

func TestPeerRevocationFreshnessAndScope(t *testing.T) {
	store, service := openPeerStore(t, filepath.Join(t.TempDir(), "core.db"))
	defer store.Close()
	binding := peerBinding("binding", "peer", "gateway", "42")
	if err := service.Establish(context.Background(), peerIdentity("peer"), binding); err != nil {
		t.Fatal(err)
	}
	if result, err := service.Resolve(context.Background(), observed("gateway", "42"), "authority", peer.AssuranceAccount); err != nil || result.Status != peer.ResolutionUnknown {
		t.Fatalf("scope result=%+v err=%v", result, err)
	}
	if err := service.Revoke(context.Background(), "binding", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if result, err := service.Resolve(context.Background(), observed("gateway", "42"), peer.ScopeConversation, peer.AssuranceAccount); err != nil || result.Status != peer.ResolutionUnknown {
		t.Fatalf("revoked result=%+v err=%v", result, err)
	}
	legacy, _ := externalidentity.NewMemoryResolver(nil)
	directory, _ := externalidentity.NewPeerResolver(service, legacy)
	if _, err := directory.LookupPrincipal(context.Background(), "peer"); !errors.Is(err, externalidentity.ErrUnmapped) {
		t.Fatalf("revoked Peer remained routable: %v", err)
	}
}

func TestStaleBindingDoesNotResolve(t *testing.T) {
	store, service := openPeerStore(t, filepath.Join(t.TempDir(), "core.db"))
	defer store.Close()
	binding := peerBinding("stale", "peer", "gateway", "42")
	authenticated := time.Now().UTC().Add(-2 * time.Hour)
	expired := authenticated.Add(time.Hour)
	binding.Evidence.AuthenticatedAt, binding.Evidence.FreshUntil = authenticated, &expired
	binding.Verification.VerifiedAt, binding.Verification.FreshUntil = authenticated, &expired
	if err := service.Establish(context.Background(), peerIdentity("peer"), binding); err != nil {
		t.Fatal(err)
	}
	result, err := service.Resolve(context.Background(), observed("gateway", "42"), peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || result.Status != peer.ResolutionUnknown {
		t.Fatalf("stale result=%+v err=%v", result, err)
	}
}

func TestPeerIdentityIsDollScoped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, first := openPeerStore(t, path)
	defer store.Close()
	secondState := dollstate.NewDollState()
	secondState.Identity = dollstate.Identity{DollID: "doll-b", CanonicalName: "B"}
	if err := store.SaveDoll(context.Background(), &secondState); err != nil {
		t.Fatal(err)
	}
	second, err := peer.NewService(store.(peer.Store), "doll-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Establish(context.Background(), peerIdentity("peer"), peerBinding("a", "peer", "gateway", "42")); err != nil {
		t.Fatal(err)
	}
	result, err := second.Resolve(context.Background(), observed("gateway", "42"), peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || result.Status != peer.ResolutionUnknown {
		t.Fatalf("cross-Doll resolution=%+v err=%v", result, err)
	}
}

func TestDurablePeerResolverPreservesLegacyAuthorityWithoutPromotion(t *testing.T) {
	store, service := openPeerStore(t, filepath.Join(t.TempDir(), "core.db"))
	defer store.Close()
	if err := service.Establish(context.Background(), peerIdentity("peer"), peerBinding("binding", "peer", "gateway", "42")); err != nil {
		t.Fatal(err)
	}
	legacy, err := externalidentity.NewMemoryResolver([]externalidentity.Mapping{{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "owner"}, Principal: externalidentity.Principal{ID: "legacy-owner", Authority: externalidentity.AuthorityOwner}}})
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := externalidentity.NewPeerResolver(service, legacy)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := resolver.Resolve(context.Background(), externalidentity.PresentedIdentity{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "42"}, Claims: map[string]string{"peer_id": "forged", "role": "primary_peer"}})
	if err != nil || principal.ID != "peer" || principal.Authority != externalidentity.AuthorityPeer {
		t.Fatalf("peer principal=%+v err=%v", principal, err)
	}
	repeated, repeatErr := resolver.Resolve(context.Background(), externalidentity.PresentedIdentity{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "42"}})
	if repeatErr != nil || repeated != principal {
		t.Fatalf("repeated principal=%+v err=%v", repeated, repeatErr)
	}
	owner, err := resolver.Resolve(context.Background(), externalidentity.PresentedIdentity{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "owner"}})
	if err != nil || owner.Authority != externalidentity.AuthorityOwner {
		t.Fatalf("legacy owner=%+v err=%v", owner, err)
	}
	if identities, _ := service.Identities(context.Background()); len(identities) != 1 {
		t.Fatalf("legacy owner promoted to Peer: %+v", identities)
	}
}

func TestDurablePeerCannotAliasLegacyOwnerPrincipal(t *testing.T) {
	store, service := openPeerStore(t, filepath.Join(t.TempDir(), "core.db"))
	defer store.Close()
	if err := service.Establish(context.Background(), peerIdentity("same-id"), peerBinding("binding", "same-id", "gateway", "42")); err != nil {
		t.Fatal(err)
	}
	legacy, _ := externalidentity.NewMemoryResolver([]externalidentity.Mapping{{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "owner"}, Principal: externalidentity.Principal{ID: "same-id", Authority: externalidentity.AuthorityOwner}}})
	resolver, _ := externalidentity.NewPeerResolver(service, legacy)
	_, err := resolver.Resolve(context.Background(), externalidentity.PresentedIdentity{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "42"}})
	if !errors.Is(err, externalidentity.ErrInvalidMapping) {
		t.Fatalf("principal namespace collision was accepted: %v", err)
	}
}
