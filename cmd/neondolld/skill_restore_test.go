package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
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

func TestProductionSkillCatalogTracksRemoteBodyAvailability(t *testing.T) {
	root := t.TempDir()
	writePortableSkill(t, root, "remote-camera", `[{"id":"camera.capture","kind":"capability"}]`, []byte("camera asset"))
	configuration := skill.DefaultConfiguration()
	configuration.Directory = root
	registry := body.NewRegistry()
	catalog, err := openProductionSkillCatalog(configuration, "", registry)
	if err != nil {
		t.Fatal(err)
	}
	reference := skill.Reference{ID: "remote-camera", Revision: 1}
	assertSkillActivation(t, catalog, skill.ActivationDormant)
	if _, err = catalog.Load(context.Background(), skill.LoadRequest{Reference: reference}); !errors.Is(err, skill.ErrUnavailable) {
		t.Fatalf("load before connection = %v", err)
	}

	remote := &availabilityBody{id: "remote-camera-body"}
	remote.available.Store(true)
	if err = registry.Register(remote); err != nil {
		t.Fatal(err)
	}
	assertSkillActivation(t, catalog, skill.ActivationActive)
	if _, err = catalog.Load(context.Background(), skill.LoadRequest{Reference: reference}); err != nil {
		t.Fatalf("load after connection = %v", err)
	}

	remote.available.Store(false)
	assertSkillActivation(t, catalog, skill.ActivationDormant)
	if _, err = catalog.Load(context.Background(), skill.LoadRequest{Reference: reference}); !errors.Is(err, skill.ErrUnavailable) {
		t.Fatalf("load after disconnection = %v", err)
	}
}

func assertSkillActivation(t *testing.T, catalog *skilllocal.Catalog, expected skill.Activation) {
	t.Helper()
	summaries, err := catalog.Discover(context.Background(), skill.DiscoverRequest{Surface: skill.SurfaceInteraction, Limit: 10})
	if err != nil || len(summaries) != 1 || summaries[0].Activation != expected {
		t.Fatalf("summaries=%+v err=%v, want activation %s", summaries, err, expected)
	}
}

type availabilityBody struct {
	id        body.BodyID
	available atomic.Bool
}

func (candidate *availabilityBody) ID() body.BodyID { return candidate.id }
func (*availabilityBody) Kind() body.BodyKind       { return body.BodyKindRemote }
func (*availabilityBody) Name() string              { return "availability fixture" }
func (candidate *availabilityBody) Describe() []body.Capability {
	return []body.Capability{{ID: "camera.capture", Operations: []string{"read"}, Available: candidate.available.Load()}}
}
func (candidate *availabilityBody) ResolveCapability(capability, operation string) error {
	if capability != "camera.capture" {
		return body.ErrUnsupportedCapability
	}
	if operation != "read" {
		return body.ErrUnsupportedOperation
	}
	if !candidate.available.Load() {
		return body.ErrUnavailable
	}
	return nil
}
func (*availabilityBody) RegisterCapability(body.Capability) error { return nil }
func (*availabilityBody) Execute(body.ExecutionRequest) (*body.ExecutionResult, error) {
	return &body.ExecutionResult{Status: body.StatusSuccess}, nil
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
