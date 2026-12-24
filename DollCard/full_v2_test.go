package dollcard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	memorysqlite "github.com/Neon-Dolls/neondoll/Core/Memory/SQLite"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	local "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/DollState"
)

func TestFullV2RealArchiveRoundTripAndRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dollID := "full-portable-doll"
	source, err := persistence.NewStore(filepath.Join(root, "source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	state := minimalPortableState(dollID)
	state.Preferences.Values = map[string]json.RawMessage{"voice": json.RawMessage(`"warm"`)}
	state.ExtensionData = map[string]any{"example.extension": map[string]any{"version": float64(1), "value": "portable"}}
	state.Intentions.Items = []dollstate.IntentionItem{{ID: "future", Subject: "continue after migration", WakeTime: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}
	if err = source.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	credentialKey := bytes.Repeat([]byte{7}, 32)
	peerService, err := peer.NewService(source.(peer.Store), dollID, peer.WithCredentialKey(credentialKey))
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := peerService.ObserveGateway(ctx, "gateway-source", "telegram", "primary-account", nowForFullTest())
	if err != nil {
		t.Fatal(err)
	}
	bootstrap, err := peerService.BootstrapPrimary(ctx, peer.BootstrapPrimaryRequest{EvidenceID: evidence.EvidenceID, DisplayName: "Primary", Passphrase: "portable primary credential", Provenance: "m10.4-test"})
	if err != nil {
		t.Fatal(err)
	}
	opaquePayload := []byte{0xde, 0xad, 0xbe, 0xef}
	opaqueIndex, _ := json.Marshal(SectionIndex{ID: "future.notes", Kind: SectionKind("future_notes"), SchemaVersion: 7, Required: false, Entries: []ArchiveEntry{newArchiveEntry("future/notes.bin", opaquePayload)}, UnknownFields: UnknownFields{"vendor": json.RawMessage(`"example"`)}})
	if err = source.(interface {
		SaveDollCardOpaqueSections(context.Context, string, []persistence.DollCardOpaqueSection) error
	}).SaveDollCardOpaqueSections(ctx, dollID, []persistence.DollCardOpaqueSection{{SectionID: "future.notes", IndexJSON: opaqueIndex, Payloads: map[string][]byte{"future/notes.bin": opaquePayload}}}); err != nil {
		t.Fatal(err)
	}
	sourceMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "source-memory.sqlite"), DollID: dollID})
	if err != nil {
		t.Fatal(err)
	}
	record := portableMemoryRecord("portable-memory", time.Now().UTC(), memory.Content{MediaType: "text/plain", Transport: memory.TransportInline, Data: json.RawMessage(`"remembered across installations"`)})
	rememberRecord(t, sourceMemory, record, nil)
	sourceSkillsRoot := filepath.Join(root, "source-skills")
	writeSkillDirectory(t, sourceSkillsRoot, "portable-skill", map[string][]byte{"SKILL.md": skillDocumentV2("portable-skill", 1, true, "", "Use portable knowledge."), "assets/data.bin": {0, 1, 0xff}})
	sourceCatalog, err := local.Open(skillConfiguration(sourceSkillsRoot), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cardPath := filepath.Join(root, "migration.dollcard")
	report, err := ExportFullV2File(ctx, cardPath, dollID, source.(FullV2Store), sourceMemory, sourceCatalog, DefaultFullV2Bounds())
	if err != nil {
		t.Fatal(err)
	}
	if !report.Complete {
		t.Fatalf("export incomplete: %+v", report)
	}
	if len(report.Peers.RequiresDestinationSetup) != 1 {
		t.Fatalf("credential setup report=%+v", report.Peers)
	}
	archive := openArchiveFile(t, cardPath, DefaultImportBounds())
	if archive.Index.Coverage == nil || archive.Index.Coverage.Mode != CoverageFull || !archive.Parsed.Report.FullRestoreEligible {
		t.Fatalf("coverage=%+v compatibility=%+v", archive.Index.Coverage, archive.Parsed.Report)
	}
	if got := archive.Payloads["future/notes.bin"]; !bytes.Equal(got, opaquePayload) {
		t.Fatalf("opaque payload=%x", got)
	}

	destinationPath := filepath.Join(root, "destination.sqlite")
	destination, err := persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "destination-memory.sqlite"), DollID: dollID})
	if err != nil {
		t.Fatal(err)
	}
	destinationSkillsRoot := filepath.Join(root, "destination-skills")
	if err = os.MkdirAll(destinationSkillsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	destinationCatalog, err := local.Open(skillConfiguration(destinationSkillsRoot), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	restored, err := RestoreFullV2File(ctx, cardPath, destination.(FullV2Store), destinationMemory, destinationCatalog, DefaultFullV2Bounds())
	if err != nil {
		t.Fatal(err)
	}
	if !restored.Complete || destinationCatalog.Count() != 1 {
		t.Fatalf("restore=%+v skills=%d", restored, destinationCatalog.Count())
	}
	primaryState, err := destination.(interface {
		LoadPrimaryState(context.Context, string) (peer.PrimaryState, error)
	}).LoadPrimaryState(ctx, dollID)
	if err != nil || primaryState.PeerID != bootstrap.PeerID {
		t.Fatalf("primary=%+v err=%v", primaryState, err)
	}
	got, err := destination.LoadDoll(ctx, dollID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Identity != state.Identity || got.ExtensionData["example.extension"] == nil || len(got.Intentions.Items) != 1 || got.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview {
		t.Fatalf("restored state=%+v", got)
	}
	if err = destination.Close(); err != nil {
		t.Fatal(err)
	}
	destination, err = persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	got, err = destination.LoadDoll(ctx, dollID)
	if err != nil || got.Identity.DollID != dollID {
		t.Fatalf("restart state=%+v err=%v", got, err)
	}
	opaque, err := destination.(interface {
		LoadDollCardOpaqueSections(context.Context, string) ([]persistence.DollCardOpaqueSection, error)
	}).LoadDollCardOpaqueSections(ctx, dollID)
	if err != nil || len(opaque) != 1 || !bytes.Equal(opaque[0].Payloads["future/notes.bin"], opaquePayload) {
		t.Fatalf("opaque=%+v err=%v", opaque, err)
	}
	var secondGeneration bytes.Buffer
	if _, err = EncodeFullV2(ctx, dollID, destination.(FullV2Store), destinationMemory, destinationCatalog, &secondGeneration, DefaultFullV2Bounds()); err != nil {
		t.Fatal(err)
	}
	secondArchive, err := ReadArchiveBytes(secondGeneration.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	if got := secondArchive.Payloads["future/notes.bin"]; !bytes.Equal(got, opaquePayload) {
		t.Fatalf("second-generation opaque payload=%x", got)
	}
	// An identical retry is recoverable and must not create another Skill.
	restored, err = RestoreFullV2(ctx, archive, destination.(FullV2Store), destinationMemory, destinationCatalog, DefaultFullV2Bounds())
	if err != nil || !restored.Complete || destinationCatalog.Count() != 1 {
		t.Fatalf("repeat restore=%+v err=%v", restored, err)
	}
}

func nowForFullTest() time.Time { return time.Now().UTC().Truncate(time.Second) }

func TestFullV2RejectsPartialBeforeDestinationMutation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	catalog, err := local.Open(skillConfiguration(filepath.Join(root, "skills")), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var partial bytes.Buffer
	if _, err = EncodeSkillsV2(ctx, "partial-doll", catalog, &partial, DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(partial.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	store, err := persistence.NewStore(filepath.Join(root, "destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	provider, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "memory.sqlite"), DollID: "partial-doll"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = RestoreFullV2(ctx, archive, store.(FullV2Store), provider, catalog, DefaultFullV2Bounds()); !errors.Is(err, ErrIncompleteMigration) {
		t.Fatalf("err=%v", err)
	}
	if _, err = store.LoadDoll(ctx, "partial-doll"); !errors.Is(err, persistence.ErrDollNotFound) {
		t.Fatalf("partial restore published state: %v", err)
	}
}
