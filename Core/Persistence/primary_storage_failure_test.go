package persistence_test

import (
	"context"
	"database/sql"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	_ "modernc.org/sqlite"
	"path/filepath"
	"testing"
)

func TestPrimaryUpdateFailureRollsBackNewEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	store, service := open(t, path, "doll")
	defer store.Close()
	a, _ := recognizePrimaryCandidate(t, service, "a")
	state, err := applyTestPrimary(store, "doll", peer.PrimaryEstablish, a, "", peer.AssuranceReverified, "")
	if err != nil {
		t.Fatal(err)
	}
	db, _ := sql.Open("sqlite", path)
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_primary_update BEFORE UPDATE ON peer_primary_state BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = applyTestPrimary(store, "doll", peer.PrimaryAffirm, a, "", peer.AssuranceAccount, state.LastEventID); err == nil {
		t.Fatal("expected failure")
	}
	current, _ := service.Primary(context.Background())
	events, _ := service.PrimaryEvents(context.Background())
	if current != state || len(events) != 1 {
		t.Fatalf("state=%+v events=%d", current, len(events))
	}
}
