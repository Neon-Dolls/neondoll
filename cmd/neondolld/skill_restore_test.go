package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/DollCard"
)

func TestProductionSkillCatalogRestoresActiveAndDormantSkills(t *testing.T) {
	ctx := context.Background()
	sourceRoot := t.TempDir()
	activeAsset := []byte{0, 1, 0xff, 0, 9}
	dormantAsset := []byte{0xde, 0xad, 0xbe, 0xef}
	writePortableSkill(t, sourceRoot, "runtime-reader", `[{"id":"runtime.info","kind":"capability"}]`, activeAsset)
	writePortableSkill(t, sourceRoot, "missing-runtime", `[{"id":"missing.capability","kind":"capability"}]`, dormantAsset)
	sourceConfiguration := skill.DefaultConfiguration()
	sourceConfiguration.Directory = sourceRoot
	source, err := skilllocal.Open(sourceConfiguration, skilllocal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var card bytes.Buffer
	if _, err = dollcard.EncodeSkillsV2(ctx, "production-doll", source, &card, dollcard.DefaultImportBounds()); err != nil {
		t.Fatal(err)
	}
	archive, err := dollcard.ReadArchiveBytes(card.Bytes(), dollcard.DefaultImportBounds())
	if err != nil {
		t.Fatal(err)
	}

	dataRoot := t.TempDir()
	if err = os.Mkdir(filepath.Join(dataRoot, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	destinationConfiguration := skill.DefaultConfiguration()
	destinationConfiguration.Directory = "skills"
	registry := body.NewRegistry()
	availability := productionSkillAvailability(registry)
	if availability.Available(skill.Dependency{ID: "runtime.info", Kind: "capability", Constraint: ">=1"}) || availability.Available(skill.Dependency{ID: "go", Kind: "runtime"}) {
		t.Fatal("unverifiable dependency was treated as available")
	}
	destination, err := openProductionSkillCatalog(destinationConfiguration, dataRoot, registry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = dollcard.ImportSkillsV2(ctx, archive, destination); err != nil {
		t.Fatal(err)
	}

	restarted, err := openProductionSkillCatalog(destinationConfiguration, dataRoot, registry)
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := restarted.Discover(ctx, skill.DiscoverRequest{Surface: skill.SurfaceInteraction, Limit: 10})
	if err != nil || len(summaries) != 2 {
		t.Fatalf("summaries=%+v err=%v", summaries, err)
	}
	states := make(map[skill.ID]skill.Activation, len(summaries))
	for _, summary := range summaries {
		states[summary.Reference.ID] = summary.Activation
	}
	if states["runtime-reader"] != skill.ActivationActive || states["missing-runtime"] != skill.ActivationDormant {
		t.Fatalf("activation states = %+v", states)
	}
	if _, err = restarted.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "missing-runtime", Revision: 1}}); !errors.Is(err, skill.ErrUnavailable) {
		t.Fatalf("dormant load = %v", err)
	}
	assertPortableBytes(t, filepath.Join(dataRoot, "skills", "runtime-reader", "assets", "payload.bin"), activeAsset)
	assertPortableBytes(t, filepath.Join(dataRoot, "skills", "missing-runtime", "assets", "payload.bin"), dormantAsset)
}

func writePortableSkill(t *testing.T, root, name, dependencies string, asset []byte) {
	t.Helper()
	directory := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(directory, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	document := "---\nname: " + name + "\ndescription: Production activation fixture.\nmetadata:\n  neondoll.revision: \"1\"\n  neondoll.dependencies: '" + dependencies + "'\n---\n\nUse only verified destination capabilities."
	if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "assets", "payload.bin"), asset, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertPortableBytes(t *testing.T, path string, expected []byte) {
	t.Helper()
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, expected) {
		t.Fatalf("%s = %x, want %x", path, actual, expected)
	}
}
