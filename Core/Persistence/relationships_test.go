package persistence_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	_ "modernc.org/sqlite"
)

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
	again, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil || again.ID != identity.ID {
		t.Fatalf("repeat recognition = %#v, %v", again, err)
	}
	next, err := service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedRevision: 1, Content: "I value their candid questions.", Provenance: "reflection:test"})
	if err != nil || next.Revision != 2 {
		t.Fatalf("revision = %#v, %v", next, err)
	}
	if _, err = service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedRevision: 1, Content: "stale", Provenance: "test"}); !errors.Is(err, peer.ErrStaleRelationship) {
		t.Fatalf("stale = %v", err)
	}
	if _, err = service.ReviseRelationship(context.Background(), peer.RelationshipRevisionRequest{PeerID: identity.ID, ExpectedRevision: 2, Content: strings.Repeat("x", 81), Provenance: "test"}); !errors.Is(err, peer.ErrRelationshipTooLarge) {
		t.Fatalf("oversize = %v", err)
	}
	if err = service.EndRelationship(context.Background(), identity.ID, 2); err != nil {
		t.Fatal(err)
	}
	if _, description, _ = service.Relationship(context.Background(), identity.ID); description == nil || description.Content != next.Content {
		t.Fatalf("ended description lost: %#v", description)
	}
	store.Close()
	store, service = openWithOptions(t, path, "doll", peer.WithRelationshipMaxTokens(20))
	defer store.Close()
	reestablished, rel, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil || reestablished.ID != identity.ID || !rel.Active() {
		t.Fatalf("reestablish = %#v %#v %v", reestablished, rel, err)
	}
	bindings, _ := service.Bindings(context.Background(), identity.ID)
	identities, _ := service.Identities(context.Background())
	if len(bindings) != 1 || len(identities) != 1 {
		t.Fatalf("duplicates: bindings=%d identities=%d", len(bindings), len(identities))
	}
}

func TestRecognitionTransactionRollsBackIdentityAndBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	defer store.Close()
	evidence := observe(t, service, "gateway", "rollback")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_relationship BEFORE INSERT ON peer_relationships BEGIN SELECT RAISE(FAIL, 'injected relationship failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID}); err == nil {
		t.Fatal("recognition unexpectedly succeeded")
	}
	identities, err := service.Identities(context.Background())
	if err != nil || len(identities) != 0 {
		t.Fatalf("partial identities=%+v err=%v", identities, err)
	}
}

func TestProtectedIdentityRelationshipCannotBeEnded(t *testing.T) {
	store, service := openWithOptions(t, filepath.Join(t.TempDir(), "core.db"), "doll", peer.WithProtectedIdentity("protected"))
	defer store.Close()
	evidence := observe(t, service, "gateway", "protected")
	if _, err := service.EstablishProtected(context.Background(), identity("protected"), peer.BindingRequest{BindingID: "protected-binding", PeerID: "protected", EvidenceID: evidence.EvidenceID}); err != nil {
		t.Fatal(err)
	}
	if err := store.(peer.Store).EstablishPeerRelationship(context.Background(), "doll", peer.Relationship{PeerID: "protected", RecognizedAt: time.Now().UTC(), Provenance: "trusted-setup"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := service.EndRelationship(context.Background(), "protected", 0); !errors.Is(err, peer.ErrProtectedIdentity) {
		t.Fatalf("end protected=%v", err)
	}
}

func TestRelationshipCatalogIsBoundedAndDollScoped(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	for i := 0; i < 5; i++ {
		evidence := observe(t, service, "gateway", string(rune('a'+i)))
		if _, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := service.Relationships(context.Background(), 1, 2)
	if err != nil || len(page) != 2 {
		t.Fatalf("page=%#v err=%v", page, err)
	}
	if _, err = service.Relationships(context.Background(), 0, 101); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("unbounded=%v", err)
	}
}
