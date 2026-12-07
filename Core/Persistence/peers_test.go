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

func open(t *testing.T, path, dollID string) (persistence.Store, *peer.Service) {
	return openWithOptions(t, path, dollID)
}

func openWithOptions(t *testing.T, path, dollID string, options ...peer.ServiceOption) (persistence.Store, *peer.Service) {
	t.Helper()
	store, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.LoadDoll(context.Background(), dollID); err != nil {
		state := dollstate.NewDollState()
		state.Identity = dollstate.Identity{DollID: dollID, CanonicalName: dollID}
		if err = store.SaveDoll(context.Background(), &state); err != nil {
			t.Fatal(err)
		}
	}
	service, err := peer.NewService(store.(peer.Store), dollID, options...)
	if err != nil {
		t.Fatal(err)
	}
	return store, service
}
func identity(id string) peer.Identity {
	return peer.Identity{SchemaVersion: peer.SchemaVersion, ID: peer.ID(id), CreatedAt: time.Now().UTC()}
}
func observe(t *testing.T, s *peer.Service, gateway, subject string) peer.TransportEvidence {
	t.Helper()
	e, err := s.ObserveGateway(context.Background(), gateway, "telegram", subject, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func establish(t *testing.T, s *peer.Service, id, binding, gateway, subject string) peer.Binding {
	t.Helper()
	e := observe(t, s, gateway, subject)
	b, err := s.Establish(context.Background(), identity(id), peer.BindingRequest{BindingID: binding, PeerID: peer.ID(id), EvidenceID: e.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTrustedEvidenceDerivedBindingSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	first := establish(t, service, "peer", "a", "gateway-a", "42")
	e := observe(t, service, "gateway-b", "99")
	second, err := service.Bind(context.Background(), peer.BindingRequest{BindingID: "b", PeerID: "peer", EvidenceID: e.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	if first.PeerID != second.PeerID || first.Evidence.AccountSubject == second.Evidence.AccountSubject {
		t.Fatal("bindings did not share stable Peer identity")
	}
	store.Close()
	store, service = open(t, path, "doll")
	defer store.Close()
	for _, item := range []struct{ g, s string }{{"gateway-a", "42"}, {"gateway-b", "99"}} {
		e := observe(t, service, item.g, item.s)
		r, err := service.Resolve(context.Background(), e, peer.ScopeConversation, peer.AssuranceAccount)
		if err != nil || r.Status != peer.ResolutionVerified || r.PeerID != "peer" {
			t.Fatalf("resolution=%+v err=%v", r, err)
		}
	}
}

func TestBindingRejectsFabricatedEvidenceAndAssuranceAtomically(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	_, err := service.Establish(context.Background(), identity("fabricated"), peer.BindingRequest{BindingID: "bad", PeerID: "fabricated", EvidenceID: "invented"})
	if !errors.Is(err, peer.ErrIdentityNotFound) {
		t.Fatalf("fabricated evidence: %v", err)
	}
	if _, err = service.Identity(context.Background(), "fabricated"); !errors.Is(err, peer.ErrIdentityNotFound) {
		t.Fatalf("partial identity persisted: %v", err)
	}
	e := observe(t, service, "gateway", "42")
	_, err = service.Establish(context.Background(), identity("elevated"), peer.BindingRequest{BindingID: "elevated", PeerID: "elevated", EvidenceID: e.EvidenceID, RequestedAssurance: peer.AssuranceReverified})
	if !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("elevated evidence: %v", err)
	}
}

func TestStaleEvidenceCannotEstablishBinding(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithClock(clock))
	defer store.Close()
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "42", now)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(peer.DefaultAccountEvidenceTTL + time.Second)
	_, err = service.Establish(context.Background(), identity("peer"), peer.BindingRequest{BindingID: "binding", PeerID: "peer", EvidenceID: evidence.EvidenceID})
	if !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("stale establishment error=%v", err)
	}
	if _, err = service.Identity(context.Background(), "peer"); !errors.Is(err, peer.ErrIdentityNotFound) {
		t.Fatalf("stale establishment published identity: %v", err)
	}
}

func TestEvidenceRefreshIsMonotonicAndDoesNotRenewBinding(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	base := time.Now().UTC().Add(-time.Hour)
	first, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "42", base)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := service.Establish(context.Background(), identity("peer"), peer.BindingRequest{BindingID: "binding", PeerID: "peer", EvidenceID: first.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	latest, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "42", base.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !latest.AuthenticatedAt.Equal(base.Add(30 * time.Minute)) {
		t.Fatalf("latest=%v", latest.AuthenticatedAt)
	}
	older, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "42", base.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !older.AuthenticatedAt.Equal(latest.AuthenticatedAt) {
		t.Fatalf("older regressed observation: %v", older.AuthenticatedAt)
	}
	stored, err := store.(peer.Store).LoadPeerBinding(context.Background(), "doll", "binding")
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Verification.VerifiedAt.Equal(binding.Verification.VerifiedAt) || stored.Verification.FreshUntil != nil {
		t.Fatal("ordinary observation renewed binding verification")
	}
}

func TestLongLivedAssociationUsesFreshAuthenticationIndependently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store, service := openWithOptions(t, path, "doll", peer.WithClock(clock))
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "42", now)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := service.Establish(context.Background(), identity("peer"), peer.BindingRequest{BindingID: "binding", PeerID: "peer", EvidenceID: evidence.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(peer.DefaultAccountEvidenceTTL + time.Hour)
	resolver, err := externalidentity.NewPeerResolver(service, externalidentity.WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	if err = resolver.ValidateRoute(context.Background(), externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "42"}, "peer", peer.ScopeConversation, peer.AssuranceAccount); err != nil {
		t.Fatalf("durable outbound association expired: %v", err)
	}
	storedEvidence, err := store.(peer.Store).LoadPeerEvidence(context.Background(), "doll", evidence.EvidenceID)
	if err != nil || !storedEvidence.AuthenticatedAt.Equal(evidence.AuthenticatedAt) {
		t.Fatalf("outbound validation fabricated authentication: %+v err=%v", storedEvidence, err)
	}
	stale, err := service.Resolve(context.Background(), evidence, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || stale.Status != peer.ResolutionUnknown {
		t.Fatalf("stale authentication=%+v err=%v", stale, err)
	}
	fresh, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "42", now)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := service.Resolve(context.Background(), fresh, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || resolved.Status != peer.ResolutionVerified || resolved.PeerID != "peer" || resolved.Binding.BindingID != binding.BindingID {
		t.Fatalf("fresh resolution=%+v err=%v", resolved, err)
	}
	bindings, _ := service.Bindings(context.Background(), "peer")
	identities, _ := service.Identities(context.Background())
	if len(bindings) != 1 || len(identities) != 1 {
		t.Fatalf("identities=%d bindings=%d", len(identities), len(bindings))
	}
	principal, err := resolver.Resolve(context.Background(), externalidentity.PresentedIdentity{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "42"}})
	if err != nil || principal.ID != "peer" || principal.BindingID != binding.BindingID {
		t.Fatalf("fresh ingress principal=%+v err=%v", principal, err)
	}
	store.Close()
	store, service = openWithOptions(t, path, "doll", peer.WithClock(clock))
	defer store.Close()
	resolved, err = service.Resolve(context.Background(), fresh, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || resolved.Status != peer.ResolutionVerified {
		t.Fatalf("restart resolution=%+v err=%v", resolved, err)
	}
}

func TestRevocationCannotBeReactivatedByObservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	binding := establish(t, service, "peer", "binding", "gateway", "42")
	if err := service.Revoke(context.Background(), binding.BindingID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e := observe(t, service, "gateway", "42")
	r, err := service.Resolve(context.Background(), e, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || r.Status != peer.ResolutionUnknown {
		t.Fatalf("resolution=%+v err=%v", r, err)
	}
	store.Close()
	store, service = open(t, path, "doll")
	defer store.Close()
	e = observe(t, service, "gateway", "42")
	r, err = service.Resolve(context.Background(), e, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || r.Status != peer.ResolutionUnknown {
		t.Fatalf("restart resolution=%+v err=%v", r, err)
	}
}

func TestProtectedIdentityRequiresTrustedEstablishmentAndBinding(t *testing.T) {
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithProtectedIdentity("owner"))
	defer store.Close()
	first := observe(t, service, "gateway-a", "42")
	request := peer.BindingRequest{BindingID: "owner-a", PeerID: "owner", EvidenceID: first.EvidenceID}
	if err := service.Create(context.Background(), identity("owner")); !errors.Is(err, peer.ErrProtectedIdentity) {
		t.Fatalf("ordinary protected identity creation error=%v", err)
	}
	if _, err := service.Establish(context.Background(), identity("owner"), request); !errors.Is(err, peer.ErrProtectedIdentity) {
		t.Fatalf("ordinary establishment error=%v", err)
	}
	if _, err := service.Identity(context.Background(), "owner"); !errors.Is(err, peer.ErrIdentityNotFound) {
		t.Fatalf("protected identity partially published: %v", err)
	}
	if _, err := service.EstablishProtected(context.Background(), identity("owner"), request); err != nil {
		t.Fatal(err)
	}
	second := observe(t, service, "gateway-b", "99")
	secondRequest := peer.BindingRequest{BindingID: "owner-b", PeerID: "owner", EvidenceID: second.EvidenceID}
	if _, err := service.Bind(context.Background(), secondRequest); !errors.Is(err, peer.ErrProtectedIdentity) {
		t.Fatalf("ordinary protected bind error=%v", err)
	}
	bindings, _ := service.Bindings(context.Background(), "owner")
	if len(bindings) != 1 {
		t.Fatalf("protected bindings=%+v", bindings)
	}
	if _, err := service.BindProtected(context.Background(), secondRequest); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayAndDollIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, first := open(t, path, "doll-a")
	defer store.Close()
	establish(t, first, "peer", "binding", "gateway-a", "42")
	_, second := open(t, path, "doll-b")
	for _, tc := range []struct {
		s *peer.Service
		g string
	}{{first, "gateway-b"}, {second, "gateway-a"}} {
		e := observe(t, tc.s, tc.g, "42")
		r, err := tc.s.Resolve(context.Background(), e, peer.ScopeConversation, peer.AssuranceAccount)
		if err != nil || r.Status != peer.ResolutionUnknown {
			t.Fatalf("isolation=%+v err=%v", r, err)
		}
	}
}

func TestConcurrentBindingConflict(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	for _, id := range []string{"a", "b"} {
		if err := service.Create(context.Background(), identity(id)); err != nil {
			t.Fatal(err)
		}
	}
	e := observe(t, service, "gateway", "42")
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			_, err := service.Bind(context.Background(), peer.BindingRequest{BindingID: "binding-" + id, PeerID: peer.ID(id), EvidenceID: e.EvidenceID})
			errs <- err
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
}

func TestAtomicEstablishmentRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	defer store.Close()
	e := observe(t, service, "gateway", "42")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_binding BEFORE INSERT ON peer_bindings BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = service.Establish(context.Background(), identity("peer"), peer.BindingRequest{BindingID: "binding", PeerID: "peer", EvidenceID: e.EvidenceID})
	if err == nil {
		t.Fatal("unexpected success")
	}
	if _, err = service.Identity(context.Background(), "peer"); !errors.Is(err, peer.ErrIdentityNotFound) {
		t.Fatalf("identity survived rollback: %v", err)
	}
}

func TestCanonicalResolverHasNoFallbackAndIgnoresClaims(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	resolver, err := externalidentity.NewPeerResolver(service)
	if err != nil {
		t.Fatal(err)
	}
	_, err = resolver.Resolve(context.Background(), externalidentity.PresentedIdentity{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "unknown"}, Claims: map[string]string{"peer_id": "forged", "role": "primary"}})
	if !errors.Is(err, externalidentity.ErrUnmapped) {
		t.Fatalf("unknown resolved: %v", err)
	}
	establish(t, service, "peer", "binding", "gateway", "42")
	p, err := resolver.Resolve(context.Background(), externalidentity.PresentedIdentity{Identity: externalidentity.Identity{GatewayInstanceID: "gateway", Platform: "telegram", SubjectID: "42"}, Claims: map[string]string{"peer_id": "other"}})
	if err != nil || p.ID != "peer" || p.Assurance != peer.AssuranceAccount {
		t.Fatalf("principal=%+v err=%v", p, err)
	}
}
