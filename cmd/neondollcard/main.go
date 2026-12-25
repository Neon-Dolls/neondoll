package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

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
		return errors.New("usage: neondollcard export|restore|recover|status [flags]")
	}
	command := flag.NewFlagSet(args[0], flag.ContinueOnError)
	configPath := command.String("config", "config.json", "Core configuration")
	cardPath := command.String("card", "", ".dollcard path")
	credentialEnv := command.String("credential-env", "NEONDOLL_PRIMARY_CREDENTIAL", "environment variable containing the current Primary credential")
	recoveryEnv := command.String("recovery-env", "NEONDOLL_DOLLCARD_RECOVERY", "environment variable containing the independently held recovery proof")
	newCredentialEnv := command.String("new-credential-env", "NEONDOLL_NEW_PRIMARY_CREDENTIAL", "environment variable containing the destination credential")
	method := command.String("method", string(peer.CredentialPassphrase), "destination credential method: passphrase or totp")
	binding := command.Int("binding", 0, "exported Primary binding index to recover")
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
	storeRaw, err := persistence.NewStore(filepath.Join(cfg.Paths.DataDir, "neondoll.db"))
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
		_, err = peerService.RecoverDollCardPrimary(ctx, *migration.Recovery, requiredEnv(*recoveryEnv), *binding, peer.CredentialMethod(*method), requiredEnv(*newCredentialEnv))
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
		recovery, createErr := peerService.CreateDollCardRecovery(ctx, requiredEnv(*credentialEnv), requiredEnv(*recoveryEnv))
		if createErr != nil {
			return createErr
		}
		report, exportErr := dollcard.ExportFullV2FileWithRecovery(ctx, *cardPath, dollID, store, provider, catalog, recovery, dollcard.DefaultFullV2Bounds())
		if exportErr != nil {
			return exportErr
		}
		return writeJSON(report)
	case "restore":
		report, restoreErr := dollcard.RestoreFullV2File(ctx, *cardPath, store, provider, catalog, dollcard.DefaultFullV2Bounds())
		if restoreErr != nil {
			return restoreErr
		}
		return writeJSON(report)
	default:
		return errors.New("usage: neondollcard export|restore|recover|status [flags]")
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
