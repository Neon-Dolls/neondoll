package dollcard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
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
	exportReport, err := EncodeStateMemoryV2(ctx, state.Identity.DollID, sourceStore, sourceMemory, cardFile, DefaultStateMemoryBounds())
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
	restoreReport, err := RestoreStateMemoryV2(ctx, archive, destinationStore, destinationMemory, DefaultStateMemoryBounds())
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
	var sourceReport memory.ExportReport
	if err := json.Unmarshal(section.UnknownFields[memoryExportField], &sourceReport); err != nil {
		t.Fatal(err)
	}
	sourceReport.Completed = false
	sourceReport.Failures = []memory.TransferFailure{{Reason: "source limit reached"}}
	section.UnknownFields[memoryExportField], _ = json.Marshal(sourceReport)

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
