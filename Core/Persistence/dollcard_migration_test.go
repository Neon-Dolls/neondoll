package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func TestFullMigrationConcurrentInitializationAndCompletionAreMonotonic(t *testing.T) {
	ctx := context.Background()
	opened, err := NewStore(filepath.Join(t.TempDir(), "core.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	store := opened.(*store)
	var wg sync.WaitGroup
	errorsSeen := make(chan error, 2)
	for _, restoreID := range []string{"archive-a", "archive-b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, beginErr := store.BeginFullDollCardMigration(ctx, "doll", id, nil)
			errorsSeen <- beginErr
		}(restoreID)
	}
	wg.Wait()
	close(errorsSeen)
	successes, conflicts := 0, 0
	for beginErr := range errorsSeen {
		switch {
		case beginErr == nil:
			successes++
		case errors.Is(beginErr, ErrRestoreConflict):
			conflicts++
		default:
			t.Fatalf("begin error=%v", beginErr)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
	migration, err := store.LoadFullDollCardMigration(ctx, "doll")
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"state_memory", "peers_authority", "skills", "opaque"} {
		if err = store.CommitFullDollCardMigrationStage(ctx, "doll", migration.RestoreID, stage); err != nil {
			t.Fatal(err)
		}
	}
	report, _ := json.Marshal(map[string]any{"complete": true})
	status, err := store.CompleteFullDollCardMigration(ctx, "doll", migration.RestoreID, []string{"state_memory", "peers_authority", "skills", "opaque"}, report)
	if err != nil || status != MigrationActive {
		t.Fatalf("status=%s err=%v", status, err)
	}
	status, err = store.CompleteFullDollCardMigration(ctx, "doll", migration.RestoreID, []string{"missing-stage"}, report)
	if err != nil || status != MigrationActive {
		t.Fatalf("repeat status=%s err=%v", status, err)
	}
	if err = store.CommitFullDollCardMigrationStage(ctx, "doll", migration.RestoreID, "late"); !errors.Is(err, ErrRestoreConflict) {
		t.Fatalf("active migration regressed: %v", err)
	}
}
