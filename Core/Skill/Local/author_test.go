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
	artifact, err := catalog.authoredArtifact("external-skill", 1, "Externally acquired guidance.", []byte("original"), []skill.File{skill.NewFile("assets/upstream.bin", []byte{4, 5, 6})}, map[string]string{"upstream.source": "package-source-a", "upstream.package": "external@1"})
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
	loaded, err := catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "external-skill", Revision: 2}, Resources: []string{"assets/upstream.bin"}})
	if err != nil || !bytes.Equal(loaded.Resources[0].Data, []byte{4, 5, 6}) {
		t.Fatalf("acquired resource was not preserved: %+v err=%v", loaded.Resources, err)
	}
}

func TestRevisionResourcePatchPreservesUntouchedFiles(t *testing.T) {
	ctx := context.Background()
	catalog, _, _ := authoringCatalog(t)
	binary := []byte{0, 0xff, 1, 0x80}
	_, err := catalog.Author(ctx, skill.AuthorRequest{ID: "resource-skill", Description: "Resources.", Instructions: []byte("original"), Files: []skill.File{
		skill.NewFile("references/keep.md", []byte("keep")), skill.NewFile("references/change.md", []byte("old")), skill.NewFile("assets/data.bin", binary),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "resource-skill", ExpectedRevision: 1, Description: "Resources.", Instructions: []byte("instructions only")}); err != nil {
		t.Fatal(err)
	}
	loaded, err := catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "resource-skill", Revision: 2}, Resources: []string{"references/keep.md", "references/change.md", "assets/data.bin"}})
	if err != nil || string(loaded.Resources[0].Data) != "keep" || string(loaded.Resources[1].Data) != "old" || !bytes.Equal(loaded.Resources[2].Data, binary) {
		t.Fatalf("preserved resources=%+v err=%v", loaded.Resources, err)
	}
	if _, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "resource-skill", ExpectedRevision: 2, Description: "Resources.", Instructions: []byte("patched"), Files: []skill.File{skill.NewFile("references/change.md", []byte("new")), skill.NewFile("references/added.md", []byte("added"))}, RemoveFiles: []string{"references/keep.md"}}); err != nil {
		t.Fatal(err)
	}
	loaded, err = catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "resource-skill", Revision: 3}, Resources: []string{"references/change.md", "references/added.md", "assets/data.bin"}})
	if err != nil || string(loaded.Resources[0].Data) != "new" || string(loaded.Resources[1].Data) != "added" || !bytes.Equal(loaded.Resources[2].Data, binary) {
		t.Fatalf("patched resources=%+v err=%v", loaded.Resources, err)
	}
	if _, err = catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "resource-skill", Revision: 3}, Resources: []string{"references/keep.md"}}); !errors.Is(err, skill.ErrNotFound) {
		t.Fatalf("removed resource error=%v", err)
	}
	if _, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "resource-skill", ExpectedRevision: 2, Description: "Resources.", Instructions: []byte("stale"), Files: []skill.File{skill.NewFile("assets/data.bin", []byte("stale"))}}); !errors.Is(err, skill.ErrConflict) {
		t.Fatalf("stale resource revision error=%v", err)
	}
	for _, request := range []skill.ReviseRequest{
		{ID: "resource-skill", ExpectedRevision: 3, Description: "Resources.", Instructions: []byte("bad"), Files: []skill.File{skill.NewFile("x", []byte("x"))}, RemoveFiles: []string{"x"}},
		{ID: "resource-skill", ExpectedRevision: 3, Description: "Resources.", Instructions: []byte("bad"), RemoveFiles: []string{"../escape"}},
	} {
		if _, err = catalog.Revise(ctx, request); !errors.Is(err, skill.ErrInvalidSkill) {
			t.Fatalf("conflicting revision error=%v", err)
		}
	}
	loaded, err = catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "resource-skill", Revision: 3}, Resources: []string{"assets/data.bin"}})
	if err != nil || !bytes.Equal(loaded.Resources[0].Data, binary) {
		t.Fatalf("failed patch changed active Skill: %+v %v", loaded, err)
	}
}

func TestCurrentPackageEnforcesTraversalBounds(t *testing.T) {
	ctx := context.Background()
	catalog, configuration, _ := authoringCatalog(t)
	_, err := catalog.Author(ctx, skill.AuthorRequest{ID: "bounded-skill", Description: "Bounds.", Instructions: []byte("instructions"), Files: []skill.File{skill.NewFile("a", []byte("1234")), skill.NewFile("b", []byte("5678"))}})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		configure func()
	}{
		{"count", func() { catalog.configuration.MaxResources = 1 }},
		{"individual", func() { catalog.configuration.MaxResourceBytes = 3 }},
		{"aggregate", func() { catalog.configuration.MaxLoadBytes = int64(len("instructions") + 6) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			catalog.configuration = configuration
			test.configure()
			_, got := catalog.Retire(ctx, skill.RetireRequest{ID: "bounded-skill", ExpectedRevision: 1})
			if !errors.Is(got, skill.ErrTransferBounds) {
				t.Fatalf("error=%v", got)
			}
			catalog.configuration = configuration
			if _, got = catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "bounded-skill", Revision: 1}, Resources: []string{"a", "b"}}); got != nil {
				t.Fatalf("previous Skill changed: %v", got)
			}
		})
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = catalog.Retire(cancelled, skill.RetireRequest{ID: "bounded-skill", ExpectedRevision: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error=%v", err)
	}
	if _, err = catalog.Revise(ctx, skill.ReviseRequest{ID: "bounded-skill", ExpectedRevision: 1, Description: "Bounds.", Instructions: []byte("valid revision")}); err != nil {
		t.Fatal(err)
	}
}
