package dollmind

import (
	"context"
	"testing"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
)

func testPrimaryService(t *testing.T, store persistence.Store, dollID string, peerID peer.ID) *peer.Service {
	t.Helper()
	if _, err := store.LoadDoll(context.Background(), dollID); err != nil {
		state := dollstate.NewDollState()
		state.Identity = dollstate.Identity{DollID: dollID, CanonicalName: dollID}
		if err = store.SaveDoll(context.Background(), &state); err != nil {
			t.Fatal(err)
		}
	}
	service, err := peer.NewService(store.(peer.Store), dollID)
	if err != nil {
		t.Fatal(err)
	}
	if current, currentErr := service.Primary(context.Background()); currentErr == nil && current.PeerID != "" {
		if current.PeerID != peerID {
			t.Fatalf("current Primary = %q, want %q", current.PeerID, peerID)
		}
		return service
	}
	now := time.Now().UTC()
	evidence, err := service.ObserveGateway(context.Background(), "gateway", "test", string(peerID), now)
	if err != nil {
		t.Fatal(err)
	}
	identity := peer.Identity{SchemaVersion: peer.SchemaVersion, ID: peerID, CreatedAt: now}
	if _, err = service.Establish(context.Background(), identity, peer.BindingRequest{BindingID: "binding-" + string(peerID), PeerID: peerID, EvidenceID: evidence.EvidenceID}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, Provenance: "test"}); err != nil {
		t.Fatal(err)
	}
	event := peer.PrimaryEvent{SchemaVersion: peer.SchemaVersion, EventID: "primary-" + string(peerID), Type: peer.PrimaryEstablish, At: now, TieBreaker: "test", ActorKind: peer.ActorPeer, ActorPeerID: peerID, PeerID: peerID, Assurance: peer.AssuranceReverified, Provenance: "test"}
	if _, err = store.(peer.Store).ApplyPrimaryEvent(context.Background(), dollID, event, ""); err != nil {
		t.Fatal(err)
	}
	return service
}
