package dollcard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	local "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
)

// MigrationRecoveryArtifactForFile binds independently retained recovery
// material to the canonical validated contents of one exact DollCard.
func MigrationRecoveryArtifactForFile(path string, recovery peer.MigrationRecovery, proof string, bounds FullV2Bounds) (peer.MigrationRecoveryArtifact, error) {
	file, err := os.Open(path)
	if err != nil {
		return peer.MigrationRecoveryArtifact{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return peer.MigrationRecoveryArtifact{}, err
	}
	archive, err := ReadArchive(file, info.Size(), bounds.Archive)
	if err != nil {
		return peer.MigrationRecoveryArtifact{}, err
	}
	archiveID, err := stateMemoryRestoreID(archive)
	if err != nil {
		return peer.MigrationRecoveryArtifact{}, err
	}
	return peer.BindMigrationRecoveryArtifact(recovery, archiveID, proof)
}

func WriteMigrationRecoveryArtifact(path string, artifact peer.MigrationRecoveryArtifact) error {
	if artifact.Validate() != nil {
		return ErrInvalidArchive
	}
	data, err := json.MarshalIndent(artifact, "", "  ")
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".dollcard-recovery-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err = temporary.Chmod(0o600); err == nil {
		_, err = temporary.Write(data)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

func ReadMigrationRecoveryArtifact(path string) (peer.MigrationRecoveryArtifact, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return peer.MigrationRecoveryArtifact{}, err
	}
	var artifact peer.MigrationRecoveryArtifact
	if len(data) > 64*1024 || json.Unmarshal(data, &artifact) != nil || artifact.Validate() != nil {
		return peer.MigrationRecoveryArtifact{}, ErrInvalidArchive
	}
	return artifact, nil
}

// ExportFullV2File publishes a complete .dollcard atomically. A failed export
// never replaces an existing backup with a partial ZIP.
func ExportFullV2File(ctx context.Context, path, dollID string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, bounds FullV2Bounds) (FullV2ExportReport, error) {
	return exportFullV2File(ctx, path, dollID, store, provider, catalog, nil, bounds)
}

func ExportFullV2FileWithRecovery(ctx context.Context, path, dollID string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, recovery peer.MigrationRecovery, bounds FullV2Bounds) (FullV2ExportReport, error) {
	if recovery.Validate() != nil {
		return FullV2ExportReport{}, ErrInvalidArchive
	}
	return exportFullV2File(ctx, path, dollID, store, provider, catalog, &recovery, bounds)
}

func exportFullV2File(ctx context.Context, path, dollID string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, recovery *peer.MigrationRecovery, bounds FullV2Bounds) (FullV2ExportReport, error) {
	var report FullV2ExportReport
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".dollcard-export-*")
	if err != nil {
		return report, err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err = temporary.Chmod(0o600); err == nil {
		if recovery == nil {
			report, err = EncodeFullV2(ctx, dollID, store, provider, catalog, temporary, bounds)
		} else {
			report, err = EncodeFullV2WithRecovery(ctx, dollID, store, provider, catalog, *recovery, temporary, bounds)
		}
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
	return restoreFullV2File(ctx, path, store, provider, catalog, bounds, nil, "")
}

// RestoreAuthenticatedMigrationV2File authenticates the exact validated ZIP
// with independently retained recovery material before the first destination
// write. It is the production full-migration entry point; RestoreFullV2File is
// retained for explicitly untrusted/template and test composition.
func RestoreAuthenticatedMigrationV2File(ctx context.Context, path string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, bounds FullV2Bounds, artifact peer.MigrationRecoveryArtifact, proof string) (FullV2RestoreReport, error) {
	return restoreFullV2File(ctx, path, store, provider, catalog, bounds, &artifact, proof)
}

func restoreFullV2File(ctx context.Context, path string, store FullV2Store, provider memory.Provider, catalog *local.Catalog, bounds FullV2Bounds, artifact *peer.MigrationRecoveryArtifact, proof string) (FullV2RestoreReport, error) {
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
	if artifact != nil {
		extensions, decodeErr := decodeExtensionsV2(archive)
		if decodeErr != nil {
			return FullV2RestoreReport{}, decodeErr
		}
		recovery, recoveryErr := recoveryFromExtensions(extensions)
		if recoveryErr != nil || recovery == nil {
			return FullV2RestoreReport{}, ErrInvalidArchive
		}
		archiveID, idErr := stateMemoryRestoreID(archive)
		if idErr != nil || !artifact.Verify(*recovery, archiveID, proof) {
			return FullV2RestoreReport{}, ErrInvalidArchive
		}
	}
	return RestoreFullV2(ctx, archive, store, provider, catalog, bounds)
}
