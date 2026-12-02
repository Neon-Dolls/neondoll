package local

import (
	"archive/zip"
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Neon-Dolls/neondoll/Core/Skill"
)

func (catalog *Catalog) Author(ctx context.Context, request skill.AuthorRequest) (skill.Descriptor, error) {
	if catalog == nil || !validSkillName(string(request.ID)) {
		return skill.Descriptor{}, skill.ErrInvalidSkill
	}
	artifact, err := catalog.authoredArtifact(request.ID, 1, request.Description, request.Instructions, request.Files, map[string]string{
		"neondoll.authorship": "doll", "neondoll.author_id": request.AuthorID,
		"neondoll.provenance": request.Provenance, "neondoll.active": "true",
	})
	if err != nil {
		return skill.Descriptor{}, err
	}
	expected := uint64(0)
	if err = catalog.install(ctx, request.ID, "install", artifact, &expected); err != nil {
		return skill.Descriptor{}, err
	}
	return catalog.descriptor(request.ID)
}

func (catalog *Catalog) Revise(ctx context.Context, request skill.ReviseRequest) (skill.Descriptor, error) {
	if catalog == nil || request.ExpectedRevision == 0 || !validAuthoredContent(request.Description, request.Instructions) {
		return skill.Descriptor{}, skill.ErrInvalidSkill
	}
	frontmatter, _, existing, err := catalog.currentPackage(ctx, request.ID, request.ExpectedRevision)
	if err != nil {
		return skill.Descriptor{}, err
	}
	files, err := mergeResources(existing, request.Files, request.RemoveFiles)
	if err != nil {
		return skill.Descriptor{}, err
	}
	metadata := cloneMetadata(frontmatter.Metadata)
	metadata["neondoll.revised_by"] = request.AuthorID
	metadata["neondoll.provenance"] = request.Provenance
	metadata["neondoll.active"] = "true"
	metadata["neondoll.revision"] = strconv.FormatUint(request.ExpectedRevision+1, 10)
	frontmatter.Name, frontmatter.Description, frontmatter.Metadata = string(request.ID), request.Description, metadata
	document, err := renderSkillDocument(frontmatter, request.Instructions)
	if err != nil {
		return skill.Descriptor{}, err
	}
	artifact, err := catalog.archive(document, files)
	if err != nil {
		return skill.Descriptor{}, err
	}
	if err = catalog.install(ctx, request.ID, "update", artifact, &request.ExpectedRevision); err != nil {
		return skill.Descriptor{}, err
	}
	return catalog.descriptor(request.ID)
}

func (catalog *Catalog) Retire(ctx context.Context, request skill.RetireRequest) (skill.Descriptor, error) {
	if catalog == nil || request.ExpectedRevision == 0 {
		return skill.Descriptor{}, skill.ErrInvalidSkill
	}
	metadata, body, files, err := catalog.currentPackage(ctx, request.ID, request.ExpectedRevision)
	if err != nil {
		return skill.Descriptor{}, err
	}
	metadata.Metadata["neondoll.active"] = "false"
	metadata.Metadata["neondoll.retired_by"] = request.AuthorID
	metadata.Metadata["neondoll.retirement_reason"] = request.Reason
	metadata.Metadata["neondoll.revision"] = strconv.FormatUint(request.ExpectedRevision+1, 10)
	document, err := renderSkillDocument(metadata, body)
	if err != nil {
		return skill.Descriptor{}, err
	}
	artifact, err := catalog.archive(document, files)
	if err != nil {
		return skill.Descriptor{}, err
	}
	if err = catalog.install(ctx, request.ID, "update", artifact, &request.ExpectedRevision); err != nil {
		return skill.Descriptor{}, err
	}
	return catalog.descriptor(request.ID)
}

func (catalog *Catalog) authoredArtifact(id skill.ID, revision uint64, description string, instructions []byte, files []skill.File, metadata map[string]string) ([]byte, error) {
	if !validAuthoredContent(description, instructions) {
		return nil, skill.ErrInvalidSkill
	}
	metadata = cloneMetadata(metadata)
	metadata["neondoll.revision"] = strconv.FormatUint(revision, 10)
	document, err := renderSkillDocument(frontmatter{Name: string(id), Description: description, Metadata: metadata}, instructions)
	if err != nil {
		return nil, err
	}
	return catalog.archive(document, files)
}

func validAuthoredContent(description string, instructions []byte) bool {
	return utf8.Valid(instructions) && strings.TrimSpace(string(instructions)) != "" && strings.TrimSpace(description) != ""
}

func (catalog *Catalog) archive(document []byte, files []skill.File) ([]byte, error) {
	if int64(len(document)) > catalog.configuration.MaxInstructionBytes || uint32(len(files)) > catalog.configuration.MaxResources {
		return nil, skill.ErrTransferBounds
	}
	seen := map[string]bool{"SKILL.md": true}
	total := int64(len(document))
	ordered := append([]skill.File(nil), files...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	for _, file := range ordered {
		expected := skill.NewFile(file.Path, file.Data)
		if !skill.SafeRelativePath(file.Path) || file.Path == "SKILL.md" || seen[file.Path] || !strings.EqualFold(file.SHA256, expected.SHA256) {
			return nil, skill.ErrInvalidSkill
		}
		if int64(len(file.Data)) > catalog.configuration.MaxResourceBytes {
			return nil, skill.ErrTransferBounds
		}
		seen[file.Path] = true
		if int64(len(file.Data)) > catalog.configuration.MaxLoadBytes-total {
			return nil, skill.ErrTransferBounds
		}
		total += int64(len(file.Data))
	}
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	write := func(name string, data []byte) error {
		entry, err := writer.Create(name)
		if err == nil {
			_, err = entry.Write(data)
		}
		return err
	}
	if err := write("SKILL.md", document); err != nil {
		return nil, err
	}
	for _, file := range ordered {
		if err := write(file.Path, file.Data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func (catalog *Catalog) currentPackage(ctx context.Context, id skill.ID, expected uint64) (frontmatter, []byte, []skill.File, error) {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	entry, ok := catalog.entries[id]
	if !ok || entry.descriptor.Revision != expected {
		return frontmatter{}, nil, nil, skill.ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return frontmatter{}, nil, nil, err
	}
	instructionLimit := min(catalog.configuration.MaxInstructionBytes, catalog.configuration.MaxLoadBytes)
	document, err := secureRead(ctx, entry.directory, "SKILL.md", instructionLimit)
	if err != nil {
		return frontmatter{}, nil, nil, err
	}
	metadata, body, err := splitSkillDocument(document)
	if err != nil {
		return frontmatter{}, nil, nil, err
	}
	if metadata.Metadata == nil {
		metadata.Metadata = map[string]string{}
	}
	var files []skill.File
	total := int64(len(document))
	err = fs.WalkDir(os.DirFS(entry.directory), ".", func(name string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." || item.IsDir() {
			return nil
		}
		if item.Type()&os.ModeSymlink != 0 || !skill.SafeRelativePath(filepath.ToSlash(name)) {
			return skill.ErrInvalidSkill
		}
		if filepath.ToSlash(name) == "SKILL.md" {
			return nil
		}
		if uint32(len(files)) >= catalog.configuration.MaxResources {
			return skill.ErrTransferBounds
		}
		remaining := catalog.configuration.MaxLoadBytes - total
		if remaining <= 0 {
			return skill.ErrTransferBounds
		}
		limit := min(catalog.configuration.MaxResourceBytes, remaining)
		data, readErr := secureRead(ctx, entry.directory, name, limit)
		if readErr != nil {
			return readErr
		}
		files = append(files, skill.NewFile(filepath.ToSlash(name), data))
		total += int64(len(data))
		return nil
	})
	return metadata, body, files, err
}

func mergeResources(existing, updates []skill.File, removals []string) ([]skill.File, error) {
	merged := make(map[string]skill.File, len(existing)+len(updates))
	for _, file := range existing {
		merged[file.Path] = file
	}
	changed := make(map[string]bool, len(updates))
	for _, file := range updates {
		if !skill.SafeRelativePath(file.Path) || file.Path == "SKILL.md" || changed[file.Path] {
			return nil, skill.ErrInvalidSkill
		}
		changed[file.Path] = true
		merged[file.Path] = file
	}
	removed := make(map[string]bool, len(removals))
	for _, name := range removals {
		if !skill.SafeRelativePath(name) || name == "SKILL.md" || removed[name] || changed[name] {
			return nil, skill.ErrInvalidSkill
		}
		if _, exists := merged[name]; !exists {
			return nil, skill.ErrInvalidSkill
		}
		removed[name] = true
		delete(merged, name)
	}
	result := make([]skill.File, 0, len(merged))
	for _, file := range merged {
		result = append(result, file)
	}
	return result, nil
}

func (catalog *Catalog) descriptor(id skill.ID) (skill.Descriptor, error) {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	entry, ok := catalog.entries[id]
	if !ok {
		return skill.Descriptor{}, skill.ErrNotFound
	}
	return entry.descriptor, nil
}

func cloneMetadata(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for key, value := range source {
		if value != "" {
			result[key] = value
		}
	}
	return result
}
