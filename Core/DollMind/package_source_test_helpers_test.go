package dollmind

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	packagesource "github.com/Neon-Dolls/neondoll/Core/PackageSource"
	packagesourcelocal "github.com/Neon-Dolls/neondoll/Core/PackageSource/Local"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
)

type packageToolState struct {
	mu     sync.Mutex
	values map[string][]byte
}

func (s *packageToolState) Get(_ context.Context, instance, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[instance+"/"+key]
	if !ok {
		return nil, packagesource.ErrStateNotFound
	}
	return append([]byte(nil), value...), nil
}

func (s *packageToolState) Put(_ context.Context, instance, key string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[instance+"/"+key] = append([]byte(nil), value...)
	return nil
}

func packageSkillZIP(t *testing.T, id, instructions string) []byte {
	t.Helper()
	var output bytes.Buffer
	archive := zip.NewWriter(&output)
	file, err := archive.Create("SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("---\nname: " + id + "\ndescription: Acquired test guidance.\n---\n\n" + instructions))
	resource, _ := archive.Create("references/guide.md")
	_, _ = resource.Write([]byte("portable supporting resource"))
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func writePackageSkill(t *testing.T, root, id string, proposal bool) {
	t.Helper()
	directory := filepath.Join(root, "packages", "local")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	artifact := packageSkillZIP(t, id, "Use Core's existing `runtime.info` capability, then explain the result.")
	digest := sha256.Sum256(artifact)
	if err := os.WriteFile(filepath.Join(directory, id+".zip"), artifact, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]any{
		"version": 1, "id": id, "package_version": "1", "kind": "skill", "name": id,
		"description": "Acquired Skill", "artifact_path": id + ".zip", "artifact_sha256": hex.EncodeToString(digest[:]),
		"artifact_media_type": "application/vnd.neondoll.skill+zip", "proposal": proposal, "proposal_reason": "source recommendation",
	})
	if err := os.WriteFile(filepath.Join(directory, id+".json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
}

func packageToolServices(t *testing.T, root string) (*skilllocal.Catalog, *packagesource.Registry, *packagesource.Service) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	skillConfig := skill.DefaultConfiguration()
	skillConfig.Directory = "skills"
	catalog, err := skilllocal.Open(skillConfig, skilllocal.Options{DataRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	configuration := packagesource.DefaultConfiguration()
	source, err := packagesourcelocal.Open(root, configuration)
	if err != nil {
		t.Fatal(err)
	}
	registry := packagesource.NewRegistry()
	if err = registry.Register(source); err != nil {
		t.Fatal(err)
	}
	executor, err := packagesource.NewExecutor(registry, catalog, nil, packagesource.ArtifactBounds{MaxBytes: configuration.MaxArtifactBytes, MaxItems: configuration.MaxPlanItems})
	if err != nil {
		t.Fatal(err)
	}
	service, err := packagesource.NewService(context.Background(), registry, executor, &packageToolState{values: map[string][]byte{}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	return catalog, registry, service
}
