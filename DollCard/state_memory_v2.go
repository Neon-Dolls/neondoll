package dollcard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"sort"
	"strconv"
	"strings"
	"time"

	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	permissionrequest "github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	selfstate "github.com/Neon-Dolls/neondoll/Core/Self"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	"github.com/Neon-Dolls/neondoll/DollState"
)

const memoryExportField = "memory_export"

type memoryArchiveMetadata struct {
	SourceExport    memory.ExportReport `json:"source_export"`
	ArchivedRecords uint64              `json:"archived_records"`
	ArchivedBytes   uint64              `json:"archived_bytes"`
}

var stateMemorySections = []SectionKind{
	SectionIdentity, SectionSoul, SectionSelf, SectionAvatar, SectionPreferences,
	SectionMemories, SectionDrives, SectionGoals, SectionIntentions,
}

type StateMemoryBounds struct {
	Archive          ImportBounds
	MemoryRecords    uint64
	MemoryBytes      uint64
	SelfTokens       int
	AvatarAssets     uint64
	AvatarAssetBytes uint64
}

func DefaultStateMemoryBounds() StateMemoryBounds {
	return StateMemoryBounds{
		Archive: DefaultImportBounds(), MemoryRecords: 4096, MemoryBytes: 32 << 20,
		SelfTokens: selfstate.DefaultMaxTokens, AvatarAssets: 64, AvatarAssetBytes: 16 << 20,
	}
}

func (bounds StateMemoryBounds) validate() error {
	if bounds.Archive.MaxSections == 0 || bounds.Archive.MaxEntries == 0 || bounds.Archive.MaxDeclaredBytes == 0 ||
		bounds.MemoryRecords == 0 || bounds.MemoryBytes == 0 || bounds.SelfTokens <= 0 || bounds.AvatarAssets == 0 || bounds.AvatarAssetBytes == 0 {
		return ErrInvalidArchive
	}
	return nil
}

type DollStateStore interface {
	LoadDoll(context.Context, string) (*dollstate.DollState, error)
	SaveDoll(context.Context, *dollstate.DollState) error
}

type restoreCheckpointStore interface {
	DollStateStore
	BeginDollCardRestore(context.Context, *dollstate.DollState, string) (string, error)
	CompleteDollCardRestore(context.Context, string, string, dollstate.Intentions, dollstate.Intentions, []byte) error
	LoadDollCardRestoreReport(context.Context, string, string) ([]byte, error)
}

type permissionIntentionInspector interface {
	HasUnresolvedPermissionForIntention(context.Context, string, permissionrequest.ID) (bool, error)
}

type StateMemoryExportReport struct {
	Memory           memory.ExportReport `json:"memory"`
	Unrepresented    []SectionKind       `json:"unrepresented,omitempty"`
	UnsafeIntentions []string            `json:"unsafe_intentions,omitempty"`
}

type RestoreLimitation struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason"`
}

type StateMemoryRestoreReport struct {
	Compatibility    ImportCompatibilityReport `json:"compatibility"`
	SourceMemory     memory.ExportReport       `json:"source_memory"`
	Memory           memory.ImportReport       `json:"memory"`
	Limitations      []RestoreLimitation       `json:"limitations,omitempty"`
	Resumed          bool                      `json:"resumed,omitempty"`
	AlreadyCompleted bool                      `json:"already_completed,omitempty"`
	StateActivated   bool                      `json:"state_activated"`
}

type completedMemoryRestore struct {
	Memory              memory.ImportReport    `json:"memory"`
	CompatibilityMemory []memory.ImportOutcome `json:"compatibility_memory,omitempty"`
	Limitations         []RestoreLimitation    `json:"limitations,omitempty"`
}

type identityState struct {
	StateVersion int                `json:"state_version"`
	Identity     dollstate.Identity `json:"identity"`
}

type soulMetadata struct {
	Revision int `json:"revision"`
}

type selfMetadata struct {
	RevisionID  string    `json:"revision_id"`
	Revision    uint64    `json:"revision"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	DisplayName string    `json:"display_name,omitempty"`
	Pronouns    string    `json:"pronouns,omitempty"`
	Tagline     string    `json:"tagline,omitempty"`
}

type avatarManifest struct {
	Assets []avatarManifestAsset `json:"assets"`
}

type avatarManifestAsset struct {
	Path      string `json:"path"`
	MediaType string `json:"media_type"`
}

// EncodeStateMemoryV2 writes the explicit M10.2 partial card from durable
// Core-owned Doll state and the configured retained Memory Provider.
func EncodeStateMemoryV2(ctx context.Context, dollID string, store DollStateStore, provider memory.Provider, dst io.Writer, bounds StateMemoryBounds) (StateMemoryExportReport, error) {
	var report StateMemoryExportReport
	if err := bounds.validate(); err != nil || strings.TrimSpace(dollID) == "" || store == nil || provider == nil || dst == nil {
		return report, ErrInvalidArchive
	}
	state, err := store.LoadDoll(ctx, dollID)
	if err != nil {
		return report, err
	}
	if state.Identity.DollID != dollID {
		return report, ErrInvalidArchive
	}
	portable := *state
	portable.Memories.Items = nil // retained Memory comes only from the provider.
	portable.Intentions.Items = append([]dollstate.IntentionItem(nil), state.Intentions.Items...)
	if inspector, ok := store.(permissionIntentionInspector); ok {
		for index := range portable.Intentions.Items {
			item := &portable.Intentions.Items[index]
			if item.State != dollstate.IntentionStatePending {
				continue
			}
			blocked, inspectErr := inspector.HasUnresolvedPermissionForIntention(ctx, item.ID, "")
			if inspectErr != nil {
				return report, inspectErr
			}
			if blocked {
				item.ResumeSafety = dollstate.IntentionResumeRequiresReview
				item.ResumeReason = "source-side permission continuation is outside M10.2 and cannot be safely resumed"
				report.UnsafeIntentions = append(report.UnsafeIntentions, item.ID)
			}
		}
	} else {
		for index := range portable.Intentions.Items {
			item := &portable.Intentions.Items[index]
			if item.State != dollstate.IntentionStatePending {
				continue
			}
			item.ResumeSafety = dollstate.IntentionResumeRequiresReview
			item.ResumeReason = "source permission-continuation state was unavailable during export"
			report.UnsafeIntentions = append(report.UnsafeIntentions, item.ID)
		}
	}
	if err := validatePortableState(portable, bounds); err != nil {
		return report, err
	}

	payloads := make(map[string][]byte)
	sections := requiredEmptySections()
	setSectionPayload(sections, SectionIdentity, map[string][]byte{"identity.json": mustJSON(identityState{StateVersion: portable.Version, Identity: portable.Identity})}, payloads)
	if portable.Soul.Revision != 0 || portable.Soul.Content != "" {
		setSectionPayload(sections, SectionSoul, map[string][]byte{
			"soul.md": []byte(portable.Soul.Content), "soul/metadata.json": mustJSON(soulMetadata{Revision: portable.Soul.Revision}),
		}, payloads)
	}
	if hasPortableSelf(portable.Self) {
		setSectionPayload(sections, SectionSelf, map[string][]byte{
			"self/self.md":       []byte(portable.Self.Content),
			"self/metadata.json": mustJSON(selfMetadata{RevisionID: portable.Self.RevisionID, Revision: portable.Self.Revision, CreatedAt: portable.Self.CreatedAt, UpdatedAt: portable.Self.UpdatedAt, DisplayName: portable.Self.DisplayName, Pronouns: portable.Self.Pronouns, Tagline: portable.Self.Tagline}),
		}, payloads)
	}
	if len(portable.Avatar.Assets) > 0 {
		manifest := avatarManifest{Assets: make([]avatarManifestAsset, 0, len(portable.Avatar.Assets))}
		avatarPayloads := make(map[string][]byte)
		for _, asset := range portable.Avatar.Assets {
			manifest.Assets = append(manifest.Assets, avatarManifestAsset{Path: asset.Path, MediaType: asset.MediaType})
			avatarPayloads["avatar/assets/"+asset.Path] = append([]byte(nil), asset.Data...)
		}
		sort.Slice(manifest.Assets, func(i, j int) bool { return manifest.Assets[i].Path < manifest.Assets[j].Path })
		avatarPayloads["avatar/avatar.json"] = mustJSON(manifest)
		setSectionPayload(sections, SectionAvatar, avatarPayloads, payloads)
	}
	if len(portable.Preferences.Values) > 0 {
		setSectionPayload(sections, SectionPreferences, map[string][]byte{"preferences/preferences.json": mustJSON(portable.Preferences)}, payloads)
	}
	if len(portable.Drives.Items) > 0 {
		setSectionPayload(sections, SectionDrives, map[string][]byte{"drives/drives.json": mustJSON(portable.Drives)}, payloads)
	}
	if len(portable.Goals.Items) > 0 {
		setSectionPayload(sections, SectionGoals, map[string][]byte{"goals/goals.json": mustJSON(portable.Goals)}, payloads)
	}
	memorySink := &archiveMemorySink{maxBytes: bounds.MemoryBytes, payloads: make(map[string][]byte)}
	exportRequest := memory.ExportRequest{MaxRecords: bounds.MemoryRecords, MaxBytes: bounds.MemoryBytes}
	boundedMemorySink, err := memory.NewBoundedExportSink(exportRequest, memorySink)
	if err != nil {
		return report, err
	}
	memoryReport, exportErr := provider.Export(ctx, exportRequest, boundedMemorySink)
	usedRecords, usedBytes := boundedMemorySink.Usage()
	if memoryReport.Records != usedRecords || memoryReport.Bytes != usedBytes {
		return report, fmt.Errorf("%w: Memory Provider export accounting mismatch", ErrInvalidArchive)
	}
	report.Memory = memoryReport
	if exportErr != nil && !errors.Is(exportErr, memory.ErrTransferLimit) {
		return report, exportErr
	}
	if exportErr != nil {
		report.Memory.Completed = false
		if len(report.Memory.Failures) == 0 {
			report.Memory.Failures = append(report.Memory.Failures, memory.TransferFailure{Reason: exportErr.Error()})
		}
	}
	if !report.Memory.Completed {
		markPendingIntentionsForReview(&portable.Intentions, "source Memory export was incomplete; consequential continuation evidence may be absent", &report.UnsafeIntentions)
	}
	if len(portable.Intentions.Items) > 0 {
		setSectionPayload(sections, SectionIntentions, map[string][]byte{"intentions/intentions.json": mustJSON(portable.Intentions)}, payloads)
	}
	memoryPayloads, err := memorySink.payloadSet()
	if err != nil {
		return report, err
	}
	if len(memoryPayloads) > 0 {
		setSectionPayload(sections, SectionMemories, memoryPayloads, payloads)
	}
	for index := range sections {
		if sections[index].Kind == SectionMemories {
			archivedRecords, archivedBytes := memorySink.Usage()
			encoded, marshalErr := json.Marshal(memoryArchiveMetadata{SourceExport: report.Memory, ArchivedRecords: archivedRecords, ArchivedBytes: archivedBytes})
			if marshalErr != nil {
				return report, marshalErr
			}
			sections[index].UnknownFields = UnknownFields{memoryExportField: encoded}
		}
	}

	represented := make([]string, 0, len(stateMemorySections))
	for _, kind := range stateMemorySections {
		represented = append(represented, string(kind))
	}
	for _, kind := range requiredV2Sections {
		if !containsSectionKind(stateMemorySections, kind) {
			report.Unrepresented = append(report.Unrepresented, kind)
		}
	}
	index := IndexV2{Version: ContractVersion2, DollID: dollID, Coverage: &ArchiveCoverage{Mode: CoveragePartial, RepresentedSections: represented}, Sections: sections}
	if err := WriteArchiveV2(dst, index, payloads, bounds.Archive); err != nil {
		return report, err
	}
	return report, nil
}

func hasPortableSelf(self dollstate.Self) bool {
	return strings.TrimSpace(self.Content) != "" || self.RevisionID != "" || self.Revision != 0 ||
		!self.CreatedAt.IsZero() || !self.UpdatedAt.IsZero() || self.DisplayName != "" || self.Pronouns != "" || self.Tagline != ""
}

func markPendingIntentionsForReview(intentions *dollstate.Intentions, reason string, unsafe *[]string) {
	seen := make(map[string]bool, len(*unsafe))
	for _, id := range *unsafe {
		seen[id] = true
	}
	for index := range intentions.Items {
		item := &intentions.Items[index]
		if item.State != dollstate.IntentionStatePending {
			continue
		}
		if item.ResumeSafety != dollstate.IntentionResumeRequiresReview {
			item.ResumeSafety = dollstate.IntentionResumeRequiresReview
			item.ResumeReason = reason
		}
		if !seen[item.ID] {
			*unsafe = append(*unsafe, item.ID)
			seen[item.ID] = true
		}
	}
}

func requiredEmptySections() []SectionIndex {
	sections := make([]SectionIndex, 0, len(requiredV2Sections))
	for _, kind := range requiredV2Sections {
		sections = append(sections, SectionIndex{ID: string(kind), Kind: kind, SchemaVersion: knownSectionVersions[kind], Required: true, Empty: true})
	}
	return sections
}

func setSectionPayload(sections []SectionIndex, kind SectionKind, values map[string][]byte, all map[string][]byte) {
	if len(values) == 0 {
		return
	}
	paths := make([]string, 0, len(values))
	for path, data := range values {
		all[path] = append([]byte(nil), data...)
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for index := range sections {
		if sections[index].Kind != kind {
			continue
		}
		sections[index].Empty = false
		for _, path := range paths {
			sections[index].Entries = append(sections[index].Entries, newArchiveEntry(path, all[path]))
		}
		return
	}
}

func mustJSON(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

func containsSectionKind(values []SectionKind, target SectionKind) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

type archivedMemory struct {
	record  memory.Record
	payload []byte
}

type archiveMemorySink struct {
	maxBytes        uint64
	records         []archivedMemory
	payloads        map[string][]byte
	archivedRecords uint64
	archivedBytes   uint64
}

func (sink *archiveMemorySink) Put(ctx context.Context, transfer memory.Transfer) error {
	if err := transfer.Validate(); err != nil {
		return err
	}
	item := archivedMemory{record: transfer.Record}
	envelope, err := memory.EncodeRecord(transfer.Record)
	if err != nil {
		return err
	}
	if transfer.Payload != nil {
		var output bytes.Buffer
		if _, err := memory.CopyBounded(ctx, memory.Writer(&output), transfer.Payload, sink.maxBytes); err != nil {
			return err
		}
		item.payload = output.Bytes()
		if transfer.Record.Content.Size != nil && *transfer.Record.Content.Size != int64(len(item.payload)) {
			return memory.ErrInvalidRecord
		}
		path := memoryPayloadPath(transfer.Record)
		if _, duplicate := sink.payloads[path]; duplicate {
			return memory.ErrInvalidRecord
		}
		sink.payloads[path] = append([]byte(nil), item.payload...)
	}
	sink.records = append(sink.records, item)
	sink.archivedRecords++
	sink.archivedBytes += uint64(len(envelope) + len(item.payload))
	return nil
}

func (sink *archiveMemorySink) Usage() (uint64, uint64) {
	return sink.archivedRecords, sink.archivedBytes
}

func (sink *archiveMemorySink) payloadSet() (map[string][]byte, error) {
	result := make(map[string][]byte, len(sink.payloads)+1)
	if len(sink.records) == 0 {
		return result, nil
	}
	var jsonl bytes.Buffer
	seen := make(map[string]bool, len(sink.records))
	for _, item := range sink.records {
		key := item.record.ID + "\x00" + strconv.FormatUint(item.record.Revision, 10)
		if seen[key] {
			return nil, memory.ErrInvalidRecord
		}
		seen[key] = true
		encoded, err := memory.EncodeRecord(item.record)
		if err != nil {
			return nil, err
		}
		jsonl.Write(encoded)
		jsonl.WriteByte('\n')
	}
	result["memories/memories-000001.jsonl"] = jsonl.Bytes()
	for path, data := range sink.payloads {
		result[path] = data
	}
	return result, nil
}

func memoryPayloadPath(record memory.Record) string {
	digest := sha256.Sum256([]byte(record.ID))
	return "memories/payloads/" + hex.EncodeToString(digest[:]) + "-" + strconv.FormatUint(record.Revision, 10) + ".bin"
}

// RestoreStateMemoryV2 validates every represented M10.2 section and the
// entire Memory stream before the first destination write.
func RestoreStateMemoryV2(ctx context.Context, archive *Archive, store DollStateStore, provider memory.Provider, bounds StateMemoryBounds) (StateMemoryRestoreReport, error) {
	var report StateMemoryRestoreReport
	if err := bounds.validate(); err != nil || archive == nil || archive.Index == nil || store == nil || provider == nil {
		return report, ErrInvalidArchive
	}
	report.Compatibility.Index = archive.Parsed.Report
	for _, issue := range archive.Parsed.Report.Issues {
		if issue.Code == "unknown_required_section" || issue.Code == "unsupported_section_version" || issue.Code == "missing_section" {
			return report, fmt.Errorf("%w: %s", ErrUnsupportedRequired, issue.SectionID)
		}
	}
	for _, kind := range stateMemorySections {
		section := sectionByKind(archive.Index, kind)
		if section == nil || !archive.Index.SectionRepresented(section.ID) {
			return report, fmt.Errorf("%w: %s", ErrUnsupportedRequired, kind)
		}
	}
	state, transfers, sourceReport, limitations, err := decodeStateMemoryArchive(ctx, archive, bounds)
	if err != nil {
		return report, err
	}
	report.SourceMemory, report.Limitations = sourceReport, limitations
	if !sourceReport.Completed {
		report.Limitations = append(report.Limitations, RestoreLimitation{Kind: "memory", Reason: "source Memory export was incomplete; absence is not deletion"})
	}
	if state.Identity.DollID != archive.Index.DollID {
		return report, ErrInvalidArchive
	}
	checkpoint, ok := store.(restoreCheckpointStore)
	if !ok {
		return report, fmt.Errorf("%w: destination does not support atomic DollCard restore", ErrInvalidArchive)
	}
	restoreID, err := stateMemoryRestoreID(archive)
	if err != nil {
		return report, err
	}
	staged := *state
	staged.Intentions.Items = append([]dollstate.IntentionItem(nil), state.Intentions.Items...)
	for index := range staged.Intentions.Items {
		item := &staged.Intentions.Items[index]
		if item.State == dollstate.IntentionStatePending {
			item.ResumeSafety = dollstate.IntentionResumeRequiresReview
			item.ResumeReason = "DollCard Memory restore has not completed"
		}
	}
	status, err := checkpoint.BeginDollCardRestore(ctx, &staged, restoreID)
	if err != nil {
		return report, err
	}
	switch status {
	case "created":
	case "pending":
		report.Resumed = true
	case "completed":
		persisted, loadErr := checkpoint.LoadDollCardRestoreReport(ctx, state.Identity.DollID, restoreID)
		if loadErr != nil {
			return report, loadErr
		}
		var completed completedMemoryRestore
		if err = strictJSON(persisted, &completed); err != nil {
			return report, err
		}
		report.Memory = completed.Memory
		report.Compatibility.Memory = append(report.Compatibility.Memory, completed.CompatibilityMemory...)
		report.Limitations = append([]RestoreLimitation(nil), completed.Limitations...)
		report.AlreadyCompleted = true
		report.StateActivated = true
		return report, nil
	default:
		return report, ErrInvalidArchive
	}
	importReport, importErr := provider.Import(ctx, memory.ImportRequest{MaxRecords: bounds.MemoryRecords, MaxBytes: bounds.MemoryBytes}, &archiveMemorySource{items: transfers})
	report.Memory = importReport
	report.Compatibility.Memory = append(report.Compatibility.Memory, importReport.Outcomes...)
	if importErr != nil {
		return report, importErr
	}
	if !importReport.Completed {
		return report, fmt.Errorf("%w: destination Memory import incomplete", memory.ErrInvalidResult)
	}
	finalIntentions := state.Intentions
	finalIntentions.Items = append([]dollstate.IntentionItem(nil), state.Intentions.Items...)
	if !sourceReport.Completed {
		enforceRestoreIntentionReview(&finalIntentions, "source Memory export was incomplete; consequential continuation evidence may be absent", &report.Limitations)
	}
	if memoryImportLacksEvidence(importReport) {
		enforceRestoreIntentionReview(&finalIntentions, "destination Memory import rejected, failed, or transformed consequential evidence", &report.Limitations)
	}
	completedJSON, err := json.Marshal(completedMemoryRestore{Memory: report.Memory, CompatibilityMemory: report.Compatibility.Memory, Limitations: report.Limitations})
	if err != nil {
		return report, err
	}
	if err = checkpoint.CompleteDollCardRestore(ctx, state.Identity.DollID, restoreID, staged.Intentions, finalIntentions, completedJSON); err != nil {
		return report, err
	}
	report.StateActivated = true
	return report, nil
}

func enforceRestoreIntentionReview(intentions *dollstate.Intentions, reason string, limitations *[]RestoreLimitation) {
	var unsafe []string
	markPendingIntentionsForReview(intentions, reason, &unsafe)
	for _, id := range unsafe {
		duplicate := false
		for _, limitation := range *limitations {
			if limitation.Kind == "intention" && limitation.ID == id && limitation.Reason == reason {
				duplicate = true
				break
			}
		}
		if !duplicate {
			*limitations = append(*limitations, RestoreLimitation{Kind: "intention", ID: id, Reason: reason})
		}
	}
}

func memoryImportLacksEvidence(report memory.ImportReport) bool {
	if len(report.Failures) != 0 || uint64(len(report.Outcomes)) < report.Records {
		return true
	}
	for _, outcome := range report.Outcomes {
		switch outcome.Disposition {
		case memory.ImportStored, memory.ImportIdempotent:
			if outcome.Retained == nil {
				return true
			}
		case memory.ImportRejected, memory.ImportTransformed:
			return true
		default:
			return true
		}
	}
	return false
}

func stateMemoryRestoreID(archive *Archive) (string, error) {
	index, err := json.Marshal(archive.Index)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	_, _ = digest.Write(index)
	paths := make([]string, 0, len(archive.Payloads))
	for path := range archive.Payloads {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write([]byte(path))
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write(archive.Payloads[path])
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func sectionByKind(index *IndexV2, kind SectionKind) *SectionIndex {
	for position := range index.Sections {
		if index.Sections[position].Kind == kind {
			return &index.Sections[position]
		}
	}
	return nil
}

func decodeStateMemoryArchive(ctx context.Context, archive *Archive, bounds StateMemoryBounds) (*dollstate.DollState, []archivedMemory, memory.ExportReport, []RestoreLimitation, error) {
	state := dollstate.NewDollState()
	if _, err := requireSectionEntries(archive, SectionIdentity, "identity.json"); err != nil {
		return nil, nil, memory.ExportReport{}, nil, err
	}
	var identity identityState
	if err := strictJSON(archive.Payloads["identity.json"], &identity); err != nil || identity.StateVersion <= 0 {
		return nil, nil, memory.ExportReport{}, nil, ErrInvalidArchive
	}
	state.Version, state.Identity = identity.StateVersion, identity.Identity

	if soulSection := sectionByKind(archive.Index, SectionSoul); soulSection == nil {
		return nil, nil, memory.ExportReport{}, nil, ErrInvalidArchive
	} else if !soulSection.Empty {
		if _, err := requireSectionEntries(archive, SectionSoul, "soul.md", "soul/metadata.json"); err != nil {
			return nil, nil, memory.ExportReport{}, nil, ErrInvalidArchive
		}
		var soulMeta soulMetadata
		if err := strictJSON(archive.Payloads["soul/metadata.json"], &soulMeta); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		state.Soul = dollstate.Soul{Revision: soulMeta.Revision, Content: string(archive.Payloads["soul.md"])}
	}

	if section := sectionByKind(archive.Index, SectionSelf); section != nil && !section.Empty {
		if _, err := requireSectionEntries(archive, SectionSelf, "self/self.md", "self/metadata.json"); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		var metadata selfMetadata
		if err := strictJSON(archive.Payloads["self/metadata.json"], &metadata); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		state.Self = dollstate.Self{RevisionID: metadata.RevisionID, Revision: metadata.Revision, CreatedAt: metadata.CreatedAt, UpdatedAt: metadata.UpdatedAt, Content: string(archive.Payloads["self/self.md"]), DisplayName: metadata.DisplayName, Pronouns: metadata.Pronouns, Tagline: metadata.Tagline}
	}

	if section := sectionByKind(archive.Index, SectionAvatar); section != nil && !section.Empty {
		if !sectionHasEntry(section, "avatar/avatar.json") {
			return nil, nil, memory.ExportReport{}, nil, ErrInvalidArchive
		}
		var manifest avatarManifest
		if err := strictJSON(archive.Payloads["avatar/avatar.json"], &manifest); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		expected := map[string]bool{"avatar/avatar.json": true}
		for _, item := range manifest.Assets {
			data, ok := archive.Payloads["avatar/assets/"+item.Path]
			if !ok {
				return nil, nil, memory.ExportReport{}, nil, ErrInvalidArchive
			}
			expected["avatar/assets/"+item.Path] = true
			state.Avatar.Assets = append(state.Avatar.Assets, dollstate.AvatarAsset{Path: item.Path, MediaType: item.MediaType, Data: append([]byte(nil), data...)})
		}
		if !sectionEntriesEqual(section, expected) {
			return nil, nil, memory.ExportReport{}, nil, ErrInvalidArchive
		}
	}
	if section := sectionByKind(archive.Index, SectionPreferences); section != nil && !section.Empty {
		if _, err := requireSectionEntries(archive, SectionPreferences, "preferences/preferences.json"); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		if err := strictJSON(archive.Payloads["preferences/preferences.json"], &state.Preferences); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
	}
	if section := sectionByKind(archive.Index, SectionDrives); section != nil && !section.Empty {
		if _, err := requireSectionEntries(archive, SectionDrives, "drives/drives.json"); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		if err := strictJSON(archive.Payloads["drives/drives.json"], &state.Drives); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
	}
	if section := sectionByKind(archive.Index, SectionGoals); section != nil && !section.Empty {
		if _, err := requireSectionEntries(archive, SectionGoals, "goals/goals.json"); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		if err := strictJSON(archive.Payloads["goals/goals.json"], &state.Goals); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
	}
	var limitations []RestoreLimitation
	if section := sectionByKind(archive.Index, SectionIntentions); section != nil && !section.Empty {
		if _, err := requireSectionEntries(archive, SectionIntentions, "intentions/intentions.json"); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		if err := strictJSON(archive.Payloads["intentions/intentions.json"], &state.Intentions); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		for _, item := range state.Intentions.Items {
			if item.ResumeSafety == dollstate.IntentionResumeRequiresReview {
				limitations = append(limitations, RestoreLimitation{Kind: "intention", ID: item.ID, Reason: item.ResumeReason})
			}
		}
	}
	// The unified M10.4 archive owns the extension section. Partial M10.2
	// archives leave it unrepresented, so this remains backwards compatible.
	if section := sectionByKind(archive.Index, SectionExtensions); section != nil && archive.Index.SectionRepresented(section.ID) && !section.Empty {
		if _, err := requireSectionEntries(archive, SectionExtensions, "extensions/extensions.json"); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
		if err := strictJSON(archive.Payloads["extensions/extensions.json"], &state.ExtensionData); err != nil {
			return nil, nil, memory.ExportReport{}, nil, err
		}
	}
	if err := validatePortableState(state, bounds); err != nil {
		return nil, nil, memory.ExportReport{}, nil, err
	}
	transfers, sourceReport, err := decodeMemorySection(ctx, archive, bounds)
	return &state, transfers, sourceReport, limitations, err
}

func requireSectionEntries(archive *Archive, kind SectionKind, paths ...string) (*SectionIndex, error) {
	section := sectionByKind(archive.Index, kind)
	if section == nil || section.Empty {
		return nil, ErrInvalidArchive
	}
	expected := make(map[string]bool, len(paths))
	for _, path := range paths {
		expected[path] = true
		if _, ok := archive.Payloads[path]; !ok {
			return nil, ErrInvalidArchive
		}
	}
	if !sectionEntriesEqual(section, expected) {
		return nil, ErrInvalidArchive
	}
	return section, nil
}

func sectionHasEntry(section *SectionIndex, path string) bool {
	for _, entry := range section.Entries {
		if entry.Path == path {
			return true
		}
	}
	return false
}

func sectionEntriesEqual(section *SectionIndex, expected map[string]bool) bool {
	if len(section.Entries) != len(expected) {
		return false
	}
	for _, entry := range section.Entries {
		if !expected[entry.Path] {
			return false
		}
	}
	return true
}

func strictJSON(data []byte, value any) error {
	if len(data) == 0 {
		return ErrInvalidArchive
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return ErrInvalidArchive
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrInvalidArchive
	}
	return nil
}

func validatePortableState(state dollstate.DollState, bounds StateMemoryBounds) error {
	if state.Version <= 0 || strings.TrimSpace(state.Identity.DollID) == "" || strings.TrimSpace(state.Identity.CanonicalName) == "" {
		return ErrInvalidArchive
	}
	emptySoul := state.Soul.Revision == 0 && state.Soul.Content == ""
	activeSoul := state.Soul.Revision > 0 && strings.TrimSpace(state.Soul.Content) != ""
	if !emptySoul && !activeSoul {
		return ErrInvalidArchive
	}
	if strings.TrimSpace(state.Self.Content) != "" {
		if err := selfstate.ValidateActive(state.Self, bounds.SelfTokens); err != nil {
			return err
		}
	}
	if uint64(len(state.Avatar.Assets)) > bounds.AvatarAssets {
		return ErrInvalidArchive
	}
	seenAssets := make(map[string]bool)
	var avatarBytes uint64
	for _, asset := range state.Avatar.Assets {
		if !skill.SafeRelativePath(asset.Path) || seenAssets[asset.Path] || strings.TrimSpace(asset.MediaType) == "" {
			return ErrInvalidArchive
		}
		if _, _, err := mime.ParseMediaType(asset.MediaType); err != nil {
			return ErrInvalidArchive
		}
		seenAssets[asset.Path] = true
		if uint64(len(asset.Data)) > bounds.AvatarAssetBytes-avatarBytes {
			return ErrInvalidArchive
		}
		avatarBytes += uint64(len(asset.Data))
	}
	for name, value := range state.Preferences.Values {
		if strings.TrimSpace(name) == "" || !json.Valid(value) {
			return ErrInvalidArchive
		}
	}
	ids := make(map[string]bool)
	for _, item := range state.Intentions.Items {
		if strings.TrimSpace(item.ID) == "" || ids[item.ID] || strings.TrimSpace(item.Subject) == "" ||
			(item.State != dollstate.IntentionStatePending && item.State != dollstate.IntentionStateCompleted) {
			return ErrInvalidArchive
		}
		if _, err := time.Parse(time.RFC3339, item.WakeTime); err != nil {
			return ErrInvalidArchive
		}
		if item.ResumeSafety != "" && item.ResumeSafety != dollstate.IntentionResumeRequiresReview {
			return ErrInvalidArchive
		}
		ids[item.ID] = true
	}
	driveIDs := make(map[string]bool)
	for _, item := range state.Drives.Items {
		if strings.TrimSpace(item.ID) == "" || driveIDs[item.ID] || strings.TrimSpace(item.Name) == "" {
			return ErrInvalidArchive
		}
		driveIDs[item.ID] = true
	}
	goalIDs := make(map[string]bool)
	for _, item := range state.Goals.Items {
		if strings.TrimSpace(item.ID) == "" || goalIDs[item.ID] || strings.TrimSpace(item.Name) == "" ||
			(item.State != dollstate.GoalStateActive && item.State != dollstate.GoalStateCompleted) || item.DriveID != "" && !driveIDs[item.DriveID] {
			return ErrInvalidArchive
		}
		goalIDs[item.ID] = true
	}
	return nil
}

func decodeMemorySection(ctx context.Context, archive *Archive, bounds StateMemoryBounds) ([]archivedMemory, memory.ExportReport, error) {
	section := sectionByKind(archive.Index, SectionMemories)
	if section == nil {
		return nil, memory.ExportReport{}, ErrInvalidArchive
	}
	report := memory.ExportReport{Completed: true}
	metadata := memoryArchiveMetadata{SourceExport: report}
	if raw := section.UnknownFields[memoryExportField]; len(raw) != 0 {
		if err := strictJSON(raw, &metadata); err != nil {
			return nil, report, err
		}
		report = metadata.SourceExport
	}
	if section.Empty {
		if metadata.ArchivedRecords != 0 || metadata.ArchivedBytes != 0 {
			return nil, report, ErrInvalidArchive
		}
		return nil, report, nil
	}
	claimed := make(map[string]bool)
	owned := make(map[string]bool, len(section.Entries))
	for _, entry := range section.Entries {
		owned[entry.Path] = true
	}
	var records []archivedMemory
	seen := make(map[string]bool)
	for _, entry := range section.Entries {
		if !strings.HasPrefix(entry.Path, "memories/") || !strings.HasSuffix(entry.Path, ".jsonl") {
			continue
		}
		claimed[entry.Path] = true
		lines := bytes.Split(archive.Payloads[entry.Path], []byte{'\n'})
		for index, line := range lines {
			if len(line) == 0 && index == len(lines)-1 {
				continue
			}
			if len(line) == 0 {
				return nil, report, ErrInvalidArchive
			}
			record, err := memory.DecodeRecord(line)
			if err != nil {
				return nil, report, err
			}
			key := record.ID + "\x00" + strconv.FormatUint(record.Revision, 10)
			if seen[key] {
				return nil, report, ErrInvalidArchive
			}
			seen[key] = true
			item := archivedMemory{record: record}
			if record.Content.Transport == memory.TransportStream {
				path := memoryPayloadPath(record)
				if !owned[path] {
					return nil, report, ErrInvalidArchive
				}
				payload, ok := archive.Payloads[path]
				if !ok || record.Content.Size != nil && *record.Content.Size != int64(len(payload)) {
					return nil, report, ErrInvalidArchive
				}
				claimed[path] = true
				item.payload = append([]byte(nil), payload...)
			}
			records = append(records, item)
		}
	}
	for _, entry := range section.Entries {
		if !claimed[entry.Path] {
			return nil, report, ErrInvalidArchive
		}
	}
	if uint64(len(records)) > bounds.MemoryRecords {
		return nil, report, memory.ErrTransferLimit
	}
	bounded, err := memory.NewBoundedImportSource(memory.ImportRequest{MaxRecords: bounds.MemoryRecords, MaxBytes: bounds.MemoryBytes}, &archiveMemorySource{items: records})
	if err != nil {
		return nil, report, err
	}
	for {
		transfer, nextErr := bounded.Next(ctx)
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return nil, report, nextErr
		}
		if transfer.Payload != nil {
			if _, nextErr = memory.CopyBounded(ctx, memory.Writer(io.Discard), transfer.Payload, bounds.MemoryBytes); nextErr != nil {
				return nil, report, nextErr
			}
		}
	}
	usedRecords, usedBytes := bounded.Usage()
	if metadata.ArchivedRecords != usedRecords || metadata.ArchivedBytes != usedBytes {
		return nil, report, ErrInvalidArchive
	}
	return records, report, nil
}

type archiveMemorySource struct {
	items []archivedMemory
	index int
}

func (source *archiveMemorySource) RemainingTransfers() uint64 {
	if source.index >= len(source.items) {
		return 0
	}
	return uint64(len(source.items) - source.index)
}

func (source *archiveMemorySource) Next(ctx context.Context) (memory.Transfer, error) {
	if err := ctx.Err(); err != nil {
		return memory.Transfer{}, err
	}
	if source.index >= len(source.items) {
		return memory.Transfer{}, io.EOF
	}
	item := source.items[source.index]
	source.index++
	transfer := memory.Transfer{Record: item.record}
	if item.record.Content.Transport == memory.TransportStream {
		transfer.Payload = memory.Reader(bytes.NewReader(item.payload))
	}
	return transfer, nil
}
