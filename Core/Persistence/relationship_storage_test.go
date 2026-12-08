package persistence_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	_ "modernc.org/sqlite"
)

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

func TestRelationshipLifecyclePersistenceFailurePreservesCommittedState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	defer store.Close()
	evidence := observe(t, service, "gateway", "update-failure")
	identity, relationship, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_relationship_update BEFORE UPDATE ON peer_relationships BEGIN SELECT RAISE(FAIL, 'injected update failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = service.EndRelationship(context.Background(), identity.ID, relationship.StateRevision); err == nil {
		t.Fatal("ending unexpectedly succeeded")
	}
	current, _, err := service.Relationship(context.Background(), identity.ID)
	if err != nil || !current.Active() || current.StateRevision != relationship.StateRevision {
		t.Fatalf("state changed=%+v err=%v", current, err)
	}
}

func TestRelationshipCatalogIsBoundedAndDollScoped(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	for i := 0; i < 105; i++ {
		evidence := observe(t, service, "gateway", fmt.Sprintf("subject-%03d", i))
		label := fmt.Sprintf("Label %03d", i)
		if _, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, DisplayName: label}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := service.Relationships(context.Background(), peer.RelationshipQuery{Offset: 1, Limit: 2})
	if err != nil || len(page) != 2 {
		t.Fatalf("page=%#v err=%v", page, err)
	}
	bounded, err := service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 100})
	if err != nil || len(bounded) != 100 {
		t.Fatalf("bounded=%d err=%v", len(bounded), err)
	}
	if _, err = service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 101}); !errors.Is(err, peer.ErrInvalidRelationship) {
		t.Fatalf("unbounded=%v", err)
	}
	all, err := service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	first := all[0].Relationship
	secondEvidence := observe(t, service, "gateway-two", "same-person")
	if _, err = service.Bind(context.Background(), peer.BindingRequest{BindingID: "second-label", PeerID: first.PeerID, EvidenceID: secondEvidence.EvidenceID, DisplayName: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	filtered, err := service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 10, Text: "alp"})
	if err != nil || len(filtered) != 1 || filtered[0].DisplayLabel != "Alpha" {
		t.Fatalf("filtered=%+v err=%v", filtered, err)
	}
	ended, err := service.EndRelationship(context.Background(), first.PeerID, first.StateRevision)
	if err != nil {
		t.Fatal(err)
	}
	active, err := service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 10, Text: "Alpha"})
	if err != nil || len(active) != 0 {
		t.Fatalf("ended active result=%+v err=%v", active, err)
	}
	withEnded, err := service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 10, Text: "Alpha", IncludeEnded: true})
	if err != nil || len(withEnded) != 1 || withEnded[0].Relationship.StateRevision != ended.StateRevision || withEnded[0].Relationship.Active() {
		t.Fatalf("ended discovery=%+v err=%v", withEnded, err)
	}
}

func TestRelationshipCatalogBoundsDisplayLabels(t *testing.T) {
	store, service := open(t, filepath.Join(t.TempDir(), "core.db"), "doll")
	defer store.Close()
	evidence := observe(t, service, "gateway", "long-label")
	label := strings.Repeat("界", peer.MaxRelationshipDisplayLabelRunes+50)
	if _, _, _, err := service.Recognize(context.Background(), peer.RecognitionRequest{EvidenceID: evidence.EvidenceID, DisplayName: label}); err != nil {
		t.Fatal(err)
	}
	results, err := service.Relationships(context.Background(), peer.RelationshipQuery{Limit: 10})
	if err != nil || len(results) != 1 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	if got := utf8.RuneCountInString(results[0].DisplayLabel); got != peer.MaxRelationshipDisplayLabelRunes {
		t.Fatalf("display label runes=%d", got)
	}
}
