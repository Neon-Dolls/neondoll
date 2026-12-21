package dollcard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/Skill"
	local "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/DollState"
)

func TestSkillsV2OfflineRoundTripWithBinaryAndDormantRestore(t *testing.T) {
	ctx := context.Background()
	sourceRoot := t.TempDir()
	firstFiles := map[string][]byte{
		"SKILL.md":            skillDocumentV2("image-notes", 4, true, "", "Use the reference and preserve the asset."),
		"scripts/inspect.sh":  []byte("#!/bin/sh\nprintf '%s\\n' inspected\n"),
		"references/guide.md": []byte("# Guide\nInspect before changing."),
		"assets/pixel.bin":    {0, 1, 0xff, 0x80, 0, 7},
	}
	secondFiles := map[string][]byte{
		"SKILL.md":            skillDocumentV2("offline-render", 8, true, `[{"id":"gpu.render","kind":"capability","constraint":"v1"}]`, "Render only when the destination capability exists."),
		"assets/template.dat": {0xde, 0xad, 0xbe, 0xef},
	}
	writeSkillDirectory(t, sourceRoot, "image-notes", firstFiles)
	writeSkillDirectory(t, sourceRoot, "offline-render", secondFiles)
	source, err := local.Open(skillConfiguration(sourceRoot), local.Options{})
	if err != nil {
		t.Fatal(err)
	}

	var card bytes.Buffer
	_, err = EncodeSkillsV2(ctx, "doll-skills", source, &card, DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(card.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	if archive.Parsed.Report.Status != CompatibilityDegraded || archive.Parsed.Report.FullRestoreEligible {
		t.Fatalf("partial compatibility = %+v", archive.Parsed.Report)
	}
	for _, section := range []string{"identity", "authority", "memories", "self"} {
		if !hasIssue(archive.Parsed.Report, "section_unrepresented", section) {
			t.Fatalf("%s was not reported unrepresented: %+v", section, archive.Parsed.Report)
		}
	}
	if !archive.Index.SectionRepresented("skills") {
		t.Fatal("Skill section was not represented")
	}
	var copied bytes.Buffer
	if err = CopyArchiveV2(bytes.NewReader(card.Bytes()), int64(card.Len()), &copied, DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	copiedArchive, err := ReadArchiveBytes(copied.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	if copiedArchive.Parsed.Report.FullRestoreEligible || !hasIssue(copiedArchive.Parsed.Report, "section_unrepresented", "identity") {
		t.Fatalf("copy lost partial coverage: %+v", copiedArchive.Parsed.Report)
	}

	destinationRoot := t.TempDir()
	destinationOptions := local.Options{Availability: skill.AvailabilityFunc(func(dependency skill.Dependency) bool {
		return dependency.ID != "gpu.render"
	})}
	destination, err := local.Open(skillConfiguration(destinationRoot), destinationOptions)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := ImportSkillsV2(ctx, archive, destination)
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Items) != 2 || imported.Items[0].Disposition != ImportAccepted || imported.Items[1].Disposition != ImportDormant {
		t.Fatalf("import report = %+v", imported)
	}
	for relative, expected := range firstFiles {
		assertFileBytes(t, filepath.Join(destinationRoot, "image-notes", filepath.FromSlash(relative)), expected)
	}
	for relative, expected := range secondFiles {
		assertFileBytes(t, filepath.Join(destinationRoot, "offline-render", filepath.FromSlash(relative)), expected)
	}

	restarted, err := local.Open(skillConfiguration(destinationRoot), destinationOptions)
	if err != nil {
		t.Fatal(err)
	}
	packages, err := restarted.ExportPackages(ctx)
	if err != nil || len(packages) != 2 {
		t.Fatalf("restart packages=%+v err=%v", packages, err)
	}
	if packages[0].Descriptor.Revision != 4 || packages[1].Descriptor.Revision != 8 || len(packages[1].Descriptor.Dependencies) != 1 || !packages[1].Descriptor.DesiredActive {
		t.Fatalf("portable descriptors = %+v", packages)
	}
	summaries, err := restarted.Discover(ctx, skill.DiscoverRequest{Surface: skill.SurfaceInteraction, Limit: 10})
	if err != nil || len(summaries) != 2 || summaries[1].Activation != skill.ActivationDormant {
		t.Fatalf("restart discovery=%+v err=%v", summaries, err)
	}
}

func TestSkillsV2ImportConflictInstallsNothing(t *testing.T) {
	ctx := context.Background()
	sourceRoot := t.TempDir()
	writeSkillDirectory(t, sourceRoot, "conflict", map[string][]byte{"SKILL.md": skillDocumentV2("conflict", 2, true, "", "source")})
	writeSkillDirectory(t, sourceRoot, "new-skill", map[string][]byte{"SKILL.md": skillDocumentV2("new-skill", 1, true, "", "new")})
	source, err := local.Open(skillConfiguration(sourceRoot), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if _, err = EncodeSkillsV2(ctx, "doll-conflict", source, &encoded, DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(encoded.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}

	destinationRoot := t.TempDir()
	existing := []byte("---\nname: conflict\ndescription: Existing destination skill.\n---\n\nexisting")
	writeSkillDirectory(t, destinationRoot, "conflict", map[string][]byte{"SKILL.md": existing})
	destination, err := local.Open(skillConfiguration(destinationRoot), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ImportSkillsV2(ctx, archive, destination); !errors.Is(err, skill.ErrConflict) {
		t.Fatalf("conflict import = %v", err)
	}
	assertFileBytes(t, filepath.Join(destinationRoot, "conflict", "SKILL.md"), existing)
	if _, err = os.Stat(filepath.Join(destinationRoot, "new-skill")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial installation exists: %v", err)
	}
}

func TestSkillsV2RejectsUnsupportedRequiredBeforeCatalogMutation(t *testing.T) {
	index := emptyV2Index("future-doll")
	payload := []byte("required future state")
	index.Sections = append(index.Sections, SectionIndex{
		ID: "future-required", Kind: "future-required", SchemaVersion: 1, Required: true,
		Entries: []ArchiveEntry{contractEntry("future/state.bin", payload)},
	})
	var encoded bytes.Buffer
	if err := WriteArchiveV2(&encoded, index, map[string][]byte{"future/state.bin": payload}, DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(encoded.Bytes(), DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	catalog, err := local.Open(skillConfiguration(root), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ImportSkillsV2(context.Background(), archive, catalog); !errors.Is(err, ErrUnsupportedRequired) {
		t.Fatalf("required section = %v", err)
	}
	if catalog.Count() != 0 {
		t.Fatalf("catalog changed before compatibility rejection: %d", catalog.Count())
	}
}

func TestSkillsV2V1ImportReportsUnrepresentedWithoutMutation(t *testing.T) {
	legacy, err := EncodeToBytes(&dollstate.DollState{
		Version:  dollstate.CurrentStateVersion,
		Identity: dollstate.Identity{DollID: "legacy", CanonicalName: "Legacy"},
		Soul:     dollstate.Soul{Revision: 1, Content: "legacy soul"},
	})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchiveBytes(legacy, DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := local.Open(skillConfiguration(t.TempDir()), local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	report, err := ImportSkillsV2(context.Background(), archive, catalog)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 1 || report.Items[0].Disposition != ImportUnrepresented || catalog.Count() != 0 {
		t.Fatalf("legacy report=%+v count=%d", report, catalog.Count())
	}
}

func skillConfiguration(root string) skill.Configuration {
	configuration := skill.DefaultConfiguration()
	configuration.Directory = root
	return configuration
}

func skillDocumentV2(name string, revision uint64, active bool, dependencies, body string) []byte {
	document := "---\nname: " + name + "\ndescription: Portable test skill " + name + ".\nmetadata:\n  neondoll.revision: \"" + uintString(revision) + "\"\n"
	if !active {
		document += "  neondoll.active: \"false\"\n"
	}
	if dependencies != "" {
		document += "  neondoll.dependencies: '" + dependencies + "'\n"
	}
	return []byte(document + "---\n\n" + body)
}

func uintString(value uint64) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	position := len(digits)
	for value > 0 {
		position--
		digits[position] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[position:])
}

func writeSkillDirectory(t *testing.T, root, name string, files map[string][]byte) {
	t.Helper()
	for relative, data := range files {
		path := filepath.Join(root, name, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func assertFileBytes(t *testing.T, path string, expected []byte) {
	t.Helper()
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, expected) {
		t.Fatalf("%s changed: %x != %x", path, actual, expected)
	}
}
