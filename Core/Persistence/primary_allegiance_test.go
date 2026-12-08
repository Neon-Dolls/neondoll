package persistence_test

import (
	"context"
	"errors"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/google/uuid"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func recognizePrimaryCandidate(t *testing.T, service *peer.Service, subject string) (peer.ID, peer.Relationship) {
	t.Helper()
	e := observe(t, service, "gateway", subject)
	identity, relationship, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: e.EvidenceID, DisplayName: subject, InitialDescription: "Relationship with " + subject, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return identity.ID, relationship
}
func applyTestPrimary(store any, doll string, kind peer.PrimaryEventType, actor, target peer.ID, assurance peer.Assurance, expected string) (peer.PrimaryState, error) {
	id := uuid.NewString()
	event := peer.PrimaryEvent{SchemaVersion: peer.SchemaVersion, EventID: id, Type: kind, At: time.Now().UTC(), TieBreaker: id, ActorKind: peer.ActorPeer, ActorPeerID: actor, PeerID: actor, TargetPeerID: target, Assurance: assurance, Provenance: "persistence-fixture"}
	return store.(peer.Store).ApplyPrimaryEvent(context.Background(), doll, event, expected)
}
func TestPrimaryAllegianceLifecycleAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	a, rel := recognizePrimaryCandidate(t, service, "a")
	state, err := applyTestPrimary(store, "doll", peer.PrimaryEstablish, a, "", peer.AssuranceReverified, "")
	if err != nil {
		t.Fatal(err)
	}
	state, err = service.RequestPrimaryRelease(context.Background(), state.LastEventID, "test")
	if err != nil {
		t.Fatal(err)
	}
	requestID := state.ReleaseRequestEventID
	state, err = applyTestPrimary(store, "doll", peer.PrimaryAffirm, a, "", peer.AssuranceAccount, state.LastEventID)
	if err != nil || state.ReleaseRequestEventID != requestID {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	state, err = applyTestPrimary(store, "doll", peer.PrimaryReleaseGrant, a, "", peer.AssuranceReverified, state.LastEventID)
	if err != nil || state.PeerID != "" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err = service.EndRelationship(context.Background(), a, rel.StateRevision); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, service = open(t, path, "doll")
	defer store.Close()
	restored, err := service.Primary(context.Background())
	if err != nil || restored != state {
		t.Fatalf("restored=%+v want=%+v err=%v", restored, state, err)
	}
}
func TestPrimaryPersistenceGuardsAndReplay(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	a, relA := recognizePrimaryCandidate(t, service, "a")
	b, relB := recognizePrimaryCandidate(t, service, "b")
	if _, err := service.EndRelationship(context.Background(), b, relB.StateRevision); err != nil {
		t.Fatal(err)
	}
	if _, err := applyTestPrimary(store, "doll", peer.PrimaryEstablish, b, "", peer.AssuranceReverified, ""); !errors.Is(err, peer.ErrRelationshipEnded) {
		t.Fatalf("ended=%v", err)
	}
	state, err := applyTestPrimary(store, "doll", peer.PrimaryEstablish, a, "", peer.AssuranceReverified, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.EndRelationship(context.Background(), a, relA.StateRevision); !errors.Is(err, peer.ErrPrimaryRelationship) {
		t.Fatalf("end=%v", err)
	}
	events, _ := service.PrimaryEvents(context.Background())
	if _, err = store.(peer.Store).ApplyPrimaryEvent(context.Background(), "doll", events[0], state.LastEventID); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("replay=%v", err)
	}
	if _, err = applyTestPrimary(store, "doll", peer.PrimaryAffirm, a, "", peer.AssuranceAccount, ""); !errors.Is(err, peer.ErrStalePrimary) {
		t.Fatalf("stale=%v", err)
	}
}
func TestConcurrentPrimaryEstablishmentHasOneWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	storeA, service := open(t, path, "doll")
	defer storeA.Close()
	a, _ := recognizePrimaryCandidate(t, service, "a")
	b, _ := recognizePrimaryCandidate(t, service, "b")
	storeB, _ := open(t, path, "doll")
	defer storeB.Close()
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, v := range []struct {
		s  any
		id peer.ID
	}{{storeA, a}, {storeB, b}} {
		wg.Add(1)
		go func(v struct {
			s  any
			id peer.ID
		}) {
			defer wg.Done()
			<-start
			_, err := applyTestPrimary(v.s, "doll", peer.PrimaryEstablish, v.id, "", peer.AssuranceReverified, "")
			errs <- err
		}(v)
	}
	close(start)
	wg.Wait()
	close(errs)
	success := 0
	for err := range errs {
		if err == nil {
			success++
		} else if !errors.Is(err, peer.ErrStalePrimary) {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatalf("success=%d", success)
	}
}
