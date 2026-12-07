package persistence_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	_ "modernc.org/sqlite"
)

func TestPrimaryUpdateFailureRollsBackNewEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	defer store.Close()
	a, _ := recognizePrimaryCandidate(t, service, "peer-a")
	state, err := service.EstablishPrimary(context.Background(), verifiedActor(a), a, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_primary_update BEFORE UPDATE ON peer_primary_state BEGIN SELECT RAISE(FAIL, 'injected update failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = service.AffirmPrimary(context.Background(), peer.VerifiedPrimaryActor{AuthenticatedPeerID: a, LogicalPeerID: a, Assurance: peer.AssuranceAccount, Provenance: "trusted-test"}, state.LastEventID); err == nil {
		t.Fatal("affirmation unexpectedly succeeded")
	}
	current, stateErr := service.Primary(context.Background())
	events, eventsErr := service.PrimaryEvents(context.Background())
	if stateErr != nil || eventsErr != nil || current != state || len(events) != 1 {
		t.Fatalf("partial state=%+v events=%+v errors=%v/%v", current, events, stateErr, eventsErr)
	}
}

func TestPrimaryAllegianceIsDollScoped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	storeA, serviceA := open(t, path, "doll-a")
	defer storeA.Close()
	a, _ := recognizePrimaryCandidate(t, serviceA, "peer-a")
	stateA, err := serviceA.EstablishPrimary(context.Background(), verifiedActor(a), a, "")
	if err != nil {
		t.Fatal(err)
	}
	storeB, serviceB := open(t, path, "doll-b")
	defer storeB.Close()
	stateB, err := serviceB.Primary(context.Background())
	if err != nil || stateA.PeerID != a || stateB.PeerID != "" || stateB.Revision != 0 {
		t.Fatalf("stateA=%+v stateB=%+v err=%v", stateA, stateB, err)
	}
}
