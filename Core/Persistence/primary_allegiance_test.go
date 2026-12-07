package persistence_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	_ "modernc.org/sqlite"
)

func recognizePrimaryCandidate(t *testing.T, service *peer.Service, subject string) (peer.ID, peer.Relationship) {
	t.Helper()
	evidence := observe(t, service, "gateway", subject)
	identity, relationship, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, DisplayName: subject, InitialDescription: "Relationship with " + subject, Provenance: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return identity.ID, relationship
}

func verifiedActor(id peer.ID) peer.VerifiedPrimaryActor {
	return peer.VerifiedPrimaryActor{AuthenticatedPeerID: id, LogicalPeerID: id, Assurance: peer.AssuranceReverified, Provenance: "trusted-test-verification"}
}

func TestPrimaryAllegianceLifecycleAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	a, relationshipA := recognizePrimaryCandidate(t, service, "peer-a")
	b, _ := recognizePrimaryCandidate(t, service, "peer-b")
	state, err := service.Primary(context.Background())
	if err != nil || state.PeerID != "" || state.Revision != 0 {
		t.Fatalf("initial=%+v err=%v", state, err)
	}
	state, err = service.EstablishPrimary(context.Background(), verifiedActor(a), a, "")
	if err != nil || state.PeerID != a || state.Revision != 1 {
		t.Fatalf("established=%+v err=%v", state, err)
	}
	state, err = service.AffirmPrimary(context.Background(), verifiedActor(a), state.LastEventID)
	if err != nil || state.PeerID != a || state.Revision != 2 {
		t.Fatalf("affirmed=%+v err=%v", state, err)
	}
	state, err = service.RequestPrimaryRelease(context.Background(), state.LastEventID, "doll-request:test")
	if err != nil || !state.ReleaseRequested || state.Revision != 3 {
		t.Fatalf("requested=%+v err=%v", state, err)
	}
	accountActor := verifiedActor(a)
	accountActor.Assurance = peer.AssuranceAccount
	state, err = service.AffirmPrimary(context.Background(), accountActor, state.LastEventID)
	if err != nil || !state.ReleaseRequested || state.Revision != 4 {
		t.Fatalf("affirmation cleared request: %+v err=%v", state, err)
	}
	state, err = service.GrantPrimaryRelease(context.Background(), verifiedActor(a), state.LastEventID)
	if err != nil || state.PeerID != "" || state.ReleaseRequested || state.Revision != 5 {
		t.Fatalf("released=%+v err=%v", state, err)
	}
	if _, description, readErr := service.Relationship(context.Background(), a); readErr != nil || description == nil || description.Content != "Relationship with peer-a" {
		t.Fatalf("release changed relationship description=%+v err=%v", description, readErr)
	}
	if _, err = service.EndRelationship(context.Background(), a, relationshipA.StateRevision); err != nil {
		t.Fatalf("former Primary relationship cannot end: %v", err)
	}
	state, err = service.EstablishPrimary(context.Background(), verifiedActor(b), b, state.LastEventID)
	if err != nil || state.PeerID != b || state.Revision != 6 {
		t.Fatalf("second establishment=%+v err=%v", state, err)
	}
	events, err := service.PrimaryEvents(context.Background())
	if err != nil || len(events) != 6 {
		t.Fatalf("events=%d err=%v", len(events), err)
	}
	for i := 1; i < len(events); i++ {
		if !events[i].At.After(events[i-1].At) {
			t.Fatalf("non-monotonic trusted timestamps: %+v", events)
		}
	}
	store.Close()
	store, service = open(t, path, "doll")
	defer store.Close()
	restored, err := service.Primary(context.Background())
	if err != nil || restored != state {
		t.Fatalf("restored=%+v want=%+v err=%v", restored, state, err)
	}
}

func TestPrimaryTransitionValidationAndActiveRelationshipGuard(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	a, relationshipA := recognizePrimaryCandidate(t, service, "peer-a")
	b, relationshipB := recognizePrimaryCandidate(t, service, "peer-b")
	if _, err := service.RequestPrimaryRelease(context.Background(), "", "doll-request:test"); !errors.Is(err, peer.ErrPrimaryNotFound) {
		t.Fatalf("release request without Primary=%v", err)
	}
	if _, err := service.AffirmPrimary(context.Background(), verifiedActor(a), ""); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("affirmation established allegiance=%v", err)
	}
	weak := verifiedActor(a)
	weak.Assurance = peer.AssuranceAccount
	if _, err := service.EstablishPrimary(context.Background(), weak, a, ""); !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("weak establishment=%v", err)
	}
	wrong := verifiedActor(b)
	wrong.LogicalPeerID = a
	if _, err := service.EstablishPrimary(context.Background(), wrong, a, ""); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("unrelated actor=%v", err)
	}
	if _, err := service.EndRelationship(context.Background(), b, relationshipB.StateRevision); err != nil {
		t.Fatal(err)
	}
	if _, err := service.EstablishPrimary(context.Background(), verifiedActor(b), b, ""); !errors.Is(err, peer.ErrRelationshipEnded) {
		t.Fatalf("ended target=%v", err)
	}
	state, err := service.EstablishPrimary(context.Background(), verifiedActor(a), a, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.EndRelationship(context.Background(), a, relationshipA.StateRevision); !errors.Is(err, peer.ErrPrimaryRelationship) {
		t.Fatalf("active Primary ended=%v", err)
	}
	if _, err = service.GrantPrimaryRelease(context.Background(), verifiedActor(a), state.LastEventID); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("release without request=%v", err)
	}
	if _, err = service.TransferPrimary(context.Background(), weak, b, state.LastEventID); !errors.Is(err, peer.ErrInsufficientAssurance) {
		t.Fatalf("weak transfer=%v", err)
	}
	if _, err = service.TransferPrimary(context.Background(), verifiedActor(a), b, state.LastEventID); !errors.Is(err, peer.ErrRelationshipEnded) {
		t.Fatalf("transfer to ended relationship=%v", err)
	}
	current, _, _ := service.Relationship(context.Background(), a)
	if !current.Active() {
		t.Fatal("rejected transitions changed Primary relationship")
	}
}

func TestPrimaryTransferAndStaleReplayProtection(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	a, relationshipA := recognizePrimaryCandidate(t, service, "peer-a")
	b, relationshipB := recognizePrimaryCandidate(t, service, "peer-b")
	state, err := service.EstablishPrimary(context.Background(), verifiedActor(a), a, "")
	if err != nil {
		t.Fatal(err)
	}
	stale := state.LastEventID
	wrong := verifiedActor(b)
	wrong.LogicalPeerID = a
	if _, err = service.TransferPrimary(context.Background(), wrong, b, state.LastEventID); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("unrelated actor transferred allegiance=%v", err)
	}
	state, err = service.TransferPrimary(context.Background(), verifiedActor(a), b, state.LastEventID)
	if err != nil || state.PeerID != b || state.Revision != 2 {
		t.Fatalf("transfer=%+v err=%v", state, err)
	}
	if _, description, readErr := service.Relationship(context.Background(), a); readErr != nil || description == nil || description.Content != "Relationship with peer-a" {
		t.Fatalf("transfer changed former relationship description=%+v err=%v", description, readErr)
	}
	if _, err = service.AffirmPrimary(context.Background(), verifiedActor(b), stale); !errors.Is(err, peer.ErrStalePrimary) {
		t.Fatalf("stale operation=%v", err)
	}
	if _, err = service.EndRelationship(context.Background(), a, relationshipA.StateRevision); err != nil {
		t.Fatalf("former Primary cannot end=%v", err)
	}
	if _, err = service.EndRelationship(context.Background(), b, relationshipB.StateRevision); !errors.Is(err, peer.ErrPrimaryRelationship) {
		t.Fatalf("new Primary ended=%v", err)
	}
}

func TestPrimaryEventReplayIsRejected(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	a, _ := recognizePrimaryCandidate(t, service, "peer-a")
	state, err := service.EstablishPrimary(context.Background(), verifiedActor(a), a, "")
	if err != nil {
		t.Fatal(err)
	}
	events, err := service.PrimaryEvents(context.Background())
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	if _, err = store.(peer.Store).ApplyPrimaryEvent(context.Background(), "doll", events[0], state.LastEventID); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("replayed event=%v", err)
	}
	current, _ := service.Primary(context.Background())
	if current != state {
		t.Fatalf("replay changed state=%+v want=%+v", current, state)
	}
}

func TestConcurrentPrimaryEstablishmentHasOneWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	storeA, serviceA := open(t, path, "doll")
	defer storeA.Close()
	a, _ := recognizePrimaryCandidate(t, serviceA, "peer-a")
	b, _ := recognizePrimaryCandidate(t, serviceA, "peer-b")
	storeB, serviceB := open(t, path, "doll")
	defer storeB.Close()
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for _, candidate := range []struct {
		service *peer.Service
		id      peer.ID
	}{{serviceA, a}, {serviceB, b}} {
		wait.Add(1)
		go func(candidate struct {
			service *peer.Service
			id      peer.ID
		}) {
			defer wait.Done()
			<-start
			_, err := candidate.service.EstablishPrimary(context.Background(), verifiedActor(candidate.id), candidate.id, "")
			errs <- err
		}(candidate)
	}
	close(start)
	wait.Wait()
	close(errs)
	successes := 0
	for err := range errs {
		if err == nil {
			successes++
		} else if !errors.Is(err, peer.ErrStalePrimary) {
			t.Fatalf("unexpected concurrent error=%v", err)
		}
	}
	state, err := serviceA.Primary(context.Background())
	if err != nil || successes != 1 || (state.PeerID != a && state.PeerID != b) {
		t.Fatalf("successes=%d state=%+v err=%v", successes, state, err)
	}
}

func TestPrimaryPersistenceFailureRollsBackEventAndState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	defer store.Close()
	a, _ := recognizePrimaryCandidate(t, service, "peer-a")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_primary_state BEFORE INSERT ON peer_primary_state BEGIN SELECT RAISE(FAIL, 'injected state failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = service.EstablishPrimary(context.Background(), verifiedActor(a), a, ""); err == nil {
		t.Fatal("establishment unexpectedly succeeded")
	}
	state, stateErr := service.Primary(context.Background())
	events, eventsErr := service.PrimaryEvents(context.Background())
	if stateErr != nil || eventsErr != nil || state.Revision != 0 || len(events) != 0 {
		t.Fatalf("partial state=%+v events=%+v errors=%v/%v", state, events, stateErr, eventsErr)
	}
}
