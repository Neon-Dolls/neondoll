package dollcard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	memorysqlite "github.com/Neon-Dolls/neondoll/Core/Memory/SQLite"
	permissionrequest "github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/DollState"
)

func TestStateMemoryV2RealFileRoundTripIntoFreshPersistence(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sourceStore, err := persistence.NewStore(filepath.Join(root, "source-core.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2038, 4, 5, 6, 7, 8, 0, time.UTC)
	preference := json.RawMessage(`{"theme":"violet","motion":true}`)
	state := &dollstate.DollState{
		Version:  dollstate.CurrentStateVersion,
		Identity: dollstate.Identity{DollID: "portable-doll", CanonicalName: "Portable", TemplateRef: "template-v2"},
		Soul:     dollstate.Soul{Revision: 3, Content: "# Soul\nA stable foundation."},
		Self:     dollstate.Self{RevisionID: "self-r7", Revision: 7, CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Content: "# Self\nI learn carefully.", DisplayName: "Nova", Pronouns: "she/her", Tagline: "Still becoming"},
		Avatar: dollstate.Avatar{Assets: []dollstate.AvatarAsset{
			{Path: "portrait.png", MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G', 0, 0xff}},
			{Path: "themes/neon.bin", MediaType: "application/octet-stream", Data: []byte{0, 1, 2, 3}},
		}},
		Preferences: dollstate.Preferences{Values: map[string]json.RawMessage{"presentation": preference}},
		Drives:      dollstate.Drives{Items: []dollstate.DriveItem{{ID: "drive-learn", Name: "Learn", Description: "Keep improving"}}},
		Goals:       dollstate.Goals{Items: []dollstate.GoalItem{{ID: "goal-test", Name: "Test migration", State: dollstate.GoalStateActive, DriveID: "drive-learn"}}},
		Intentions: dollstate.Intentions{Items: []dollstate.IntentionItem{
			{ID: "safe-pending", Subject: "review the restored state", WakeTime: now.Add(time.Hour).Format(time.RFC3339), State: dollstate.IntentionStatePending},
			{ID: "permission-pending", Subject: "perform approved source action", WakeTime: now.Add(-time.Hour).Format(time.RFC3339), State: dollstate.IntentionStatePending},
			{ID: "completed-action", Subject: "published the verified report", Description: "consequential action completed successfully", WakeTime: now.Add(-2 * time.Hour).Format(time.RFC3339), State: dollstate.IntentionStateCompleted},
		}},
	}
	if err = sourceStore.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	permissionStore := sourceStore.(permissionrequest.Store)
	if err = permissionStore.CreatePermissionRequest(ctx, &permissionrequest.Request{
		ID: "permission-source-only", DollID: state.Identity.DollID, RecipientPeerID: "source-primary",
		Origin: permissionrequest.OriginPolicyRequired, Capability: "external.publish", Operation: "send",
		Arguments: json.RawMessage(`{"target":"source-only"}`), Status: permissionrequest.StatusPending,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour), Correlation: permissionrequest.Correlation{IntentionID: "permission-pending"},
		ContinuationStatus: permissionrequest.ContinuationWaiting,
	}); err != nil {
		t.Fatal(err)
	}

	sourceMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "source-memory.sqlite"), DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	inline := portableMemoryRecord("memory-inline", now, memory.Content{MediaType: "text/plain", Transport: memory.TransportInline, Data: json.RawMessage(`"remember the violet garden"`)})
	streamBytes := []byte("streamed memory payload \x00 with unicode ☃")
	size := int64(len(streamBytes))
	stream := portableMemoryRecord("memory-stream", now.Add(time.Minute), memory.Content{MediaType: "text/plain", Transport: memory.TransportStream, Size: &size})
	rememberRecord(t, sourceMemory, inline, nil)
	rememberRecord(t, sourceMemory, stream, streamBytes)

	cardPath := filepath.Join(root, "portable.dollcard")
	cardFile, err := os.Create(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	bounds := DefaultStateMemoryBounds()
	bounds.MemoryRecords = 2 // exact configured boundary must still complete at EOF.
	exportReport, err := EncodeStateMemoryV2(ctx, state.Identity.DollID, sourceStore, sourceMemory, cardFile, bounds)
	if closeErr := cardFile.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if !exportReport.Memory.Completed || exportReport.Memory.Records != 2 || !reflect.DeepEqual(exportReport.UnsafeIntentions, []string{"permission-pending"}) {
		t.Fatalf("export report = %+v", exportReport)
	}
	if err = sourceMemory.Close(); err != nil {
		t.Fatal(err)
	}
	if err = sourceStore.Close(); err != nil {
		t.Fatal(err)
	}

	archive := openArchiveFile(t, cardPath, DefaultImportBounds())
	for _, kind := range stateMemorySections {
		if !archive.Index.SectionRepresented(string(kind)) {
			t.Fatalf("section %s not represented", kind)
		}
	}
	for _, kind := range []SectionKind{SectionSkills, SectionSecrets, SectionPeers, SectionAuthority, SectionExtensions} {
		if archive.Index.SectionRepresented(string(kind)) || !hasIssue(archive.Parsed.Report, "section_unrepresented", string(kind)) {
			t.Fatalf("section %s was not explicitly unrepresented: %+v", kind, archive.Parsed.Report)
		}
	}
	if archive.Parsed.Report.FullRestoreEligible {
		t.Fatal("M10.2 partial card became eligible for full restore")
	}
	copyPath := filepath.Join(root, "portable-copy.dollcard")
	copyFile, err := os.Create(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.Open(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := original.Stat()
	err = CopyArchiveV2(original, info.Size(), copyFile, DefaultImportBounds())
	_ = original.Close()
	if closeErr := copyFile.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	copied := openArchiveFile(t, copyPath, DefaultImportBounds())
	if copied.Parsed.Report.FullRestoreEligible || copied.Index.SectionRepresented("skills") {
		t.Fatalf("copy lost partial coverage: %+v", copied.Parsed.Report)
	}

	destinationStorePath := filepath.Join(root, "destination-core.sqlite")
	destinationStore, err := persistence.NewStore(destinationStorePath)
	if err != nil {
		t.Fatal(err)
	}
	destinationMemoryPath := filepath.Join(root, "destination-memory.sqlite")
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: destinationMemoryPath, DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	restoreReport, err := RestoreStateMemoryV2(ctx, archive, destinationStore, destinationMemory, bounds)
	if err != nil {
		t.Fatal(err)
	}
	if !restoreReport.Memory.Completed || len(restoreReport.Memory.Outcomes) != 2 || len(restoreReport.Limitations) != 1 || restoreReport.Limitations[0].ID != "permission-pending" {
		t.Fatalf("restore report = %+v", restoreReport)
	}
	if err = destinationMemory.Close(); err != nil {
		t.Fatal(err)
	}
	if err = destinationStore.Close(); err != nil {
		t.Fatal(err)
	}

	reopenedStore, err := persistence.NewStore(destinationStorePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedStore.Close()
	restored, err := reopenedStore.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.Identity, state.Identity) || !reflect.DeepEqual(restored.Soul, state.Soul) || !reflect.DeepEqual(restored.Self, state.Self) ||
		!reflect.DeepEqual(restored.Avatar, state.Avatar) || !reflect.DeepEqual(restored.Preferences, state.Preferences) ||
		!reflect.DeepEqual(restored.Drives, state.Drives) || !reflect.DeepEqual(restored.Goals, state.Goals) || len(restored.Intentions.Items) != 3 {
		t.Fatalf("restored state mismatch:\n got=%+v\nwant=%+v", restored, state)
	}
	if restored.Intentions.Items[1].ResumeSafety != dollstate.IntentionResumeRequiresReview || restored.Intentions.Items[2].State != dollstate.IntentionStateCompleted {
		t.Fatalf("restored intention safety/evidence = %+v", restored.Intentions.Items)
	}

	reopenedMemory, err := memorysqlite.Open(memorysqlite.Config{Path: destinationMemoryPath, DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedMemory.Close()
	captured := &capturingMemorySink{}
	memoryReport, err := reopenedMemory.Export(ctx, memory.ExportRequest{MaxRecords: 10, MaxBytes: 1 << 20}, captured)
	if err != nil || !memoryReport.Completed || len(captured.items) != 2 {
		t.Fatalf("reopened memory report=%+v items=%+v err=%v", memoryReport, captured.items, err)
	}
	if !bytes.Equal(captured.payload("memory-stream"), streamBytes) {
		t.Fatalf("stream payload changed: %x", captured.payload("memory-stream"))
	}
}

func TestStateMemoryV2RejectsInvalidMemoryBeforeDestinationWrite(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	stateStore, provider, archive := stateMemoryFixture(t, root, 1)
	defer stateStore.Close()
	defer provider.Close()
	section := sectionByKind(archive.Index, SectionMemories)
	bad := []byte("not a MemoryRecord\n")
	for index := range section.Entries {
		if section.Entries[index].Path == "memories/memories-000001.jsonl" {
			section.Entries[index] = newArchiveEntry(section.Entries[index].Path, bad)
			archive.Payloads[section.Entries[index].Path] = bad
		}
	}
	destination, err := persistence.NewStore(filepath.Join(root, "invalid-destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	destinationMemory := &countingImportProvider{Provider: provider}
	if _, err = RestoreStateMemoryV2(ctx, archive, destination, destinationMemory, DefaultStateMemoryBounds()); err == nil {
		t.Fatal("invalid Memory section restored")
	}
	if destinationMemory.importCalls != 0 {
		t.Fatalf("destination Memory Provider was called %d times", destinationMemory.importCalls)
	}
	if _, err = destination.LoadDoll(ctx, "fixture-doll"); !errors.Is(err, persistence.ErrDollNotFound) {
		t.Fatalf("destination state was partially written: %v", err)
	}
}

func TestStateMemoryV2ReportsProviderOutcomesAndIncompleteSource(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sourceStore, sourceMemory, archive := stateMemoryFixture(t, root, 2)
	defer sourceStore.Close()
	defer sourceMemory.Close()
	// The fixture is complete. Override the durable source report to exercise
	// honest incomplete-transfer reporting without changing valid records.
	section := sectionByKind(archive.Index, SectionMemories)
	var metadata memoryArchiveMetadata
	if err := json.Unmarshal(section.UnknownFields[memoryExportField], &metadata); err != nil {
		t.Fatal(err)
	}
	metadata.SourceExport.Completed = false
	metadata.SourceExport.Failures = []memory.TransferFailure{{Reason: "source limit reached"}}
	section.UnknownFields[memoryExportField], _ = json.Marshal(metadata)

	destination, err := persistence.NewStore(filepath.Join(root, "outcomes.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	reporter := &outcomeImportProvider{Provider: sourceMemory}
	report, err := RestoreStateMemoryV2(ctx, archive, destination, reporter, DefaultStateMemoryBounds())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Memory.Outcomes) != 2 || report.Memory.Outcomes[0].Disposition != memory.ImportTransformed || report.Memory.Outcomes[1].Disposition != memory.ImportRejected {
		t.Fatalf("per-record outcomes = %+v", report.Memory.Outcomes)
	}
	if report.SourceMemory.Completed || len(report.Limitations) != 1 || report.Limitations[0].Kind != "memory" {
		t.Fatalf("incomplete source report = %+v", report)
	}
}

func TestStateMemoryV2TransformedMemoryKeepsContinuationUnderReview(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sourceStore, sourceMemory, archive := stateMemoryFixture(t, root, 1)
	defer sourceStore.Close()
	defer sourceMemory.Close()
	intentions := dollstate.Intentions{Items: []dollstate.IntentionItem{{ID: "transformed-work", Subject: "continue using exact evidence", WakeTime: time.Now().UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}}
	encoded, _ := json.Marshal(intentions)
	archive.Payloads["intentions/intentions.json"] = encoded
	section := sectionByKind(archive.Index, SectionIntentions)
	section.Empty = false
	section.Entries = []ArchiveEntry{newArchiveEntry("intentions/intentions.json", encoded)}
	archive = rewriteArchive(t, archive.Index, archive.Payloads)

	destination, err := persistence.NewStore(filepath.Join(root, "transformed-destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	sqliteDestination, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "transformed-memory.sqlite"), DollID: "fixture-doll"})
	if err != nil {
		t.Fatal(err)
	}
	defer sqliteDestination.Close()
	provider := &transformingImportProvider{Provider: sqliteDestination}
	report, err := RestoreStateMemoryV2(ctx, archive, destination, provider, DefaultStateMemoryBounds())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Memory.Outcomes) != 1 || report.Memory.Outcomes[0].Disposition != memory.ImportTransformed || !hasLimitation(report.Limitations, "intention", "transformed-work") {
		t.Fatalf("transformed restore report = %+v", report)
	}
	restored, err := destination.LoadDoll(ctx, "fixture-doll")
	if err != nil {
		t.Fatal(err)
	}
	if restored.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview {
		t.Fatalf("transformed evidence activated Intention: %+v", restored.Intentions.Items[0])
	}
}

func TestStateMemoryV2DistinguishesExplicitEmptyFromUnrepresented(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := persistence.NewStore(filepath.Join(root, "empty-core.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state := &dollstate.DollState{
		Version:  dollstate.CurrentStateVersion,
		Identity: dollstate.Identity{DollID: "empty-doll", CanonicalName: "Empty"},
		Soul:     dollstate.Soul{Revision: 1, Content: "foundation"},
	}
	if err = store.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	provider, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "empty-memory.sqlite"), DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	var output bytes.Buffer
	if _, err = EncodeStateMemoryV2(ctx, state.Identity.DollID, store, provider, &output, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []SectionKind{SectionAvatar, SectionPreferences, SectionMemories, SectionDrives, SectionGoals, SectionIntentions} {
		section := sectionByKind(archive.Index, kind)
		if !archive.Index.SectionRepresented(string(kind)) || section == nil || !section.Empty {
			t.Fatalf("section %s not represented as explicitly empty: %+v", kind, section)
		}
	}
	skills := sectionByKind(archive.Index, SectionSkills)
	if archive.Index.SectionRepresented(string(SectionSkills)) || skills == nil || !skills.Empty {
		t.Fatalf("skills should be empty but unrepresented: %+v", skills)
	}
}

func TestStateMemoryV2IncompleteStreamExportIsRestorable(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := persistence.NewStore(filepath.Join(root, "partial-source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state := minimalPortableState("partial-stream")
	state.Intentions.Items = []dollstate.IntentionItem{{ID: "partial-work", Subject: "continue after evidence", WakeTime: time.Now().UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}
	if err = store.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	record := portableMemoryRecord("too-large", time.Now().UTC(), memory.Content{MediaType: "text/plain", Transport: memory.TransportStream})
	envelope, _ := memory.EncodeRecord(record)
	bounds := DefaultStateMemoryBounds()
	bounds.MemoryBytes = uint64(len(envelope) + 3)
	provider := &partialStreamExportProvider{record: record, payload: []byte("payload exceeds remaining bound")}
	var output bytes.Buffer
	report, err := EncodeStateMemoryV2(ctx, state.Identity.DollID, store, provider, &output, bounds)
	if err != nil {
		t.Fatal(err)
	}
	if report.Memory.Completed || report.Memory.Records != 1 || report.Memory.Bytes != bounds.MemoryBytes {
		t.Fatalf("attempted export report = %+v", report.Memory)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an older or independently produced card that truthfully reports
	// incomplete Memory but did not pre-annotate Intention safety. Restore must
	// enforce the boundary itself.
	var unmarked dollstate.Intentions
	if err = json.Unmarshal(archive.Payloads["intentions/intentions.json"], &unmarked); err != nil {
		t.Fatal(err)
	}
	unmarked.Items[0].ResumeSafety, unmarked.Items[0].ResumeReason = "", ""
	unmarkedJSON, _ := json.Marshal(unmarked)
	archive.Payloads["intentions/intentions.json"] = unmarkedJSON
	intentionsSection := sectionByKind(archive.Index, SectionIntentions)
	intentionsSection.Entries[0] = newArchiveEntry("intentions/intentions.json", unmarkedJSON)
	archive = rewriteArchive(t, archive.Index, archive.Payloads)
	section := sectionByKind(archive.Index, SectionMemories)
	if section == nil || !section.Empty {
		t.Fatalf("unsuccessful streamed record was published: %+v", section)
	}
	destination, err := persistence.NewStore(filepath.Join(root, "partial-destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "partial-destination-memory.sqlite"), DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer destinationMemory.Close()
	result, err := RestoreStateMemoryV2(ctx, archive, destination, destinationMemory, bounds)
	if err != nil {
		t.Fatal(err)
	}
	if result.SourceMemory.Completed || !result.Memory.Completed || !result.StateActivated {
		t.Fatalf("partial restore report = %+v", result)
	}
	restored, err := destination.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview || !hasLimitation(result.Limitations, "intention", "partial-work") {
		t.Fatalf("incomplete source activated Intention: state=%+v report=%+v", restored.Intentions.Items, result)
	}
}

func TestStateMemoryV2UnavailablePermissionInspectionBlocksPendingIntentions(t *testing.T) {
	ctx := context.Background()
	state := minimalPortableState("uninspected")
	state.Intentions.Items = []dollstate.IntentionItem{{ID: "pending", Subject: "possibly continued action", WakeTime: time.Now().UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}
	store := &plainDollStore{state: state}
	var output bytes.Buffer
	report, err := EncodeStateMemoryV2(ctx, state.Identity.DollID, store, &emptyMemoryProvider{}, &output, DefaultStateMemoryBounds())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(report.UnsafeIntentions, []string{"pending"}) {
		t.Fatalf("unsafe intentions = %+v", report.UnsafeIntentions)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	decoded, _, _, _, err := decodeStateMemoryArchive(ctx, archive, DefaultStateMemoryBounds())
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview {
		t.Fatalf("pending Intention became runnable: %+v", decoded.Intentions.Items[0])
	}
}

func TestStateMemoryV2PreservesLegacySelfPresentationWithoutActiveRevision(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := persistence.NewStore(filepath.Join(root, "legacy-self.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state := minimalPortableState("legacy-self")
	state.Self = dollstate.Self{DisplayName: "Legacy Nova", Pronouns: "they/them", Tagline: "presentation survives"}
	if err = store.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if _, err = EncodeStateMemoryV2(ctx, state.Identity.DollID, store, &emptyMemoryProvider{}, &output, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	if section := sectionByKind(archive.Index, SectionSelf); section == nil || section.Empty {
		t.Fatalf("legacy presentation-only Self omitted: %+v", section)
	}
	destination, err := persistence.NewStore(filepath.Join(root, "legacy-self-destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	if _, err = RestoreStateMemoryV2(ctx, archive, destination, &emptyMemoryProvider{}, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	restored, err := destination.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Self.Content != "" || restored.Self.DisplayName != state.Self.DisplayName || restored.Self.Pronouns != state.Self.Pronouns || restored.Self.Tagline != state.Self.Tagline {
		t.Fatalf("legacy Self presentation changed: %+v", restored.Self)
	}
}

func TestStateMemoryV2RoundTripsProductionEmptySoul(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source, err := persistence.NewStore(filepath.Join(root, "empty-soul-source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	state := dollstate.NewDollState()
	state.Identity = dollstate.Identity{DollID: "empty-soul", CanonicalName: "Daemon Doll"}
	if err = source.SaveDoll(ctx, &state); err != nil {
		t.Fatal(err)
	}
	sourceMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "empty-soul-memory.sqlite"), DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer sourceMemory.Close()
	var output bytes.Buffer
	if _, err = EncodeStateMemoryV2(ctx, state.Identity.DollID, source, sourceMemory, &output, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	soul := sectionByKind(archive.Index, SectionSoul)
	if soul == nil || !soul.Empty || !archive.Index.SectionRepresented(string(SectionSoul)) {
		t.Fatalf("empty Soul coverage = %+v", soul)
	}
	destination, err := persistence.NewStore(filepath.Join(root, "empty-soul-destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "empty-soul-destination-memory.sqlite"), DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer destinationMemory.Close()
	if _, err = RestoreStateMemoryV2(ctx, archive, destination, destinationMemory, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	restored, err := destination.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Soul.Revision != 0 || restored.Soul.Content != "" {
		t.Fatalf("empty Soul was invented: %+v", restored.Soul)
	}
}

func TestStateMemoryV2RejectedMemoryKeepsIntentionsSafeAndOutcomesSurviveRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source, err := persistence.NewStore(filepath.Join(root, "rejected-source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	state := minimalPortableState("rejected-memory")
	state.Intentions.Items = []dollstate.IntentionItem{{ID: "evidence-work", Subject: "act from retained evidence", WakeTime: time.Now().UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}
	if err = source.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	payload := []byte{0, 1, 2, 3}
	size := int64(len(payload))
	record := portableMemoryRecord("unsupported-image", time.Now().UTC(), memory.Content{MediaType: "image/png", Transport: memory.TransportStream, Size: &size})
	provider := &fixedExportProvider{record: record, payload: payload}
	var output bytes.Buffer
	if _, err = EncodeStateMemoryV2(ctx, state.Identity.DollID, source, provider, &output, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	if err = source.Close(); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	destinationPath := filepath.Join(root, "rejected-destination.sqlite")
	destination, err := persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	memoryPath := filepath.Join(root, "rejected-destination-memory.sqlite")
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: memoryPath, DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	first, err := RestoreStateMemoryV2(ctx, archive, destination, destinationMemory, DefaultStateMemoryBounds())
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Memory.Outcomes) != 1 || first.Memory.Outcomes[0].Disposition != memory.ImportRejected || !hasLimitation(first.Limitations, "intention", "evidence-work") {
		t.Fatalf("first rejected import report = %+v", first)
	}
	restored, err := destination.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview {
		t.Fatalf("rejected evidence activated Intention: %+v", restored.Intentions.Items[0])
	}
	if err = destinationMemory.Close(); err != nil {
		t.Fatal(err)
	}
	if err = destination.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopenedMemory, err := memorysqlite.Open(memorysqlite.Config{Path: memoryPath, DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedMemory.Close()
	second, err := RestoreStateMemoryV2(ctx, archive, reopened, reopenedMemory, DefaultStateMemoryBounds())
	if err != nil {
		t.Fatal(err)
	}
	if !second.AlreadyCompleted || !reflect.DeepEqual(second.Memory, first.Memory) || !reflect.DeepEqual(second.Compatibility.Memory, first.Compatibility.Memory) || !reflect.DeepEqual(second.Limitations, first.Limitations) {
		t.Fatalf("durable outcome mismatch:\nfirst=%+v\nsecond=%+v", first, second)
	}
}

func TestStateMemoryV2MemorySectionOwnershipAndOpaqueOptionalSections(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := persistence.NewStore(filepath.Join(root, "ownership-source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state := minimalPortableState("ownership")
	if err = store.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	provider, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "ownership-memory.sqlite"), DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	payload := []byte("owned stream")
	size := int64(len(payload))
	record := portableMemoryRecord("owned", time.Now().UTC(), memory.Content{MediaType: "text/plain", Transport: memory.TransportStream, Size: &size})
	rememberRecord(t, provider, record, payload)
	var output bytes.Buffer
	if _, err = EncodeStateMemoryV2(ctx, state.Identity.DollID, store, provider, &output, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	original, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}

	t.Run("unknown optional section remains opaque", func(t *testing.T) {
		index := cloneIndex(t, original.Index)
		payloads := clonePayloads(original.Payloads)
		opaquePath := "memories/opaque.jsonl"
		payloads[opaquePath] = []byte("this is deliberately not MemoryRecord JSON")
		index.Sections = append(index.Sections, SectionIndex{ID: "future-memory", Kind: SectionKind("future-memory"), SchemaVersion: 1, Empty: false, Entries: []ArchiveEntry{newArchiveEntry(opaquePath, payloads[opaquePath])}})
		index.Coverage.RepresentedSections = append(index.Coverage.RepresentedSections, "future-memory")
		archive := rewriteArchive(t, index, payloads)
		destination, openErr := persistence.NewStore(filepath.Join(root, "opaque-destination.sqlite"))
		if openErr != nil {
			t.Fatal(openErr)
		}
		defer destination.Close()
		if _, restoreErr := RestoreStateMemoryV2(ctx, archive, destination, &emptyMemoryProvider{}, DefaultStateMemoryBounds()); restoreErr != nil {
			t.Fatalf("opaque optional payload was interpreted: %v", restoreErr)
		}
	})

	t.Run("stream payload must be owned by Memory section", func(t *testing.T) {
		index := cloneIndex(t, original.Index)
		payloads := clonePayloads(original.Payloads)
		memorySection := sectionByKind(index, SectionMemories)
		streamPath := memoryPayloadPath(record)
		var retained []ArchiveEntry
		for _, entry := range memorySection.Entries {
			if entry.Path != streamPath {
				retained = append(retained, entry)
			}
		}
		memorySection.Entries = retained
		index.Sections = append(index.Sections, SectionIndex{ID: "future-owner", Kind: SectionKind("future-owner"), SchemaVersion: 1, Empty: false, Entries: []ArchiveEntry{newArchiveEntry(streamPath, payloads[streamPath])}})
		index.Coverage.RepresentedSections = append(index.Coverage.RepresentedSections, "future-owner")
		archive := rewriteArchive(t, index, payloads)
		destination, openErr := persistence.NewStore(filepath.Join(root, "misowned-destination.sqlite"))
		if openErr != nil {
			t.Fatal(openErr)
		}
		defer destination.Close()
		if _, restoreErr := RestoreStateMemoryV2(ctx, archive, destination, &emptyMemoryProvider{}, DefaultStateMemoryBounds()); restoreErr == nil {
			t.Fatal("Memory used a stream payload owned by an unknown section")
		}
		if _, loadErr := destination.LoadDoll(ctx, state.Identity.DollID); !errors.Is(loadErr, persistence.ErrDollNotFound) {
			t.Fatalf("invalid ownership partially created Doll: %v", loadErr)
		}
	})
}

func TestStateMemoryV2FailedMemoryImportResumesWithoutActivatingIntentions(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source, err := persistence.NewStore(filepath.Join(root, "recovery-source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	state := minimalPortableState("recoverable")
	state.Intentions.Items = []dollstate.IntentionItem{{ID: "later", Subject: "continue after restore", WakeTime: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}
	if err = source.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	sourceMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "recovery-source-memory.sqlite"), DollID: state.Identity.DollID})
	if err != nil {
		t.Fatal(err)
	}
	defer sourceMemory.Close()
	rememberRecord(t, sourceMemory, portableMemoryRecord("recoverable-memory", time.Now().UTC(), memory.Content{MediaType: "text/plain", Transport: memory.TransportInline, Data: json.RawMessage(`"recover me"`)}), nil)
	var output bytes.Buffer
	if _, err = EncodeStateMemoryV2(ctx, state.Identity.DollID, source, sourceMemory, &output, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	destination, err := persistence.NewStore(filepath.Join(root, "recovery-destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	provider := &recoveringImportProvider{emptyMemoryProvider: emptyMemoryProvider{}, failOnce: true, retained: make(map[string]memory.Record)}
	first, err := RestoreStateMemoryV2(ctx, archive, destination, provider, DefaultStateMemoryBounds())
	if err == nil || first.StateActivated {
		t.Fatalf("failed import activated state: report=%+v err=%v", first, err)
	}
	staged, err := destination.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if staged.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview {
		t.Fatalf("unfinished restore Intention is runnable: %+v", staged.Intentions.Items[0])
	}
	staged.Preferences.Values = map[string]json.RawMessage{"destination": json.RawMessage(`true`)}
	if err = destination.SaveDoll(ctx, staged); err != nil {
		t.Fatal(err)
	}
	second, err := RestoreStateMemoryV2(ctx, archive, destination, provider, DefaultStateMemoryBounds())
	if err != nil {
		t.Fatal(err)
	}
	if !second.Resumed || !second.StateActivated || len(provider.retained) != 1 {
		t.Fatalf("recovery report=%+v retained=%d", second, len(provider.retained))
	}
	active, err := destination.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if active.Intentions.Items[0].ResumeSafety != "" || string(active.Preferences.Values["destination"]) != "true" {
		t.Fatalf("retry overwrote destination state or failed activation: %+v", active)
	}
}

func TestStateMemoryV2InterruptedAfterMemoryImportRecoversIdempotently(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source, sourceMemory, archive := stateMemoryFixture(t, root, 1)
	defer source.Close()
	defer sourceMemory.Close()
	destination, err := persistence.NewStore(filepath.Join(root, "interrupted.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	checkpoint := destination.(restoreCheckpointStore)
	store := &failCompleteStore{DollStateStore: destination, checkpoint: checkpoint, failNext: true}
	provider := &recoveringImportProvider{emptyMemoryProvider: emptyMemoryProvider{}, retained: make(map[string]memory.Record)}
	if report, restoreErr := RestoreStateMemoryV2(ctx, archive, store, provider, DefaultStateMemoryBounds()); restoreErr == nil || report.StateActivated {
		t.Fatalf("interrupted completion report=%+v err=%v", report, restoreErr)
	}
	if report, restoreErr := RestoreStateMemoryV2(ctx, archive, store, provider, DefaultStateMemoryBounds()); restoreErr != nil || !report.Resumed || !report.StateActivated {
		t.Fatalf("resumed completion report=%+v err=%v", report, restoreErr)
	}
	if len(provider.retained) != 1 || provider.importCalls != 2 {
		t.Fatalf("idempotent provider state=%d calls=%d", len(provider.retained), provider.importCalls)
	}
}

func TestStateMemoryV2FreshDestinationConflictDoesNotOverwrite(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source, sourceMemory, archive := stateMemoryFixture(t, root, 0)
	defer source.Close()
	defer sourceMemory.Close()
	destinationPath := filepath.Join(root, "conflict.sqlite")
	firstStore, err := persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	defer firstStore.Close()
	if _, err = RestoreStateMemoryV2(ctx, archive, firstStore, &emptyMemoryProvider{}, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	// Rewriting the same Doll's identity payload produces a distinct restore ID.
	otherArchive := rewriteArchive(t, cloneIndex(t, archive.Index), clonePayloads(archive.Payloads))
	otherArchive.Payloads["soul.md"] = []byte("different source state")
	section := sectionByKind(otherArchive.Index, SectionSoul)
	for index := range section.Entries {
		if section.Entries[index].Path == "soul.md" {
			section.Entries[index] = newArchiveEntry("soul.md", otherArchive.Payloads["soul.md"])
		}
	}
	otherArchive = rewriteArchive(t, otherArchive.Index, otherArchive.Payloads)
	secondStore, err := persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	defer secondStore.Close()
	if _, err = RestoreStateMemoryV2(ctx, otherArchive, secondStore, &emptyMemoryProvider{}, DefaultStateMemoryBounds()); !errors.Is(err, persistence.ErrRestoreConflict) {
		t.Fatalf("conflicting restore error = %v", err)
	}
	retained, err := secondStore.LoadDoll(ctx, "fixture-doll")
	if err != nil {
		t.Fatal(err)
	}
	if retained.Soul.Content == "different source state" {
		t.Fatal("conflicting restore overwrote committed Doll")
	}
}

func TestStateMemoryV2ConcurrentFreshCreationHasOneWinner(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "concurrent-create.sqlite")
	first, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := persistence.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	states := []*dollstate.DollState{minimalPortableState("one-winner"), minimalPortableState("one-winner")}
	states[0].Soul.Content = "first"
	states[1].Soul.Content = "second"
	stores := []restoreCheckpointStore{first.(restoreCheckpointStore), second.(restoreCheckpointStore)}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wait sync.WaitGroup
	for index := range stores {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			_, beginErr := stores[index].BeginDollCardRestore(ctx, states[index], fmt.Sprintf("restore-%d", index))
			results <- beginErr
		}(index)
	}
	close(start)
	wait.Wait()
	close(results)
	var successes, conflicts int
	for result := range results {
		switch {
		case result == nil:
			successes++
		case errors.Is(result, persistence.ErrRestoreConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent create result: %v", result)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
}

func TestStateMemoryV2CompletionDoesNotOverwriteChangedIntentions(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "completion-cas.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	checkpoint := store.(restoreCheckpointStore)
	final := dollstate.Intentions{Items: []dollstate.IntentionItem{{ID: "work", Subject: "original", WakeTime: time.Now().UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}}
	staged := final
	staged.Items = append([]dollstate.IntentionItem(nil), final.Items...)
	staged.Items[0].ResumeSafety = dollstate.IntentionResumeRequiresReview
	staged.Items[0].ResumeReason = "DollCard Memory restore has not completed"
	state := minimalPortableState("completion-cas")
	state.Intentions = staged
	if status, beginErr := checkpoint.BeginDollCardRestore(ctx, state, "restore-cas"); beginErr != nil || status != "created" {
		t.Fatalf("begin status=%q err=%v", status, beginErr)
	}
	changed, err := store.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	changed.Intentions.Items[0].Subject = "destination changed this commitment"
	if err = store.SaveDoll(ctx, changed); err != nil {
		t.Fatal(err)
	}
	if err = checkpoint.CompleteDollCardRestore(ctx, state.Identity.DollID, "restore-cas", staged, final, []byte(`{"completed":true}`)); !errors.Is(err, persistence.ErrRestoreConflict) {
		t.Fatalf("completion overwrite error = %v", err)
	}
	retained, err := store.LoadDoll(ctx, state.Identity.DollID)
	if err != nil {
		t.Fatal(err)
	}
	if retained.Intentions.Items[0].Subject != changed.Intentions.Items[0].Subject || retained.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview {
		t.Fatalf("completion overwrote changed staged state: %+v", retained.Intentions.Items[0])
	}
}

func stateMemoryFixture(t *testing.T, root string, records int) (persistence.Store, *memorysqlite.Provider, *Archive) {
	t.Helper()
	ctx := context.Background()
	store, err := persistence.NewStore(filepath.Join(root, "fixture-core-"+time.Now().Format("150405.000000000")+".sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	state := &dollstate.DollState{Version: 1, Identity: dollstate.Identity{DollID: "fixture-doll", CanonicalName: "Fixture"}, Soul: dollstate.Soul{Revision: 1, Content: "fixture soul"}}
	if err = store.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	provider, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "fixture-memory-"+time.Now().Format("150405.000000000")+".sqlite"), DollID: "fixture-doll"})
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < records; index++ {
		record := portableMemoryRecord("fixture-memory-"+string(rune('a'+index)), time.Date(2040, 1, 1, 0, index, 0, 0, time.UTC), memory.Content{MediaType: "text/plain", Transport: memory.TransportInline, Data: json.RawMessage(`"fixture"`)})
		rememberRecord(t, provider, record, nil)
	}
	var output bytes.Buffer
	if _, err = EncodeStateMemoryV2(ctx, "fixture-doll", store, provider, &output, DefaultStateMemoryBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	return store, provider, archive
}

func portableMemoryRecord(id string, at time.Time, content memory.Content) memory.Record {
	return memory.Record{SchemaVersion: memory.SchemaVersion, ID: id, Revision: 1, CreatedAt: at, Source: memory.Source{Type: "interaction", Ref: "turn-" + id}, Content: content, Metadata: memory.Metadata{Kind: "experience", Subject: id}}
}

func rememberRecord(t *testing.T, provider memory.Provider, record memory.Record, payload []byte) {
	t.Helper()
	request := memory.RememberRequest{Record: record}
	if payload != nil {
		request.Payload = memory.Reader(bytes.NewReader(payload))
	}
	result, err := provider.Remember(context.Background(), request)
	if err != nil || result.Outcome != memory.RememberStored {
		t.Fatalf("remember result=%+v err=%v", result, err)
	}
}

func openArchiveFile(t *testing.T, path string, bounds ImportBounds) *Archive {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchive(file, info.Size(), bounds)
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func cloneIndex(t *testing.T, source *IndexV2) *IndexV2 {
	t.Helper()
	encoded, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	var result IndexV2
	if err = json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(err)
	}
	return &result
}

func clonePayloads(source map[string][]byte) map[string][]byte {
	result := make(map[string][]byte, len(source))
	for path, data := range source {
		result[path] = append([]byte(nil), data...)
	}
	return result
}

func rewriteArchive(t *testing.T, index *IndexV2, payloads map[string][]byte) *Archive {
	t.Helper()
	var output bytes.Buffer
	if err := WriteArchiveV2(&output, *index, payloads, DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(output.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func hasLimitation(limitations []RestoreLimitation, kind, id string) bool {
	for _, limitation := range limitations {
		if limitation.Kind == kind && limitation.ID == id {
			return true
		}
	}
	return false
}

type capturingMemorySink struct{ items []archivedMemory }

func (sink *capturingMemorySink) Put(ctx context.Context, transfer memory.Transfer) error {
	item := archivedMemory{record: transfer.Record}
	if transfer.Payload != nil {
		var output bytes.Buffer
		if _, err := memory.CopyBounded(ctx, memory.Writer(&output), transfer.Payload, 1<<20); err != nil {
			return err
		}
		item.payload = output.Bytes()
	}
	sink.items = append(sink.items, item)
	return nil
}

func (sink *capturingMemorySink) payload(id string) []byte {
	for _, item := range sink.items {
		if item.record.ID == id {
			return item.payload
		}
	}
	return nil
}

type countingImportProvider struct {
	memory.Provider
	importCalls int
}

func (provider *countingImportProvider) Import(context.Context, memory.ImportRequest, memory.ImportSource) (memory.ImportReport, error) {
	provider.importCalls++
	return memory.ImportReport{}, nil
}

type outcomeImportProvider struct{ memory.Provider }

func (provider *outcomeImportProvider) Import(ctx context.Context, request memory.ImportRequest, source memory.ImportSource) (memory.ImportReport, error) {
	bounded, err := memory.NewBoundedImportSource(request, source)
	if err != nil {
		return memory.ImportReport{}, err
	}
	report := memory.ImportReport{Completed: true}
	for index := 0; ; index++ {
		transfer, nextErr := bounded.Next(ctx)
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return report, nextErr
		}
		outcome := memory.ImportOutcome{Source: transfer.Record.Reference()}
		if index == 0 {
			retained := transfer.Record.Reference()
			outcome.Disposition, outcome.Retained, outcome.Reason = memory.ImportTransformed, &retained, "destination normalized content"
		} else {
			outcome.Disposition, outcome.Reason = memory.ImportRejected, "destination policy rejected record"
		}
		report.Outcomes = append(report.Outcomes, outcome)
	}
	report.Records, report.Bytes = bounded.Usage()
	return report, nil
}

type transformingImportProvider struct{ memory.Provider }

func (provider *transformingImportProvider) Import(ctx context.Context, request memory.ImportRequest, source memory.ImportSource) (memory.ImportReport, error) {
	report, err := provider.Provider.Import(ctx, request, source)
	if err != nil {
		return report, err
	}
	for index := range report.Outcomes {
		if report.Outcomes[index].Disposition == memory.ImportStored || report.Outcomes[index].Disposition == memory.ImportIdempotent {
			report.Outcomes[index].Disposition = memory.ImportTransformed
			report.Outcomes[index].Reason = "destination normalized potentially consequential content"
		}
	}
	return report, nil
}

func minimalPortableState(id string) *dollstate.DollState {
	return &dollstate.DollState{
		Version:  dollstate.CurrentStateVersion,
		Identity: dollstate.Identity{DollID: id, CanonicalName: "Portable " + id},
		Soul:     dollstate.Soul{Revision: 1, Content: "foundation"},
	}
}

type plainDollStore struct{ state *dollstate.DollState }

func (store *plainDollStore) LoadDoll(context.Context, string) (*dollstate.DollState, error) {
	copy := *store.state
	copy.Intentions.Items = append([]dollstate.IntentionItem(nil), store.state.Intentions.Items...)
	return &copy, nil
}

func (store *plainDollStore) SaveDoll(context.Context, *dollstate.DollState) error { return nil }

type emptyMemoryProvider struct{}

func (*emptyMemoryProvider) Remember(context.Context, memory.RememberRequest) (memory.RememberResult, error) {
	return memory.RememberResult{}, memory.ErrUnavailable
}
func (*emptyMemoryProvider) Recall(context.Context, memory.RecallRequest) (memory.RecallResult, error) {
	return memory.RecallResult{}, memory.ErrUnavailable
}
func (*emptyMemoryProvider) Export(_ context.Context, _ memory.ExportRequest, _ memory.ExportSink) (memory.ExportReport, error) {
	return memory.ExportReport{Completed: true}, nil
}
func (*emptyMemoryProvider) Import(ctx context.Context, request memory.ImportRequest, source memory.ImportSource) (memory.ImportReport, error) {
	bounded, err := memory.NewBoundedImportSource(request, source)
	if err != nil {
		return memory.ImportReport{}, err
	}
	report := memory.ImportReport{}
	for {
		transfer, nextErr := bounded.Next(ctx)
		if errors.Is(nextErr, io.EOF) {
			report.Completed = true
			report.Records, report.Bytes = bounded.Usage()
			return report, nil
		}
		if nextErr != nil {
			return report, nextErr
		}
		if transfer.Payload != nil {
			if _, nextErr = memory.CopyBounded(ctx, memory.Writer(io.Discard), transfer.Payload, request.MaxBytes); nextErr != nil {
				return report, nextErr
			}
		}
	}
}
func (*emptyMemoryProvider) Capabilities(context.Context) (memory.Capabilities, error) {
	return memory.Capabilities{ContractVersion: memory.ContractVersion}, nil
}
func (*emptyMemoryProvider) Health(context.Context) (memory.Health, error) {
	return memory.Health{Status: memory.HealthHealthy}, nil
}

type partialStreamExportProvider struct {
	emptyMemoryProvider
	record  memory.Record
	payload []byte
}

type fixedExportProvider struct {
	emptyMemoryProvider
	record  memory.Record
	payload []byte
}

func (provider *fixedExportProvider) Export(ctx context.Context, _ memory.ExportRequest, sink memory.ExportSink) (memory.ExportReport, error) {
	if err := sink.Put(ctx, memory.Transfer{Record: provider.record, Payload: memory.Reader(bytes.NewReader(provider.payload))}); err != nil {
		return memory.ExportReport{}, err
	}
	envelope, err := memory.EncodeRecord(provider.record)
	if err != nil {
		return memory.ExportReport{}, err
	}
	return memory.ExportReport{Completed: true, Records: 1, Bytes: uint64(len(envelope) + len(provider.payload))}, nil
}

func (provider *partialStreamExportProvider) Export(ctx context.Context, request memory.ExportRequest, sink memory.ExportSink) (memory.ExportReport, error) {
	err := sink.Put(ctx, memory.Transfer{Record: provider.record, Payload: memory.Reader(bytes.NewReader(provider.payload))})
	return memory.ExportReport{Completed: false, Records: 1, Bytes: request.MaxBytes, Failures: []memory.TransferFailure{{Reference: provider.record.Reference(), Reason: memory.ErrTransferLimit.Error()}}}, err
}

type recoveringImportProvider struct {
	emptyMemoryProvider
	failOnce    bool
	importCalls int
	retained    map[string]memory.Record
}

func (provider *recoveringImportProvider) Import(ctx context.Context, request memory.ImportRequest, source memory.ImportSource) (memory.ImportReport, error) {
	provider.importCalls++
	bounded, err := memory.NewBoundedImportSource(request, source)
	if err != nil {
		return memory.ImportReport{}, err
	}
	report := memory.ImportReport{}
	for {
		transfer, nextErr := bounded.Next(ctx)
		if errors.Is(nextErr, io.EOF) {
			report.Completed = true
			report.Records, report.Bytes = bounded.Usage()
			return report, nil
		}
		if nextErr != nil {
			return report, nextErr
		}
		if transfer.Payload != nil {
			if _, nextErr = memory.CopyBounded(ctx, memory.Writer(io.Discard), transfer.Payload, request.MaxBytes); nextErr != nil {
				return report, nextErr
			}
		}
		provider.retained[transfer.Record.ID] = transfer.Record
		reference := transfer.Record.Reference()
		report.Outcomes = append(report.Outcomes, memory.ImportOutcome{Source: reference, Retained: &reference, Disposition: memory.ImportStored})
		if provider.failOnce {
			provider.failOnce = false
			report.Records, report.Bytes = bounded.Usage()
			return report, errors.New("injected external Memory import interruption")
		}
	}
}

type failCompleteStore struct {
	DollStateStore
	checkpoint restoreCheckpointStore
	failNext   bool
}

func (store *failCompleteStore) BeginDollCardRestore(ctx context.Context, state *dollstate.DollState, restoreID string) (string, error) {
	return store.checkpoint.BeginDollCardRestore(ctx, state, restoreID)
}

func (store *failCompleteStore) CompleteDollCardRestore(ctx context.Context, dollID, restoreID string, staged, final dollstate.Intentions, report []byte) error {
	if store.failNext {
		store.failNext = false
		return errors.New("injected completion interruption")
	}
	return store.checkpoint.CompleteDollCardRestore(ctx, dollID, restoreID, staged, final, report)
}

func (store *failCompleteStore) LoadDollCardRestoreReport(ctx context.Context, dollID, restoreID string) ([]byte, error) {
	return store.checkpoint.LoadDollCardRestoreReport(ctx, dollID, restoreID)
}
