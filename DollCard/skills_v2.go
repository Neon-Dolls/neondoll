package dollcard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Neon-Dolls/neondoll/Core/Skill"
	local "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
)

const skillCatalogPath = "skills/catalog.json"

type V2ExportReport struct {
	Unrepresented []SectionKind `json:"unrepresented,omitempty"`
}

// EncodeSkillsV2 writes the explicit M10.1 v2 slice. Non-Skill portable areas
// are represented as empty and reported as unrepresented by this exporter.
func EncodeSkillsV2(ctx context.Context, dollID string, catalog *local.Catalog, dst io.Writer, bounds ImportBounds) (V2ExportReport, error) {
	if strings.TrimSpace(dollID) == "" || catalog == nil {
		return V2ExportReport{}, ErrInvalidContractIndex
	}
	packages, err := catalog.ExportPackages(ctx)
	if err != nil {
		return V2ExportReport{}, err
	}
	payloads := make(map[string][]byte)
	sections := make([]SectionIndex, 0, len(requiredV2Sections))
	report := V2ExportReport{}
	for _, kind := range requiredV2Sections {
		section := SectionIndex{ID: string(kind), Kind: kind, SchemaVersion: knownSectionVersions[kind], Required: true, Empty: true}
		if kind != SectionSkills {
			report.Unrepresented = append(report.Unrepresented, kind)
		}
		sections = append(sections, section)
	}
	if len(packages) > 0 {
		catalogData, marshalErr := json.Marshal(packagesDescriptors(packages))
		if marshalErr != nil {
			return report, marshalErr
		}
		payloads[skillCatalogPath] = catalogData
		for _, item := range packages {
			for _, file := range item.Files {
				path := "skills/" + item.Descriptor.Directory + "/" + file.Path
				payloads[path] = append([]byte(nil), file.Data...)
			}
		}
		for index := range sections {
			if sections[index].Kind != SectionSkills {
				continue
			}
			sections[index].Empty = false
			paths := make([]string, 0, len(payloads))
			for path := range payloads {
				paths = append(paths, path)
			}
			sort.Strings(paths)
			for _, path := range paths {
				sections[index].Entries = append(sections[index].Entries, newArchiveEntry(path, payloads[path]))
			}
		}
	}
	index := IndexV2{
		Version: ContractVersion2,
		DollID:  dollID,
		Coverage: &ArchiveCoverage{
			Mode:                CoveragePartial,
			RepresentedSections: []string{string(SectionSkills)},
		},
		Sections: sections,
	}
	return report, WriteArchiveV2(dst, index, payloads, bounds)
}

func packagesDescriptors(packages []skill.Package) []skill.Descriptor {
	result := make([]skill.Descriptor, len(packages))
	for index := range packages {
		result[index] = packages[index].Descriptor
	}
	return result
}

func newArchiveEntry(path string, data []byte) ArchiveEntry {
	digest := sha256.Sum256(data)
	return ArchiveEntry{Path: path, SHA256: hex.EncodeToString(digest[:]), Size: uint64(len(data))}
}

// ImportSkillsV2 validates the whole archive and compatibility before making
// one atomic native catalog restore attempt.
func ImportSkillsV2(ctx context.Context, archive *Archive, catalog *local.Catalog) (ImportCompatibilityReport, error) {
	if archive == nil || catalog == nil {
		return ImportCompatibilityReport{}, ErrInvalidArchive
	}
	report := ImportCompatibilityReport{Index: archive.Parsed.Report}
	if archive.Parsed.Version == 1 {
		report.Items = append(report.Items, ImportItemResult{Kind: "skills", ID: "skills", Disposition: ImportUnrepresented, Reason: "DollCard v1 does not represent a complete portable Skill catalog"})
		return report, nil
	}
	if archive.Index == nil {
		return report, ErrInvalidArchive
	}
	for _, issue := range archive.Parsed.Report.Issues {
		if issue.Code == "unknown_required_section" || issue.Code == "unsupported_section_version" || issue.Code == "missing_section" {
			return report, fmt.Errorf("%w: %s", ErrUnsupportedRequired, issue.SectionID)
		}
	}
	var section *SectionIndex
	for index := range archive.Index.Sections {
		if archive.Index.Sections[index].Kind == SectionSkills {
			section = &archive.Index.Sections[index]
			break
		}
	}
	if section == nil {
		return report, ErrInvalidArchive
	}
	if !archive.Index.SectionRepresented(section.ID) {
		return report, fmt.Errorf("%w: %s", ErrUnsupportedRequired, section.ID)
	}
	if section.Empty {
		return report, nil
	}
	declaredPaths := make(map[string]struct{}, len(section.Entries))
	for _, entry := range section.Entries {
		declaredPaths[entry.Path] = struct{}{}
	}
	if _, ok := declaredPaths[skillCatalogPath]; !ok {
		return report, fmt.Errorf("%w: skill catalog is not indexed by the skill section", ErrInvalidArchive)
	}
	catalogData, ok := archive.Payloads[skillCatalogPath]
	if !ok {
		return report, ErrInvalidArchive
	}
	var descriptors []skill.Descriptor
	if err := json.Unmarshal(catalogData, &descriptors); err != nil {
		return report, ErrInvalidArchive
	}
	packages := make([]skill.Package, 0, len(descriptors))
	claimed := map[string]bool{skillCatalogPath: true}
	for _, descriptor := range descriptors {
		if err := descriptor.Validate(); err != nil {
			return report, err
		}
		prefix := "skills/" + descriptor.Directory + "/"
		item := skill.Package{Descriptor: descriptor}
		for path := range declaredPaths {
			if !strings.HasPrefix(path, prefix) {
				continue
			}
			data, present := archive.Payloads[path]
			if !present {
				return report, fmt.Errorf("%w: missing skill payload %q", ErrInvalidArchive, path)
			}
			relative := strings.TrimPrefix(path, prefix)
			if !skill.SafeRelativePath(relative) {
				return report, ErrInvalidArchive
			}
			claimed[path] = true
			item.Files = append(item.Files, skill.NewFile(relative, data))
		}
		sort.Slice(item.Files, func(i, j int) bool { return item.Files[i].Path < item.Files[j].Path })
		packages = append(packages, item)
	}
	for _, entry := range section.Entries {
		if !claimed[entry.Path] {
			return report, ErrInvalidArchive
		}
	}
	states, err := catalog.RestorePackages(ctx, packages)
	if err != nil {
		if errors.Is(err, skill.ErrConflict) {
			return report, err
		}
		return report, err
	}
	for _, descriptor := range descriptors {
		state := states[descriptor.ID]
		disposition, reason := ImportAccepted, ""
		if state.Activation == skill.ActivationDormant {
			disposition = ImportDormant
			reason = "desired activation cannot be satisfied in the destination environment"
		}
		report.Items = append(report.Items, ImportItemResult{Kind: "skill", ID: string(descriptor.ID), Disposition: disposition, Reason: reason})
	}
	return report, nil
}
