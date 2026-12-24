package dollcard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	local "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
)

// ExportFullV2File publishes a complete .dollcard atomically. A failed export
// never replaces an existing backup with a partial ZIP.
func ExportFullV2File(ctx context.Context, path, dollID string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, bounds FullV2Bounds) (FullV2ExportReport, error) {
	var report FullV2ExportReport
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".dollcard-export-*")
	if err != nil {
		return report, err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err = temporary.Chmod(0o600); err == nil {
		report, err = EncodeFullV2(ctx, dollID, store, provider, catalog, temporary, bounds)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return report, err
	}
	if err = os.Rename(temporaryName, path); err != nil {
		return report, fmt.Errorf("publish DollCard: %w", err)
	}
	return report, nil
}

func RestoreFullV2File(ctx context.Context, path string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, bounds FullV2Bounds) (FullV2RestoreReport, error) {
	file, err := os.Open(path)
	if err != nil {
		return FullV2RestoreReport{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return FullV2RestoreReport{}, err
	}
	archive, err := ReadArchive(file, info.Size(), bounds.Archive)
	if err != nil {
		return FullV2RestoreReport{}, err
	}
	return RestoreFullV2(ctx, archive, store, provider, catalog, bounds)
}
