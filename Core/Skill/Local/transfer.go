package local

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"

	"github.com/Neon-Dolls/neondoll/Core/Skill"
)

// ExportPackages returns exact portable bytes for every installed Skill,
// including dormant and retired entries.
func (catalog *Catalog) ExportPackages(ctx context.Context) ([]skill.Package, error) {
	if catalog == nil {
		return nil, skill.ErrInvalidSkill
	}
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	packages := make([]skill.Package, 0, len(catalog.ordered))
	for _, id := range catalog.ordered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current := catalog.entries[id]
		files, err := exactPackageFiles(ctx, current.directory, catalog.configuration)
		if err != nil {
			return nil, err
		}
		packages = append(packages, skill.Package{Descriptor: current.descriptor, Files: files})
	}
	return packages, skill.ValidatePackages(packages, catalog.transferBounds())
}

func exactPackageFiles(ctx context.Context, directory string, configuration skill.Configuration) ([]skill.File, error) {
	var files []skill.File
	var total int64
	err := fs.WalkDir(os.DirFS(directory), ".", func(name string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." || item.IsDir() {
			return nil
		}
		portable := filepath.ToSlash(name)
		if item.Type()&os.ModeSymlink != 0 || !skill.SafeRelativePath(portable) || uint32(len(files)) >= configuration.MaxResources+1 {
			return skill.ErrInvalidSkill
		}
		limit := configuration.MaxResourceBytes
		if portable == "SKILL.md" {
			limit = configuration.MaxInstructionBytes
		}
		if limit > configuration.MaxLoadBytes-total {
			limit = configuration.MaxLoadBytes - total
		}
		if limit <= 0 {
			return skill.ErrTransferBounds
		}
		data, err := secureRead(ctx, directory, name, limit)
		if err != nil {
			return err
		}
		total += int64(len(data))
		files = append(files, skill.NewFile(portable, data))
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, err
}

// RestorePackages validates the complete set before atomically publishing it
// to this catalog. Conflicts never replace an existing installation.
func (catalog *Catalog) RestorePackages(ctx context.Context, packages []skill.Package) (map[skill.ID]skill.InstalledState, error) {
	if catalog == nil {
		return nil, skill.ErrInvalidSkill
	}
	if err := skill.ValidatePackages(packages, catalog.transferBounds()); err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(filepath.Dir(catalog.root), ".skill-restore-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	for _, item := range packages {
		if item.Descriptor.Directory != string(item.Descriptor.ID) {
			return nil, skill.ErrInvalidSkill
		}
		directory := filepath.Join(staging, item.Descriptor.Directory)
		if err = os.Mkdir(directory, 0o700); err != nil {
			return nil, err
		}
		for _, file := range item.Files {
			target := filepath.Join(directory, filepath.FromSlash(file.Path))
			if err = os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return nil, err
			}
			if err = os.WriteFile(target, file.Data, 0o600); err != nil {
				return nil, err
			}
		}
		loaded, inspectErr := inspectDirectory(staging, item.Descriptor.Directory, catalog.configuration, catalog.availability)
		if inspectErr != nil || !reflect.DeepEqual(loaded.descriptor, item.Descriptor) {
			return nil, skill.ErrInvalidSkill
		}
	}

	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	for _, item := range packages {
		if _, exists := catalog.entries[item.Descriptor.ID]; exists {
			return nil, skill.ErrConflict
		}
		if _, statErr := os.Stat(filepath.Join(catalog.root, item.Descriptor.Directory)); statErr == nil {
			return nil, skill.ErrConflict
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	if catalog.beforeCommit != nil {
		if err = catalog.beforeCommit(); err != nil {
			return nil, err
		}
	}
	var published []string
	rollback := func() {
		for _, path := range published {
			_ = os.RemoveAll(path)
		}
	}
	for _, item := range packages {
		destination := filepath.Join(catalog.root, item.Descriptor.Directory)
		if err = os.Rename(filepath.Join(staging, item.Descriptor.Directory), destination); err != nil {
			rollback()
			return nil, err
		}
		published = append(published, destination)
	}
	configuration := catalog.configuration
	configuration.Directory = catalog.root
	refreshed, err := Open(configuration, Options{Availability: catalog.availability})
	if err != nil {
		rollback()
		return nil, err
	}
	catalog.entries, catalog.ordered = refreshed.entries, refreshed.ordered
	states := make(map[skill.ID]skill.InstalledState, len(packages))
	for _, item := range packages {
		states[item.Descriptor.ID] = catalog.entries[item.Descriptor.ID].state
	}
	return states, nil
}

func (catalog *Catalog) transferBounds() skill.TransferBounds {
	return skill.TransferBounds{MaxSkills: uint64(catalog.configuration.MaxSkills), MaxFiles: uint64(catalog.configuration.MaxSkills) * uint64(catalog.configuration.MaxResources+1), MaxBytes: uint64(catalog.configuration.MaxSkills) * uint64(catalog.configuration.MaxLoadBytes)}
}
