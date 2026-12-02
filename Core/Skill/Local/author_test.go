package local

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/Skill"
)

func authoringCatalog(t *testing.T) (*Catalog, skill.Configuration, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	configuration := skill.DefaultConfiguration()
	configuration.Directory = "skills"
	catalog, err := Open(configuration, Options{DataRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	return catalog, configuration, root
}

func TestAuthorReviseRetireAndRestart(t *testing.T) {
	ctx := context.Background()
	catalog, configuration, root := authoringCatalog(t)
	descriptor, err := catalog.Author(ctx, skill.AuthorRequest{
		ID: "learned-runtime", Description: "Reusable runtime inspection guidance.", Instructions: []byte("Use runtime.info and explain the observed version."),
		Files:      []skill.File{skill.NewFile("references/guide.md", []byte("check go_version")), skill.NewFile("assets/sample.bin", []byte{0, 1, 2})},
		Provenance: "interaction outcome turn-1", AuthorID: "doll-1",
	})
	if err != nil || descriptor.Revision != 1 || !descriptor.DesiredActive {
		t.Fatalf("descriptor=%+v err=%v", descriptor, err)
	}
	loaded, err := catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "learned-runtime", Revision: 1}, Resources: []string{"references/guide.md", "assets/sample.bin"}})
	if err != nil || !bytes.Equal(loaded.Resources[1].Data, []byte{0, 1, 2}) {
		t.Fatalf("loaded=%+v err=%v", loaded, err)
	}
	revised, err := catalog.Revise(ctx, skill.ReviseRequest{
		ID: "learned-runtime", ExpectedRevision: 1, Description: "Corrected runtime inspection guidance.", Instructions: []byte("Read runtime.info once, then report go_version."),
		Files: []skill.File{skill.NewFile("references/guide.md", []byte("corrected guidance"))}, Provenance: "peer correction turn-2", AuthorID: "doll-1",
	})
	if err != nil || revised.Revision != 2 {
		t.Fatalf("revised=%+v err=%v", revised, err)
	}
	if _, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "learned-runtime", ExpectedRevision: 1, Description: "stale", Instructions: []byte("stale")}); !errors.Is(err, skill.ErrConflict) {
		t.Fatalf("stale revision error=%v", err)
	}
	active, err := catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "learned-runtime", Revision: 2}, Resources: []string{"references/guide.md"}})
	if err != nil || !strings.Contains(string(active.Instructions), "go_version") || string(active.Resources[0].Data) != "corrected guidance" {
		t.Fatalf("active=%+v err=%v", active, err)
	}
	retired, err := catalog.Retire(ctx, skill.RetireRequest{ID: "learned-runtime", ExpectedRevision: 2, Reason: "obsolete", AuthorID: "doll-1"})
	if err != nil || retired.Revision != 3 || retired.DesiredActive {
		t.Fatalf("retired=%+v err=%v", retired, err)
	}
	if _, err = catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "learned-runtime", Revision: 3}}); !errors.Is(err, skill.ErrUnavailable) {
		t.Fatalf("retired Skill load error=%v", err)
	}
	restarted, err := Open(configuration, Options{DataRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := restarted.Discover(ctx, skill.DiscoverRequest{Limit: 10})
	if err != nil || len(summaries) != 1 || summaries[0].Reference.Revision != 3 || summaries[0].Activation != skill.ActivationDormant {
		t.Fatalf("summaries=%+v err=%v", summaries, err)
	}
}

func TestInvalidRevisionPreservesPreviousSkill(t *testing.T) {
	ctx := context.Background()
	catalog, _, _ := authoringCatalog(t)
	_, err := catalog.Author(ctx, skill.AuthorRequest{ID: "stable-skill", Description: "Stable guidance.", Instructions: []byte("Keep this valid.")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "stable-skill", ExpectedRevision: 1, Description: "Invalid replacement.", Instructions: []byte("replacement"), Files: []skill.File{skill.NewFile("../escape", []byte("bad"))}})
	if !errors.Is(err, skill.ErrInvalidSkill) {
		t.Fatalf("invalid revision error=%v", err)
	}
	loaded, err := catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "stable-skill", Revision: 1}})
	if err != nil || !strings.Contains(string(loaded.Instructions), "Keep this valid") {
		t.Fatalf("previous revision lost: loaded=%+v err=%v", loaded, err)
	}
	if _, err = os.Stat(filepath.Join(catalog.root, "escape")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escaped resource exists: %v", err)
	}
	catalog.configuration.MaxResourceBytes = 2
	_, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "stable-skill", ExpectedRevision: 1, Description: "Oversized replacement.", Instructions: []byte("replacement"), Files: []skill.File{skill.NewFile("assets/data.bin", []byte{1, 2, 3})}})
	if !errors.Is(err, skill.ErrTransferBounds) {
		t.Fatalf("oversized revision error=%v", err)
	}
}

func TestRevisionPersistenceFailurePreservesPreviousSkill(t *testing.T) {
	ctx := context.Background()
	catalog, _, _ := authoringCatalog(t)
	_, err := catalog.Author(ctx, skill.AuthorRequest{ID: "durable-skill", Description: "Durable guidance.", Instructions: []byte("original durable instructions")})
	if err != nil {
		t.Fatal(err)
	}
	catalog.beforeCommit = func() error { return errors.New("injected persistence failure") }
	_, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "durable-skill", ExpectedRevision: 1, Description: "Replacement.", Instructions: []byte("replacement instructions")})
	if err == nil || !strings.Contains(err.Error(), "injected persistence failure") {
		t.Fatalf("persistence error=%v", err)
	}
	catalog.beforeCommit = nil
	loaded, err := catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "durable-skill", Revision: 1}})
	if err != nil || !strings.Contains(string(loaded.Instructions), "original durable instructions") {
		t.Fatalf("previous revision lost: loaded=%+v err=%v", loaded, err)
	}
}

func TestConcurrentRevisionOnlyCommitsOnce(t *testing.T) {
	ctx := context.Background()
	catalog, _, _ := authoringCatalog(t)
	_, err := catalog.Author(ctx, skill.AuthorRequest{ID: "concurrent-skill", Description: "Initial guidance.", Instructions: []byte("initial")})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errorsSeen := make(chan error, 2)
	var wait sync.WaitGroup
	for _, replacement := range []string{"replacement-a", "replacement-b"} {
		wait.Add(1)
		go func(instructions string) {
			defer wait.Done()
			<-start
			_, reviseErr := catalog.Revise(ctx, skill.ReviseRequest{ID: "concurrent-skill", ExpectedRevision: 1, Description: "Concurrent replacement.", Instructions: []byte(instructions)})
			errorsSeen <- reviseErr
		}(replacement)
	}
	close(start)
	wait.Wait()
	close(errorsSeen)
	succeeded, conflicted := 0, 0
	for reviseErr := range errorsSeen {
		if reviseErr == nil {
			succeeded++
		} else if errors.Is(reviseErr, skill.ErrConflict) {
			conflicted++
		} else {
			t.Fatalf("unexpected revision error: %v", reviseErr)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("succeeded=%d conflicted=%d", succeeded, conflicted)
	}
}

func TestRevisionPreservesExistingProvenanceMetadata(t *testing.T) {
	ctx := context.Background()
	catalog, _, _ := authoringCatalog(t)
	artifact, err := catalog.authoredArtifact("external-skill", 1, "Externally acquired guidance.", []byte("original"), nil, map[string]string{"upstream.source": "package-source-a", "upstream.package": "external@1"})
	if err != nil || catalog.Install(ctx, "external-skill", "install", artifact) != nil {
		t.Fatal(err)
	}
	_, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "external-skill", ExpectedRevision: 1, Description: "Revised external guidance.", Instructions: []byte("corrected"), Provenance: "observed correction", AuthorID: "doll-1"})
	if err != nil {
		t.Fatal(err)
	}
	document, _ := secureReadNoContext(filepath.Join(catalog.root, "external-skill"), "SKILL.md", catalog.configuration.MaxInstructionBytes)
	metadata, err := parseSkillDocument(document)
	if err != nil || metadata.Metadata["upstream.source"] != "package-source-a" || metadata.Metadata["neondoll.revised_by"] != "doll-1" {
		t.Fatalf("metadata=%+v err=%v", metadata.Metadata, err)
	}
}
