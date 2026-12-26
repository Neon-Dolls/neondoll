package dollcard

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	recovery, err := peerService.CreateDollCardRecovery(ctx, "portable primary credential", "independently held recovery proof")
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
	report, err := ExportFullV2FileWithRecovery(ctx, cardPath, dollID, source.(FullV2Store), sourceMemory, sourceCatalog, recovery, DefaultFullV2Bounds())
	if err != nil {
		t.Fatal(err)
	}
	if !report.Complete {
		t.Fatalf("export incomplete: %+v", report)
	}
	artifact, err := MigrationRecoveryArtifactForFile(cardPath, recovery, "independently held recovery proof", DefaultFullV2Bounds())
	if err != nil {
		t.Fatal(err)
	}
	cardBytes, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cardBytes, []byte("independently held recovery proof")) {
		t.Fatal("recovery proof was serialized into DollCard")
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
	// A syntactically valid card with its recovery metadata removed cannot be
	// reclassified as a new Doll or authenticated by the original artifact.
	strippedIndex := *archive.Index
	strippedIndex.Sections = append([]SectionIndex(nil), archive.Index.Sections...)
	strippedPayloads := make(map[string][]byte, len(archive.Payloads))
	for path, value := range archive.Payloads {
		strippedPayloads[path] = append([]byte(nil), value...)
	}
	for i := range strippedIndex.Sections {
		if strippedIndex.Sections[i].Kind == SectionExtensions {
			strippedIndex.Sections[i].Empty = true
			for _, entry := range strippedIndex.Sections[i].Entries {
				delete(strippedPayloads, entry.Path)
			}
			strippedIndex.Sections[i].Entries = nil
		}
	}
	strippedPath := filepath.Join(root, "stripped-recovery.dollcard")
	strippedFile, createErr := os.Create(strippedPath)
	if createErr != nil {
		t.Fatal(createErr)
	}
	if createErr = WriteArchiveV2(strippedFile, strippedIndex, strippedPayloads, DefaultImportBounds()); createErr != nil {
		_ = strippedFile.Close()
		t.Fatal(createErr)
	}
	if createErr = strippedFile.Close(); createErr != nil {
		t.Fatal(createErr)
	}
	if _, err = RestoreAuthenticatedMigrationV2File(ctx, strippedPath, destination.(FullV2Store), destinationMemory, destinationCatalog, DefaultFullV2Bounds(), artifact, "independently held recovery proof"); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("stripped recovery metadata=%v", err)
	}
	tamperedArtifact := artifact
	tamperedArtifact.ArchiveID = strings.Repeat("0", len(tamperedArtifact.ArchiveID))
	if _, err = RestoreAuthenticatedMigrationV2File(ctx, cardPath, destination.(FullV2Store), destinationMemory, destinationCatalog, DefaultFullV2Bounds(), tamperedArtifact, "independently held recovery proof"); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("tampered archive binding=%v", err)
	}
	if _, loadErr := destination.(interface {
		LoadFullDollCardMigration(context.Context, string) (persistence.DollCardMigration, error)
	}).LoadFullDollCardMigration(ctx, dollID); !errors.Is(loadErr, sql.ErrNoRows) {
		t.Fatalf("failed authentication mutated migration state: %v", loadErr)
	}
	restored, err := RestoreAuthenticatedMigrationV2File(ctx, cardPath, destination.(FullV2Store), destinationMemory, destinationCatalog, DefaultFullV2Bounds(), artifact, "independently held recovery proof")
	if err != nil {
		t.Fatal(err)
	}
	if !restored.Complete || destinationCatalog.Count() != 1 {
		t.Fatalf("restore=%+v skills=%d", restored, destinationCatalog.Count())
	}
	if restored.Operational.Ready || restored.Operational.Status != persistence.MigrationAwaitingRecovery {
		t.Fatalf("operational=%+v", restored.Operational)
	}
	if err = destination.(interface {
		RequireDollOperational(context.Context, string) error
	}).RequireDollOperational(ctx, dollID); err == nil {
		t.Fatal("awaiting-recovery Doll was operational")
	}
	destinationPeer, err := peer.NewService(destination.(peer.Store), dollID, peer.WithCredentialKey(bytes.Repeat([]byte{9}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	destinationEvidence, err := destinationPeer.ObserveGateway(ctx, "gateway-destination", "matrix", "primary-on-destination", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = destinationPeer.RecoverDollCardPrimary(ctx, artifact, "wrong independently held proof", destinationEvidence.EvidenceID, peer.CredentialPassphrase, "new destination credential"); !errors.Is(err, peer.ErrInvalidCredential) {
		t.Fatalf("wrong recovery proof=%v", err)
	}
	tampered := artifact
	tampered.ArchiveID = strings.Repeat("0", len(tampered.ArchiveID))
	if _, err = destinationPeer.RecoverDollCardPrimary(ctx, tampered, "independently held recovery proof", destinationEvidence.EvidenceID, peer.CredentialPassphrase, "new destination credential"); !errors.Is(err, peer.ErrInvalidCredential) {
		t.Fatalf("tampered artifact=%v", err)
	}
	if _, err = destinationPeer.RecoverDollCardPrimary(ctx, artifact, "independently held recovery proof", destinationEvidence.EvidenceID, peer.CredentialPassphrase, "new destination credential"); err != nil {
		t.Fatal(err)
	}
	migration, err := destination.(interface {
		LoadFullDollCardMigration(context.Context, string) (persistence.DollCardMigration, error)
	}).LoadFullDollCardMigration(ctx, dollID)
	if err != nil || migration.Status != persistence.MigrationActive {
		t.Fatalf("migration=%+v err=%v", migration, err)
	}
	if err = destination.(interface {
		RequireDollOperational(context.Context, string) error
	}).RequireDollOperational(ctx, dollID); err != nil {
		t.Fatalf("recovered Doll not operational: %v", err)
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

func TestFullV2RejectsExistingDestinationWithoutPublishingMigrationGate(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dollID := "conflict-doll"
	sourceRaw, err := persistence.NewStore(filepath.Join(root, "source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sourceRaw.Close()
	if err = sourceRaw.SaveDoll(ctx, minimalPortableState(dollID)); err != nil {
		t.Fatal(err)
	}
	sourceMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "source-memory.sqlite"), DollID: dollID})
	if err != nil {
		t.Fatal(err)
	}
	defer sourceMemory.Close()
	skillsRoot := filepath.Join(root, "source-skills")
	if err = os.MkdirAll(skillsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceSkills, err := local.Open(skillConfiguration(skillsRoot), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(root, "conflict.dollcard")
	if _, err = ExportFullV2File(ctx, card, dollID, sourceRaw.(FullV2Store), sourceMemory, sourceSkills, DefaultFullV2Bounds()); err != nil {
		t.Fatal(err)
	}

	destinationRaw, err := persistence.NewStore(filepath.Join(root, "destination.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer destinationRaw.Close()
	existing := minimalPortableState("existing-doll")
	if err = destinationRaw.SaveDoll(ctx, existing); err != nil {
		t.Fatal(err)
	}
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "destination-memory.sqlite"), DollID: dollID})
	if err != nil {
		t.Fatal(err)
	}
	defer destinationMemory.Close()
	if err = os.MkdirAll(filepath.Join(root, "destination-skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	destinationSkills, err := local.Open(skillConfiguration(filepath.Join(root, "destination-skills")), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = RestoreFullV2File(ctx, card, destinationRaw.(FullV2Store), destinationMemory, destinationSkills, DefaultFullV2Bounds()); !errors.Is(err, persistence.ErrRestoreConflict) {
		t.Fatalf("restore error=%v", err)
	}
	if _, err = destinationRaw.(FullV2Store).LoadFullDollCardMigration(ctx, dollID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rejected restore published migration gate: %v", err)
	}
	if err = destinationRaw.(interface {
		RequireDollOperational(context.Context, string) error
	}).RequireDollOperational(ctx, "existing-doll"); err != nil {
		t.Fatalf("existing Doll blocked: %v", err)
	}
}

func TestFullV2RejectsMemoryProviderDollMismatchBeforeMutation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dollID := "provider-source"
	sourceRaw, _ := persistence.NewStore(filepath.Join(root, "source.sqlite"))
	defer sourceRaw.Close()
	if err := sourceRaw.SaveDoll(ctx, minimalPortableState(dollID)); err != nil {
		t.Fatal(err)
	}
	sourceMemory, _ := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "source-memory.sqlite"), DollID: dollID})
	defer sourceMemory.Close()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	skills, err := local.Open(skillConfiguration(filepath.Join(root, "skills")), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var card bytes.Buffer
	if _, err := EncodeFullV2(ctx, dollID, sourceRaw.(FullV2Store), sourceMemory, skills, &card, DefaultFullV2Bounds()); err != nil {
		t.Fatal(err)
	}
	archive, _ := ReadArchiveBytes(card.Bytes(), DefaultImportBounds())
	destinationRaw, _ := persistence.NewStore(filepath.Join(root, "destination.sqlite"))
	defer destinationRaw.Close()
	wrongMemory, _ := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "wrong-memory.sqlite"), DollID: "different-doll"})
	defer wrongMemory.Close()
	if _, err := RestoreFullV2(ctx, archive, destinationRaw.(FullV2Store), wrongMemory, skills, DefaultFullV2Bounds()); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("mismatch error=%v", err)
	}
	if _, err := destinationRaw.(FullV2Store).LoadFullDollCardMigration(ctx, dollID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("provider mismatch mutated lifecycle: %v", err)
	}
}

type interruptedFullStore struct {
	FullV2Store
	failStage string
	failed    bool
}

func (s *interruptedFullStore) BeginDollCardRestore(ctx context.Context, state *dollstate.DollState, id string) (string, error) {
	return s.FullV2Store.(restoreCheckpointStore).BeginDollCardRestore(ctx, state, id)
}
func (s *interruptedFullStore) CompleteDollCardRestore(ctx context.Context, dollID, id string, staged, final dollstate.Intentions, report []byte) error {
	return s.FullV2Store.(restoreCheckpointStore).CompleteDollCardRestore(ctx, dollID, id, staged, final, report)
}
func (s *interruptedFullStore) LoadDollCardRestoreReport(ctx context.Context, dollID, id string) ([]byte, error) {
	return s.FullV2Store.(restoreCheckpointStore).LoadDollCardRestoreReport(ctx, dollID, id)
}

func (s *interruptedFullStore) CommitFullDollCardMigrationStage(ctx context.Context, dollID, restoreID, stage string) error {
	if stage == s.failStage && !s.failed {
		s.failed = true
		return errors.New("injected migration interruption")
	}
	return s.FullV2Store.CommitFullDollCardMigrationStage(ctx, dollID, restoreID, stage)
}

func TestFullV2InterruptedStagesRemainBlockedAndResumeAfterRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dollID := "interrupted-full-doll"
	sourceRaw, err := persistence.NewStore(filepath.Join(root, "source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sourceRaw.Close()
	source := sourceRaw.(FullV2Store)
	state := minimalPortableState(dollID)
	if err = source.SaveDoll(ctx, state); err != nil {
		t.Fatal(err)
	}
	sourceMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "source-memory.sqlite"), DollID: dollID})
	if err != nil {
		t.Fatal(err)
	}
	defer sourceMemory.Close()
	sourceSkills := filepath.Join(root, "source-skills")
	writeSkillDirectory(t, sourceSkills, "resume-skill", map[string][]byte{"SKILL.md": skillDocumentV2("resume-skill", 1, true, "", "Resume safely.")})
	sourceCatalog, err := local.Open(skillConfiguration(sourceSkills), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(root, "interrupted.dollcard")
	if _, err = ExportFullV2File(ctx, card, dollID, source, sourceMemory, sourceCatalog, DefaultFullV2Bounds()); err != nil {
		t.Fatal(err)
	}
	destinationPath := filepath.Join(root, "destination.sqlite")
	destinationRaw, err := persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	destination := destinationRaw.(FullV2Store)
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "destination-memory.sqlite"), DollID: dollID})
	if err != nil {
		t.Fatal(err)
	}
	defer destinationMemory.Close()
	destinationSkills := filepath.Join(root, "destination-skills")
	if err = os.MkdirAll(destinationSkills, 0o700); err != nil {
		t.Fatal(err)
	}
	destinationCatalog, err := local.Open(skillConfiguration(destinationSkills), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	failing := &interruptedFullStore{FullV2Store: destination, failStage: "skills"}
	if _, err = RestoreFullV2File(ctx, card, failing, destinationMemory, destinationCatalog, DefaultFullV2Bounds()); err == nil {
		t.Fatal("expected interruption")
	}
	interruptionErr := err
	migration, err := destination.LoadFullDollCardMigration(ctx, dollID)
	if err != nil {
		t.Fatal(err)
	}
	if migration.Status != persistence.MigrationRestoring || !migration.Stages["state_memory"] || !migration.Stages["peers_authority"] || migration.Stages["skills"] {
		t.Fatalf("migration=%+v restore_err=%v", migration, interruptionErr)
	}
	if err = destination.(interface {
		RequireDollOperational(context.Context, string) error
	}).RequireDollOperational(ctx, dollID); err == nil {
		t.Fatal("interrupted migration became operational")
	}
	if err = destinationRaw.Close(); err != nil {
		t.Fatal(err)
	}
	destinationRaw, err = persistence.NewStore(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	defer destinationRaw.Close()
	destination = destinationRaw.(FullV2Store)
	if err = destination.(interface {
		RequireDollOperational(context.Context, string) error
	}).RequireDollOperational(ctx, dollID); err == nil {
		t.Fatal("restart made interrupted migration operational")
	}
	report, err := RestoreFullV2File(ctx, card, destination, destinationMemory, destinationCatalog, DefaultFullV2Bounds())
	if err != nil {
		t.Fatal(err)
	}
	if !report.Complete || !report.Operational.Ready {
		t.Fatalf("report=%+v", report)
	}
	if err = destination.(interface {
		RequireDollOperational(context.Context, string) error
	}).RequireDollOperational(ctx, dollID); err != nil {
		t.Fatal(err)
	}
}
