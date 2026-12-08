package persistence_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	_ "modernc.org/sqlite"
)

type recognitionLookupRaceStore struct {
	peer.Store
	firstLookup chan struct{}
	release     chan struct{}
	once        sync.Once
}

func (s *recognitionLookupRaceStore) ResolvePeerBinding(ctx context.Context, dollID string, evidence peer.TransportEvidence) (peer.Binding, error) {
	intercepted := false
	s.once.Do(func() {
		intercepted = true
		close(s.firstLookup)
	})
	if intercepted {
		<-s.release
		// Model the first SELECT's earlier snapshot even though the competing
		// recognition committed before the following association lookup.
		return peer.Binding{}, peer.ErrIdentityNotFound
	}
	return s.Store.ResolvePeerBinding(ctx, dollID, evidence)
}

func TestRelationshipRecognitionRevisionEndingAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := openWithOptions(t, path, "doll", peer.WithRelationshipMaxTokens(20))
	evidence := observe(t, service, "gateway", "person")
	identity, relationship, description, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, DisplayName: "Person", InitialDescription: "We are getting to know one another.", Provenance: "interaction:test"})
	if err != nil {
		t.Fatal(err)
	}
	if identity.ID == "" || !relationship.Active() || description == nil || description.Revision != 1 {
		t.Fatalf("recognition = %#v %#v %#v", identity, relationship, description)
	}
	if relationship.StateRevision != 1 {
		t.Fatalf("initial state revision=%d", relationship.StateRevision)
	}
	again, unchanged, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil || again.ID != identity.ID || unchanged.StateRevision != relationship.StateRevision {
		t.Fatalf("repeat recognition = %#v, %v", again, err)
	}
	relationship, next, err := service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedStateRevision: relationship.StateRevision, Content: "I value their candid questions.", Provenance: "reflection:test"})
	if err != nil || next.Revision != 2 {
		t.Fatalf("revision = %#v, %v", next, err)
	}
	if relationship.StateRevision != 2 {
		t.Fatalf("revised state revision=%d", relationship.StateRevision)
	}
	staleRevision := relationship.StateRevision
	if _, _, err = service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedStateRevision: 1, Content: "stale", Provenance: "test"}); !errors.Is(err, peer.ErrStaleRelationship) {
		t.Fatalf("stale = %v", err)
	}
	if _, _, err = service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedStateRevision: relationship.StateRevision, Content: strings.Repeat("x", 81), Provenance: "test"}); !errors.Is(err, peer.ErrRelationshipTooLarge) {
		t.Fatalf("oversize = %v", err)
	}
	if relationship, err = service.EndRelationship(context.Background(), identity.ID, relationship.StateRevision); err != nil {
		t.Fatal(err)
	}
	if relationship.StateRevision != 3 {
		t.Fatalf("ended state revision=%d", relationship.StateRevision)
	}
	if _, description, _ = service.Relationship(context.Background(), identity.ID); description == nil || description.Content != next.Content {
		t.Fatalf("ended description lost: %#v", description)
	}
	store.Close()
	store, service = openWithOptions(t, path, "doll", peer.WithRelationshipMaxTokens(20))
	defer store.Close()
	expected := relationship.StateRevision
	reestablished, rel, reestablishedDescription, err := service.Recognize(context.Background(), peer.RecognitionRequest{PeerID: identity.ID, ExpectedStateRevision: &expected})
	if err != nil || reestablished.ID != identity.ID || !rel.Active() {
		t.Fatalf("reestablish = %#v %#v %v", reestablished, rel, err)
	}
	if rel.StateRevision != 4 {
		t.Fatalf("reestablished state revision=%d", rel.StateRevision)
	}
	if reestablishedDescription == nil || reestablishedDescription.Content != next.Content || reestablishedDescription.Revision != next.Revision {
		t.Fatalf("description not preserved=%+v", reestablishedDescription)
	}
	if _, _, err = service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedStateRevision: staleRevision, Content: "ABA overwrite", Provenance: "test"}); !errors.Is(err, peer.ErrStaleRelationship) {
		t.Fatalf("ABA revise=%v", err)
	}
	if _, err = service.EndRelationship(context.Background(), identity.ID, staleRevision); !errors.Is(err, peer.ErrStaleRelationship) {
		t.Fatalf("ABA end=%v", err)
	}
	if current, _, _ := service.Relationship(context.Background(), identity.ID); !current.Active() || current.StateRevision != 4 {
		t.Fatalf("ABA changed state=%+v", current)
	}
	bindings, _ := service.Bindings(context.Background(), identity.ID)
	identities, _ := service.Identities(context.Background())
	if len(bindings) != 1 || len(identities) != 1 {
		t.Fatalf("duplicates: bindings=%d identities=%d", len(bindings), len(identities))
	}
}

func TestCanonicalPeerReestablishmentDoesNotRequireAuthentication(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithClock(clock))
	defer store.Close()
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "offline", now)
	if err != nil {
		t.Fatal(err)
	}
	identity, relationship, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	relationship, err = service.EndRelationship(context.Background(), identity.ID, relationship.StateRevision)
	if err != nil {
		t.Fatal(err)
	}
	bindingsBefore, _ := service.Bindings(context.Background(), identity.ID)
	now = now.Add(peer.DefaultAccountEvidenceTTL + time.Hour)
	expected := relationship.StateRevision
	got, reestablished, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{PeerID: identity.ID, ExpectedStateRevision: &expected})
	if err != nil {
		t.Fatal(err)
	}
	bindingsAfter, _ := service.Bindings(context.Background(), identity.ID)
	if got.ID != identity.ID || !reestablished.Active() || reestablished.StateRevision != 3 || len(bindingsAfter) != len(bindingsBefore) {
		t.Fatalf("reestablish=%+v bindings %d->%d", reestablished, len(bindingsBefore), len(bindingsAfter))
	}
	if !reflect.DeepEqual(bindingsAfter[0].Verification, bindingsBefore[0].Verification) {
		t.Fatalf("verification changed: before=%+v after=%+v", bindingsBefore[0].Verification, bindingsAfter[0].Verification)
	}
	if err = service.Revoke(context.Background(), bindingsAfter[0].BindingID, now); err != nil {
		t.Fatal(err)
	}
	reestablished, err = service.EndRelationship(context.Background(), identity.ID, reestablished.StateRevision)
	if err != nil {
		t.Fatal(err)
	}
	expected = reestablished.StateRevision
	_, reestablished, _, err = service.Recognize(context.Background(), peer.RecognitionRequest{PeerID: identity.ID, ExpectedStateRevision: &expected})
	if err != nil || !reestablished.Active() {
		t.Fatalf("reestablish revoked identity=%+v err=%v", reestablished, err)
	}
	fresh, err := service.ObserveGateway(context.Background(), "gateway", "telegram", "offline", now)
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := service.Resolve(context.Background(), fresh, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || resolution.Status != peer.ResolutionUnknown {
		t.Fatalf("revoked route resolved=%+v err=%v", resolution, err)
	}
}

func TestRecognitionRejectsKnownInvalidAssociations(t *testing.T) {
	for _, tc := range []struct {
		name    string
		scope   []string
		expired bool
		revoke  bool
	}{{"scope", []string{"other"}, false, false}, {"expired", []string{peer.ScopeConversation}, true, false}, {"revoked", []string{peer.ScopeConversation}, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
			defer store.Close()
			evidence := observe(t, service, "gateway", tc.name)
			now := time.Now().UTC()
			verifiedAt := now.Add(-2 * time.Hour)
			verification := peer.Verification{Method: peer.VerificationMethodRecognition, Scope: tc.scope, Assurance: peer.AssuranceAccount, VerifiedAt: verifiedAt, Provenance: "test"}
			if tc.expired {
				expiry := now.Add(-time.Hour)
				verification.FreshUntil = &expiry
			}
			binding := peer.Binding{SchemaVersion: peer.SchemaVersion, BindingID: "binding", PeerID: "known", Claim: peer.Claim{Namespace: evidence.AccountNamespace, Subject: evidence.AccountSubject, DisplayName: "Known"}, Evidence: evidence, Verification: verification}
			if err := store.(peer.Store).CreatePeerIdentityWithBinding(context.Background(), "doll", identity("known"), binding); err != nil {
				t.Fatal(err)
			}
			if tc.revoke {
				if err := service.Revoke(context.Background(), "binding", now); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID}); !errors.Is(err, peer.ErrInsufficientAssurance) {
				t.Fatalf("recognition error=%v", err)
			}
			identities, _ := service.Identities(context.Background())
			if len(identities) != 1 || identities[0].ID != "known" {
				t.Fatalf("duplicate identity=%+v", identities)
			}
			if _, _, err := service.Relationship(context.Background(), "known"); !errors.Is(err, peer.ErrRelationshipNotFound) {
				t.Fatalf("relationship published=%v", err)
			}
		})
	}
}

func TestConcurrentRelationshipRecognitionKeepsOneCanonicalIdentity(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	evidence := observe(t, service, "gateway", "concurrent")
	start := make(chan struct{})
	ids := make(chan peer.ID, 2)
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for i := 0; i < 2; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			identity, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
			if err == nil {
				ids <- identity.ID
			}
			errs <- err
		}()
	}
	close(start)
	wait.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent recognition=%v", err)
		}
	}
	var canonical peer.ID
	for id := range ids {
		if canonical == "" {
			canonical = id
		} else if id != canonical {
			t.Fatalf("identity split %s/%s", canonical, id)
		}
	}
	identities, _ := service.Identities(context.Background())
	relationships, _ := service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 10})
	if len(identities) != 1 || len(relationships) != 1 {
		t.Fatalf("identities=%d relationships=%d", len(identities), len(relationships))
	}
}

func TestRecognitionRechecksAssuranceWhenAssociationAppearsBetweenLookups(t *testing.T) {
	store, canonicalService := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	evidence := observe(t, canonicalService, "gateway", "snapshot-race")
	racingStore := &recognitionLookupRaceStore{Store: store.(peer.Store), firstLookup: make(chan struct{}), release: make(chan struct{})}
	racingService, err := peer.NewService(racingStore, "doll")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		identity peer.Identity
		err      error
	}
	concurrent := make(chan result, 1)
	go func() {
		identity, _, _, recognizeErr := racingService.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
		concurrent <- result{identity: identity, err: recognizeErr}
	}()
	<-racingStore.firstLookup
	canonical, _, _, err := canonicalService.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	close(racingStore.release)
	other := <-concurrent
	if other.err != nil {
		t.Fatalf("concurrent recognition: %v", other.err)
	}
	if other.identity.ID != canonical.ID {
		t.Fatalf("canonical Peer split: first=%s concurrent=%s", canonical.ID, other.identity.ID)
	}
	resolution, err := canonicalService.Resolve(context.Background(), evidence, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || resolution.Status != peer.ResolutionVerified || resolution.PeerID != canonical.ID {
		t.Fatalf("resolution=%+v err=%v", resolution, err)
	}
}

func TestConcurrentRelationshipMutationsAdvanceStateOnce(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	evidence := observe(t, service, "gateway", "mutation")
	identity, relationship, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		<-start
		_, _, err := service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedStateRevision: relationship.StateRevision, Content: "A concurrent revision.", Provenance: "test"})
		results <- err
	}()
	go func() {
		defer wait.Done()
		<-start
		_, err := service.EndRelationship(context.Background(), identity.ID, relationship.StateRevision)
		results <- err
	}()
	close(start)
	wait.Wait()
	close(results)
	successes := 0
	for result := range results {
		if result == nil {
			successes++
		}
	}
	current, _, err := service.Relationship(context.Background(), identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if successes != 1 || current.StateRevision != relationship.StateRevision+1 {
		t.Fatalf("successes=%d current=%+v", successes, current)
	}
}
