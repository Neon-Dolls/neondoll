package dollcard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	local "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
)

var ErrIncompleteMigration = errors.New("dollcard: full migration incomplete")

type FullV2Bounds struct {
	StateMemory StateMemoryBounds
	Archive     ImportBounds
}

func DefaultFullV2Bounds() FullV2Bounds {
	return FullV2Bounds{StateMemory: DefaultStateMemoryBounds(), Archive: DefaultImportBounds()}
}

type FullV2Store interface {
	DollStateStore
	PeerAuthorityStore
	LoadDollCardOpaqueSections(context.Context, string) ([]persistence.DollCardOpaqueSection, error)
	SaveDollCardOpaqueSections(context.Context, string, []persistence.DollCardOpaqueSection) error
}

type FullV2ExportReport struct {
	StateMemory                 StateMemoryExportReport      `json:"state_memory"`
	Peers                       PeerAuthorityMigrationReport `json:"peers_authority"`
	Skills                      V2ExportReport               `json:"skills"`
	Complete                    bool                         `json:"complete"`
	OperationalRecoveryRequired bool                         `json:"operational_recovery_required,omitempty"`
}

type FullV2RestoreReport struct {
	Compatibility               ImportCompatibilityReport    `json:"compatibility"`
	StateMemory                 StateMemoryRestoreReport     `json:"state_memory"`
	Peers                       PeerAuthorityMigrationReport `json:"peers_authority"`
	Skills                      ImportCompatibilityReport    `json:"skills"`
	Complete                    bool                         `json:"complete"`
	OperationalRecoveryRequired bool                         `json:"operational_recovery_required,omitempty"`
}

// EncodeFullV2 composes the existing section owners into one full-coverage
// archive. Nothing is written to dst unless every source can provide a
// complete snapshot and the final combined index validates.
func EncodeFullV2(ctx context.Context, dollID string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, dst io.Writer, bounds FullV2Bounds) (FullV2ExportReport, error) {
	var report FullV2ExportReport
	if strings.TrimSpace(dollID) == "" || store == nil || provider == nil || catalog == nil || dst == nil || bounds.StateMemory.validate() != nil {
		return report, ErrInvalidArchive
	}
	var stateBytes, skillBytes, peerBytes bytes.Buffer
	var err error
	if report.StateMemory, err = EncodeStateMemoryV2(ctx, dollID, store, provider, &stateBytes, bounds.StateMemory); err != nil {
		return report, err
	}
	if !report.StateMemory.Memory.Completed {
		return report, fmt.Errorf("%w: source Memory export", ErrIncompleteMigration)
	}
	if report.Skills, err = EncodeSkillsV2(ctx, dollID, catalog, &skillBytes, bounds.Archive); err != nil {
		return report, err
	}
	if report.Peers, err = EncodePeerAuthorityV2(ctx, dollID, store, &peerBytes, bounds.Archive); err != nil {
		return report, err
	}
	report.OperationalRecoveryRequired = len(report.Peers.RequiresDestinationSetup) > 0
	stateArchive, err := ReadArchiveBytes(stateBytes.Bytes(), bounds.Archive)
	if err != nil {
		return report, err
	}
	skillArchive, err := ReadArchiveBytes(skillBytes.Bytes(), bounds.Archive)
	if err != nil {
		return report, err
	}
	peerArchive, err := ReadArchiveBytes(peerBytes.Bytes(), bounds.Archive)
	if err != nil {
		return report, err
	}
	sections := requiredEmptySections()
	payloads := map[string][]byte{}
	owners := map[SectionKind]*Archive{}
	for _, kind := range stateMemorySections {
		owners[kind] = stateArchive
	}
	owners[SectionSkills] = skillArchive
	for _, kind := range peerAuthoritySections {
		owners[kind] = peerArchive
	}
	for kind, owner := range owners {
		if err = copyOwnedSection(kind, owner, sections, payloads); err != nil {
			return report, err
		}
	}
	state, err := store.LoadDoll(ctx, dollID)
	if err != nil {
		return report, err
	}
	if len(state.ExtensionData) > 0 {
		data, marshalErr := json.Marshal(state.ExtensionData)
		if marshalErr != nil {
			return report, marshalErr
		}
		setSectionPayload(sections, SectionExtensions, map[string][]byte{"extensions/extensions.json": data}, payloads)
	}
	opaque, err := store.LoadDollCardOpaqueSections(ctx, dollID)
	if err != nil {
		return report, err
	}
	for _, value := range opaque {
		var section SectionIndex
		if json.Unmarshal(value.IndexJSON, &section) != nil || section.ID != value.SectionID || section.Required {
			return report, ErrInvalidArchive
		}
		if _, known := knownSectionVersions[section.Kind]; known {
			return report, ErrInvalidArchive
		}
		for _, entry := range section.Entries {
			data, ok := value.Payloads[entry.Path]
			if !ok {
				return report, ErrInvalidArchive
			}
			if _, collision := payloads[entry.Path]; collision {
				return report, ErrInvalidArchive
			}
			payloads[entry.Path] = append([]byte(nil), data...)
		}
		sections = append(sections, section)
	}
	index := IndexV2{Version: ContractVersion2, DollID: dollID, Coverage: &ArchiveCoverage{Mode: CoverageFull}, Sections: sections}
	var output bytes.Buffer
	if err = WriteArchiveV2(&output, index, payloads, bounds.Archive); err != nil {
		return report, err
	}
	if _, err = io.Copy(dst, &output); err != nil {
		return report, err
	}
	report.Complete = true
	return report, nil
}

func copyOwnedSection(kind SectionKind, source *Archive, sections []SectionIndex, payloads map[string][]byte) error {
	section := sectionByKind(source.Index, kind)
	if section == nil || !source.Index.SectionRepresented(section.ID) {
		return ErrInvalidArchive
	}
	if section.Empty {
		return nil
	}
	values := make(map[string][]byte, len(section.Entries))
	for _, entry := range section.Entries {
		data, ok := source.Payloads[entry.Path]
		if !ok {
			return ErrInvalidArchive
		}
		if _, collision := payloads[entry.Path]; collision {
			return ErrInvalidArchive
		}
		values[entry.Path] = data
	}
	setSectionPayload(sections, kind, values, payloads)
	for i := range sections {
		if sections[i].Kind == kind {
			sections[i].UnknownFields = section.UnknownFields
			break
		}
	}
	return nil
}

// RestoreFullV2 applies only full-compatible v2 cards. Each slice retains its
// own atomic/checkpoint semantics; Complete is set only after every slice and
// portable extension data have committed successfully. Repeating the same
// archive resumes or returns the idempotent result.
func RestoreFullV2(ctx context.Context, archive *Archive, store FullV2Store, provider memory.Provider, catalog *local.Catalog, bounds FullV2Bounds) (FullV2RestoreReport, error) {
	var report FullV2RestoreReport
	var err error
	if archive == nil || store == nil || provider == nil || catalog == nil {
		return report, ErrInvalidArchive
	}
	report.Compatibility.Index = archive.Parsed.Report
	if archive.Parsed.Version == 1 {
		return report, fmt.Errorf("%w: DollCard v1 is readable but does not represent full v2 state", ErrIncompleteMigration)
	}
	if archive.Index == nil || !archive.Parsed.Report.FullRestoreEligible {
		return report, ErrIncompleteMigration
	}
	// Preflight every owned section before the first destination mutation.
	if _, _, _, _, err := decodeStateMemoryArchive(ctx, archive, bounds.StateMemory); err != nil {
		return report, err
	}
	if _, err := decodePeerAuthorityState(archive); err != nil {
		return report, err
	}
	if _, err := decodeSkillPackagesV2(archive); err != nil {
		return report, err
	}
	if _, err := decodeExtensionsV2(archive); err != nil {
		return report, err
	}
	opaque, err := decodeOpaqueSections(archive)
	if err != nil {
		return report, err
	}
	safeArchive, err := reviewGateFullRestoreIntentions(archive)
	if err != nil {
		return report, err
	}
	if report.StateMemory, err = RestoreStateMemoryV2(ctx, safeArchive, store, provider, bounds.StateMemory); err != nil {
		return report, err
	}
	if !report.StateMemory.StateActivated {
		return report, ErrIncompleteMigration
	}
	if report.Peers, err = RestorePeerAuthorityV2(ctx, archive, store); err != nil {
		return report, err
	}
	report.OperationalRecoveryRequired = len(report.Peers.RequiresDestinationSetup) > 0
	if report.Skills, err = ImportSkillsV2(ctx, archive, catalog); err != nil {
		return report, err
	}
	if err = store.SaveDollCardOpaqueSections(ctx, archive.Index.DollID, opaque); err != nil {
		return report, err
	}
	report.Complete = true
	return report, nil
}

func reviewGateFullRestoreIntentions(archive *Archive) (*Archive, error) {
	section := sectionByKind(archive.Index, SectionIntentions)
	if section == nil || section.Empty {
		return archive, nil
	}
	var intentions dollstate.Intentions
	if err := strictJSON(archive.Payloads["intentions/intentions.json"], &intentions); err != nil {
		return nil, err
	}
	changed := false
	for index := range intentions.Items {
		item := &intentions.Items[index]
		if item.State == dollstate.IntentionStatePending && item.ResumeSafety != dollstate.IntentionResumeRequiresReview {
			item.ResumeSafety = dollstate.IntentionResumeRequiresReview
			item.ResumeReason = "full DollCard restore requires destination review before continuation"
			changed = true
		}
	}
	if !changed {
		return archive, nil
	}
	data, err := json.Marshal(intentions)
	if err != nil {
		return nil, err
	}
	clone := *archive
	index := *archive.Index
	index.Sections = append([]SectionIndex(nil), archive.Index.Sections...)
	clone.Index = &index
	clone.Payloads = make(map[string][]byte, len(archive.Payloads))
	for path, value := range archive.Payloads {
		clone.Payloads[path] = append([]byte(nil), value...)
	}
	clone.Payloads["intentions/intentions.json"] = data
	for position := range clone.Index.Sections {
		if clone.Index.Sections[position].Kind != SectionIntentions {
			continue
		}
		clone.Index.Sections[position].Entries = append([]ArchiveEntry(nil), clone.Index.Sections[position].Entries...)
		for entry := range clone.Index.Sections[position].Entries {
			if clone.Index.Sections[position].Entries[entry].Path == "intentions/intentions.json" {
				clone.Index.Sections[position].Entries[entry] = newArchiveEntry("intentions/intentions.json", data)
			}
		}
	}
	return &clone, nil
}

func decodeOpaqueSections(archive *Archive) ([]persistence.DollCardOpaqueSection, error) {
	var result []persistence.DollCardOpaqueSection
	for _, section := range archive.Index.Sections {
		if _, known := knownSectionVersions[section.Kind]; known {
			continue
		}
		if section.Required {
			return nil, ErrUnsupportedRequired
		}
		index, err := json.Marshal(section)
		if err != nil {
			return nil, err
		}
		value := persistence.DollCardOpaqueSection{SectionID: section.ID, IndexJSON: index, Payloads: map[string][]byte{}}
		for _, entry := range section.Entries {
			data, ok := archive.Payloads[entry.Path]
			if !ok {
				return nil, ErrInvalidArchive
			}
			value.Payloads[entry.Path] = append([]byte(nil), data...)
		}
		result = append(result, value)
	}
	return result, nil
}

func decodeExtensionsV2(archive *Archive) (map[string]any, error) {
	section := sectionByKind(archive.Index, SectionExtensions)
	if section == nil {
		return nil, ErrInvalidArchive
	}
	if section.Empty {
		return nil, nil
	}
	if _, err := requireSectionEntries(archive, SectionExtensions, "extensions/extensions.json"); err != nil {
		return nil, err
	}
	var values map[string]any
	if err := strictJSON(archive.Payloads["extensions/extensions.json"], &values); err != nil {
		return nil, err
	}
	return values, nil
}
