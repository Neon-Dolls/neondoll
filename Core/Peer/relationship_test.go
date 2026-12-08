package peer

import (
	"errors"
	"testing"
	"time"
)

func primaryEvent(id string, kind PrimaryEventType, at time.Time, peerID ID) PrimaryEvent {
	return PrimaryEvent{SchemaVersion: 1, EventID: id, Type: kind, At: at, TieBreaker: id, ActorKind: ActorPeer, ActorPeerID: peerID, PeerID: peerID, Assurance: AssuranceReverified, Provenance: "verified-test"}
}

func TestExactlyOnePrimaryPeerAndAuthorizedLifecycle(t *testing.T) {
	establish := primaryEvent("1", PrimaryEstablish, testTime, "peer-a")
	request := PrimaryEvent{SchemaVersion: 1, EventID: "2", Type: PrimaryReleaseRequest, At: testTime.Add(time.Minute), TieBreaker: "2", ActorKind: ActorDoll, PeerID: "peer-a", Assurance: AssuranceNone, Provenance: "doll-request"}
	grant := primaryEvent("3", PrimaryReleaseGrant, testTime.Add(2*time.Minute), "peer-a")
	state, err := ReplayPrimary([]PrimaryEvent{grant, establish, request})
	if err != nil || state.PeerID != "" {
		t.Fatalf("release: %+v %v", state, err)
	}
	second := primaryEvent("4", PrimaryEstablish, testTime.Add(time.Second), "peer-b")
	if _, err := ReplayPrimary([]PrimaryEvent{establish, second}); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("second primary: %v", err)
	}
}

func TestDuplicateReleaseRequestIsRejected(t *testing.T) {
	establish := primaryEvent("1", PrimaryEstablish, testTime, "peer-a")
	request := PrimaryEvent{SchemaVersion: 1, EventID: "2", Type: PrimaryReleaseRequest, At: testTime.Add(time.Minute), TieBreaker: "2", ActorKind: ActorDoll, PeerID: "peer-a", Assurance: AssuranceNone, Provenance: "doll-request"}
	duplicate := request
	duplicate.EventID, duplicate.TieBreaker, duplicate.At = "3", "3", testTime.Add(2*time.Minute)
	if _, err := ReplayPrimary([]PrimaryEvent{establish, request, duplicate}); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("duplicate release request=%v", err)
	}
}

func TestDollCannotGrantReleaseOrTransfer(t *testing.T) {
	release := primaryEvent("release", PrimaryReleaseGrant, testTime, "peer-a")
	release.ActorKind, release.ActorPeerID = ActorDoll, ""
	if err := release.Validate(); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("Doll release: %v", err)
	}
	transfer := primaryEvent("transfer", PrimaryTransfer, testTime, "peer-a")
	transfer.ActorKind, transfer.ActorPeerID, transfer.TargetPeerID = ActorDoll, "", "peer-b"
	if err := transfer.Validate(); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("Doll transfer: %v", err)
	}
}

func TestOnlyCurrentPrimaryCanTransfer(t *testing.T) {
	establish := primaryEvent("1", PrimaryEstablish, testTime, "peer-a")
	unauthorized := primaryEvent("2", PrimaryTransfer, testTime.Add(time.Minute), "peer-b")
	unauthorized.TargetPeerID = "peer-c"
	if _, err := ReplayPrimary([]PrimaryEvent{establish, unauthorized}); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("unauthorized transfer: %v", err)
	}
	authorized := primaryEvent("3", PrimaryTransfer, testTime.Add(time.Minute), "peer-a")
	authorized.TargetPeerID = "peer-b"
	state, err := ReplayPrimary([]PrimaryEvent{authorized, establish})
	if err != nil || state.PeerID != "peer-b" {
		t.Fatalf("transfer: %+v %v", state, err)
	}
}

func TestOnlyCurrentPrimaryCanGrantRelease(t *testing.T) {
	establish := primaryEvent("1", PrimaryEstablish, testTime, "peer-a")
	request := PrimaryEvent{SchemaVersion: 1, EventID: "2", Type: PrimaryReleaseRequest, At: testTime.Add(time.Minute), TieBreaker: "2", ActorKind: ActorDoll, PeerID: "peer-a", Assurance: AssuranceNone, Provenance: "doll-request"}
	grant := primaryEvent("3", PrimaryReleaseGrant, testTime.Add(2*time.Minute), "peer-b")
	if _, err := ReplayPrimary([]PrimaryEvent{establish, request, grant}); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("non-primary release grant: %v", err)
	}
	grant = primaryEvent("4", PrimaryReleaseGrant, testTime.Add(2*time.Minute), "peer-a")
	grant.Assurance = AssuranceAccount
	if err := grant.Validate(); !errors.Is(err, ErrInsufficientAssurance) {
		t.Fatalf("weak release assurance: %v", err)
	}
}

func TestOrdinaryRelationshipsRemainIndependent(t *testing.T) {
	relationships := []Relationship{{PeerID: "peer-a", StateRevision: 1, RecognizedAt: testTime}, {PeerID: "peer-b", StateRevision: 1, RecognizedAt: testTime}}
	if err := ValidateRelationships(relationships, PrimaryState{PeerID: "peer-a"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRelationships(relationships, PrimaryState{PeerID: "peer-c"}); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("unknown primary: %v", err)
	}
	ended := testTime.Add(time.Minute)
	relationships[0].EndedAt = &ended
	if err := ValidateRelationships(relationships, PrimaryState{PeerID: "peer-a"}); !errors.Is(err, ErrInvalidRelationship) {
		t.Fatalf("ended Primary relationship: %v", err)
	}
}

func TestReplayPrimaryRevisionIsDeterministic(t *testing.T) {
	establish := primaryEvent("1", PrimaryEstablish, testTime, "peer-a")
	affirm := primaryEvent("2", PrimaryAffirm, testTime.Add(time.Minute), "peer-a")
	request := PrimaryEvent{SchemaVersion: 1, EventID: "3", Type: PrimaryReleaseRequest, At: testTime.Add(2 * time.Minute), TieBreaker: "3", ActorKind: ActorDoll, PeerID: "peer-a", Assurance: AssuranceNone, Provenance: "doll-request"}
	state, err := ReplayPrimary([]PrimaryEvent{request, establish, affirm})
	if err != nil || state.Revision != 3 || state.LastEventID != request.EventID || !state.ReleaseRequested {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

type testCollectiveRepresentation struct{}

func (testCollectiveRepresentation) AuthorizesPrimaryActor(actor, logical ID, _ PrimaryEventType) bool {
	return actor == "representative" && logical == "collective"
}

func TestPrimaryActorAndLogicalIdentityAreDistinctContractRoles(t *testing.T) {
	event := primaryEvent("establish", PrimaryEstablish, testTime, "collective")
	event.ActorPeerID = "representative"
	if err := event.Validate(); err == nil {
		t.Fatal("individual model accepted an unrelated representative")
	}
	if err := event.ValidateRepresentation(testCollectiveRepresentation{}); err != nil {
		t.Fatalf("explicit representation resolver rejected event: %v", err)
	}
	if err := event.ValidateRepresentation(nil); err == nil {
		t.Fatal("missing representation resolver accepted event")
	}
}

func TestPrimaryAffirmationRequiresAccountAssuranceDuringValidationAndReplay(t *testing.T) {
	establish := primaryEvent("1", PrimaryEstablish, testTime, "peer-a")
	affirm := primaryEvent("2", PrimaryAffirm, testTime.Add(time.Minute), "peer-a")
	affirm.Assurance = AssuranceNone
	if err := affirm.ValidateRepresentation(IndividualPrimaryRepresentation{}); !errors.Is(err, ErrInsufficientAssurance) {
		t.Fatalf("validation=%v", err)
	}
	if _, err := ReplayPrimary([]PrimaryEvent{establish, affirm}); !errors.Is(err, ErrInsufficientAssurance) {
		t.Fatalf("replay=%v", err)
	}
}
