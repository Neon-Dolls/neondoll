package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	config "github.com/Neon-Dolls/neondoll/Core/Config"
	memoryruntime "github.com/Neon-Dolls/neondoll/Core/Memory/Runtime"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	persistence "github.com/Neon-Dolls/neondoll/Core/Persistence"
	skill "github.com/Neon-Dolls/neondoll/Core/Skill"
	local "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	dollcard "github.com/Neon-Dolls/neondoll/DollCard"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: neondollcard export|restore|recovery-evidence|recover|status [flags]")
	}
	command := flag.NewFlagSet(args[0], flag.ContinueOnError)
	configPath := command.String("config", "config.json", "Core configuration")
	cardPath := command.String("card", "", ".dollcard path")
	recoveryArtifactPath := command.String("recovery-artifact", "", "independently retained recovery artifact path")
	credentialEnv := command.String("credential-env", "NEONDOLL_PRIMARY_CREDENTIAL", "environment variable containing the current Primary credential")
	recoveryEnv := command.String("recovery-env", "NEONDOLL_DOLLCARD_RECOVERY", "environment variable containing the independently held recovery proof")
	newCredentialEnv := command.String("new-credential-env", "NEONDOLL_NEW_PRIMARY_CREDENTIAL", "environment variable containing the destination credential")
	method := command.String("method", string(peer.CredentialPassphrase), "destination credential method: passphrase or totp")
	evidenceID := command.String("evidence-id", "", "fresh trusted destination authentication evidence ID")
	if err := command.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	dollID := cfg.Core.Profile
	if dollID == "" {
		dollID = "default"
	}
	dbPath := filepath.Join(cfg.Paths.DataDir, "neondoll.db")
	if args[0] == "recovery-evidence" {
		evidence, err := persistence.ListFreshRecoveryEvidence(ctx, dbPath, dollID, time.Now().UTC())
		if err != nil {
			return err
		}
		return writeJSON(evidence)
	}
	storeRaw, err := persistence.NewStore(dbPath)
	if err != nil {
		return err
	}
	defer storeRaw.Close()
	store, ok := storeRaw.(dollcard.FullV2Store)
	if !ok {
		return errors.New("configured persistence does not support full DollCard migration")
	}
	credentialKey, err := peer.LoadOrCreateCredentialKey(filepath.Join(cfg.Paths.SecretsDir, "peer-credentials.key"))
	if err != nil {
		return err
	}
	peerService, err := peer.NewService(storeRaw.(peer.Store), dollID, peer.WithCredentialKey(credentialKey))
	if err != nil {
		return err
	}
	if args[0] == "recover" {
		migration, loadErr := store.LoadFullDollCardMigration(ctx, dollID)
		if loadErr != nil {
			return loadErr
		}
		if migration.Recovery == nil {
			return errors.New("migration has no Primary recovery material")
		}
		if *recoveryArtifactPath == "" || *evidenceID == "" {
			return errors.New("-recovery-artifact and -evidence-id are required")
		}
		artifact, artifactErr := dollcard.ReadMigrationRecoveryArtifact(*recoveryArtifactPath)
		if artifactErr != nil {
			return artifactErr
		}
		_, err = peerService.RecoverDollCardPrimary(ctx, artifact, requiredEnv(*recoveryEnv), *evidenceID, peer.CredentialMethod(*method), requiredEnv(*newCredentialEnv))
		if err != nil {
			return err
		}
		return writeJSON(map[string]any{"status": "active", "doll_id": dollID, "primary_peer_id": migration.Recovery.PrimaryPeerID})
	}
	if args[0] == "status" {
		migration, loadErr := store.LoadFullDollCardMigration(ctx, dollID)
		if loadErr != nil {
			return loadErr
		}
		return writeJSON(migration)
	}
	if *cardPath == "" {
		return errors.New("-card is required")
	}
	provider, err := memoryruntime.OpenActive(ctx, cfg.Memory, dollID, memoryruntime.Options{SecretsRoot: cfg.Paths.SecretsDir, DataRoot: cfg.Paths.DataDir})
	if err != nil {
		return err
	}
	if provider == nil {
		return errors.New("a configured Memory Provider is required")
	}
	defer provider.Close()
	if !cfg.Skills.Enabled() {
		return errors.New("the native Skill catalog must be configured for full migration")
	}
	catalog, err := local.Open(cfg.Skills, local.Options{DataRoot: cfg.Paths.DataDir, Availability: skill.AvailabilityFunc(func(skill.Dependency) bool { return false })})
	if err != nil {
		return err
	}
	switch args[0] {
	case "export":
		if *recoveryArtifactPath == "" {
			return errors.New("-recovery-artifact is required")
		}
		proof := requiredEnv(*recoveryEnv)
		recovery, createErr := peerService.CreateDollCardRecovery(ctx, requiredEnv(*credentialEnv), proof)
		if createErr != nil {
			return createErr
		}
		report, exportErr := dollcard.ExportFullV2FileWithRecovery(ctx, *cardPath, dollID, store, provider, catalog, recovery, dollcard.DefaultFullV2Bounds())
		if exportErr != nil {
			return exportErr
		}
		artifact, artifactErr := dollcard.MigrationRecoveryArtifactForFile(*cardPath, recovery, proof, dollcard.DefaultFullV2Bounds())
		if artifactErr != nil {
			return artifactErr
		}
		if artifactErr = dollcard.WriteMigrationRecoveryArtifact(*recoveryArtifactPath, artifact); artifactErr != nil {
			return artifactErr
		}
		return writeJSON(report)
	case "restore":
		if *recoveryArtifactPath == "" {
			return errors.New("-recovery-artifact is required for an authenticated migration restore")
		}
		artifact, artifactErr := dollcard.ReadMigrationRecoveryArtifact(*recoveryArtifactPath)
		if artifactErr != nil {
			return artifactErr
		}
		card, openErr := os.Open(*cardPath)
		if openErr != nil {
			return openErr
		}
		info, statErr := card.Stat()
		if statErr != nil {
			_ = card.Close()
			return statErr
		}
		archive, inspectErr := dollcard.ReadArchive(card, info.Size(), dollcard.DefaultImportBounds())
		_ = card.Close()
		if inspectErr != nil {
			return inspectErr
		}
		if archive.Index == nil || archive.Index.DollID != dollID {
			return errors.New("archive Doll ID does not match destination configuration")
		}
		report, restoreErr := dollcard.RestoreAuthenticatedMigrationV2File(ctx, *cardPath, store, provider, catalog, dollcard.DefaultFullV2Bounds(), artifact, requiredEnv(*recoveryEnv))
		if restoreErr != nil {
			return restoreErr
		}
		return writeJSON(report)
	default:
		return errors.New("usage: neondollcard export|restore|recovery-evidence|recover|status [flags]")
	}
}

func requiredEnv(name string) string {
	value := os.Getenv(name)
	if value == "" {
		return ""
	}
	return value
}
func writeJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
