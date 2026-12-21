package dollcard

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Neon-Dolls/neondoll/DollState"
)

func emptyV2Index(dollID string) IndexV2 {
	index := IndexV2{Version: ContractVersion2, DollID: dollID}
	for _, kind := range requiredV2Sections {
		index.Sections = append(index.Sections, SectionIndex{
			ID: kindString(kind), Kind: kind, SchemaVersion: knownSectionVersions[kind], Required: true, Empty: true,
		})
	}
	return index
}

func kindString(kind SectionKind) string { return string(kind) }

func TestArchiveV2CopyPreservesUnknownIndexedSection(t *testing.T) {
	bounds := DefaultImportBounds()
	index := emptyV2Index("doll-copy")
	opaque := []byte{0, 255, 17, 0, 128}
	index.Sections = append(index.Sections, SectionIndex{
		ID: "future", Kind: "future-state", SchemaVersion: 9,
		Entries: []ArchiveEntry{contractEntry("future/opaque.bin", opaque)},
	})
	var original bytes.Buffer
	if err := WriteArchiveV2(&original, index, map[string][]byte{"future/opaque.bin": opaque}, bounds); err != nil {
		t.Fatal(err)
	}
	var copied bytes.Buffer
	if err := CopyArchiveV2(bytes.NewReader(original.Bytes()), int64(original.Len()), &copied, bounds); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(copied.Bytes(), bounds)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(archive.Payloads["future/opaque.bin"], opaque) || !hasIssue(archive.Parsed.Report, "unknown_optional_section", "future") {
		t.Fatalf("unknown section was not preserved: %+v", archive.Parsed.Report)
	}
}

func TestArchiveV2WriterAndReaderShareIndexSizeBound(t *testing.T) {
	index := emptyV2Index("bounded-index")
	index.UnknownFields = UnknownFields{
		"opaque_metadata": json.RawMessage(`"` + strings.Repeat("x", 257) + `"`),
	}
	card, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	atLimit := DefaultImportBounds()
	atLimit.MaxDeclaredBytes = uint64(len(card))
	var accepted bytes.Buffer
	if err = WriteArchiveV2(&accepted, index, nil, atLimit); err != nil {
		t.Fatalf("index at limit: %v", err)
	}
	if _, err = ReadArchiveBytes(accepted.Bytes(), atLimit); err != nil {
		t.Fatalf("read index at limit: %v", err)
	}

	over := atLimit
	over.MaxDeclaredBytes--
	var rejected bytes.Buffer
	if err = WriteArchiveV2(&rejected, index, nil, over); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("oversized index = %v", err)
	}
	if rejected.Len() != 0 {
		t.Fatalf("writer emitted %d bytes before rejecting the index", rejected.Len())
	}
}

func TestArchiveReaderKeepsV1ReadableAndReportsSkillsUnrepresented(t *testing.T) {
	legacy, err := EncodeToBytes(&dollstate.DollState{
		Version:  dollstate.CurrentStateVersion,
		Identity: dollstate.Identity{DollID: "legacy-doll", CanonicalName: "Legacy"},
		Soul:     dollstate.Soul{Revision: 1, Content: "legacy soul"},
	})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(legacy, DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	if archive.Parsed.Version != 1 || archive.V1State == nil || archive.V1State.Identity.DollID != "legacy-doll" {
		t.Fatalf("legacy archive = %+v", archive)
	}
}

func TestArchiveV2RejectsInvalidZIPBeforeStateApplication(t *testing.T) {
	bounds := DefaultImportBounds()
	data := []byte("declared")
	index := emptyV2Index("doll-invalid")
	for i := range index.Sections {
		if index.Sections[i].Kind == SectionSkills {
			index.Sections[i].Empty = false
			index.Sections[i].Entries = []ArchiveEntry{contractEntry(skillCatalogPath, data)}
		}
	}
	card, err := marshalIndex(index)
	if err != nil {
		t.Fatal(err)
	}
	invalid := rawZIP(t, []rawZIPFile{{"card.json", card}, {skillCatalogPath, []byte("tampered")}})
	if _, err := ReadArchiveBytes(invalid, bounds); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("integrity mismatch = %v", err)
	}

	extra := rawZIP(t, []rawZIPFile{{"card.json", card}, {skillCatalogPath, data}, {"unindexed.txt", []byte("extra")}})
	if _, err := ReadArchiveBytes(extra, bounds); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("unindexed entry = %v", err)
	}

	duplicate := rawZIP(t, []rawZIPFile{{"card.json", card}, {skillCatalogPath, data}, {skillCatalogPath, data}})
	if _, err := ReadArchiveBytes(duplicate, bounds); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("duplicate entry = %v", err)
	}

	traversal := rawZIP(t, []rawZIPFile{{"card.json", card}, {"../outside", nil}})
	if _, err := ReadArchiveBytes(traversal, bounds); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("traversal entry = %v", err)
	}
}

type rawZIPFile struct {
	name string
	data []byte
}

func rawZIP(t *testing.T, files []rawZIPFile) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for _, file := range files {
		entry, err := writer.Create(file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write(file.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func marshalIndex(index IndexV2) ([]byte, error) {
	var output bytes.Buffer
	if err := WriteArchiveV2(&output, index, indexedPayloadFixture(index), DefaultImportBounds()); err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		return nil, err
	}
	for _, file := range reader.File {
		if file.Name == "card.json" {
			return readZIPEntry(file, DefaultImportBounds().MaxDeclaredBytes)
		}
	}
	return nil, ErrInvalidArchive
}

func indexedPayloadFixture(index IndexV2) map[string][]byte {
	result := make(map[string][]byte)
	for _, section := range index.Sections {
		for _, entry := range section.Entries {
			if entry.Path == skillCatalogPath {
				result[entry.Path] = []byte("declared")
			}
		}
	}
	return result
}
