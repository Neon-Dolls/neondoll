package persistence_test

import (
	"context"
	"errors"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"path/filepath"
	"sync"
	"testing"
)

func TestRelationshipEndingRacesPrimaryEstablishmentAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	storeA, serviceA := open(t, path, "doll")
	defer storeA.Close()
	id, relationship := recognizePrimaryCandidate(t, serviceA, "candidate")
	storeB, serviceB := open(t, path, "doll")
	defer storeB.Close()
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, err := applyTestPrimary(storeA, "doll", peer.PrimaryEstablish, id, "", peer.AssuranceReverified, "")
		results <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		_, err := serviceB.EndRelationship(context.Background(), id, relationship.StateRevision)
		results <- err
	}()
	close(start)
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else if !errors.Is(err, peer.ErrRelationshipEnded) && !errors.Is(err, peer.ErrPrimaryRelationship) {
			t.Fatal(err)
		}
	}
	state, _ := serviceA.Primary(context.Background())
	current, _, _ := serviceA.Relationship(context.Background(), id)
	if success != 1 || (state.PeerID == id && !current.Active()) {
		t.Fatalf("success=%d state=%+v rel=%+v", success, state, current)
	}
}
