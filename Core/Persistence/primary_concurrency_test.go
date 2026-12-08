package persistence_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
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
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		<-start
		_, err := serviceA.EstablishPrimary(context.Background(), verifiedActor(id), id, "")
		results <- err
	}()
	go func() {
		defer wait.Done()
		<-start
		_, err := serviceB.EndRelationship(context.Background(), id, relationship.StateRevision)
		results <- err
	}()
	close(start)
	wait.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else if !errors.Is(err, peer.ErrRelationshipEnded) && !errors.Is(err, peer.ErrPrimaryRelationship) {
			t.Fatalf("unexpected race error=%v", err)
		}
	}
	state, err := serviceA.Primary(context.Background())
	if err != nil || successes != 1 {
		t.Fatalf("successes=%d state=%+v err=%v", successes, state, err)
	}
	current, _, err := serviceA.Relationship(context.Background(), id)
	if err != nil || (state.PeerID == id && !current.Active()) {
		t.Fatalf("invalid invariant state=%+v relationship=%+v err=%v", state, current, err)
	}
}

func TestRelationshipEndingRacesPrimaryTransferAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	storeA, serviceA := open(t, path, "doll")
	defer storeA.Close()
	a, _ := recognizePrimaryCandidate(t, serviceA, "primary")
	b, relationshipB := recognizePrimaryCandidate(t, serviceA, "target")
	state, err := serviceA.EstablishPrimary(context.Background(), verifiedActor(a), a, "")
	if err != nil {
		t.Fatal(err)
	}
	storeB, serviceB := open(t, path, "doll")
	defer storeB.Close()
	start := make(chan struct{})
	results := make(chan error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		<-start
		_, err := serviceA.TransferPrimary(context.Background(), verifiedActor(a), b, state.LastEventID)
		results <- err
	}()
	go func() {
		defer wait.Done()
		<-start
		_, err := serviceB.EndRelationship(context.Background(), b, relationshipB.StateRevision)
		results <- err
	}()
	close(start)
	wait.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else if !errors.Is(err, peer.ErrRelationshipEnded) && !errors.Is(err, peer.ErrPrimaryRelationship) {
			t.Fatalf("unexpected race error=%v", err)
		}
	}
	currentState, err := serviceA.Primary(context.Background())
	if err != nil || successes != 1 {
		t.Fatalf("successes=%d state=%+v err=%v", successes, currentState, err)
	}
	currentTarget, _, err := serviceA.Relationship(context.Background(), b)
	if err != nil || (currentState.PeerID == b && !currentTarget.Active()) {
		t.Fatalf("invalid invariant state=%+v relationship=%+v err=%v", currentState, currentTarget, err)
	}
}
