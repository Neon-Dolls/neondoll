package acceptance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	communication "github.com/Neon-Dolls/neondoll/Core/Communication"
	"github.com/Neon-Dolls/neondoll/Core/Config"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	extension "github.com/Neon-Dolls/neondoll/Core/Extension"
	externalidentity "github.com/Neon-Dolls/neondoll/Core/ExternalIdentity"
	"github.com/Neon-Dolls/neondoll/Core/Gateway"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Interaction"
	"github.com/Neon-Dolls/neondoll/Core/Memory"
	memorysqlite "github.com/Neon-Dolls/neondoll/Core/Memory/SQLite"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
	coreruntime "github.com/Neon-Dolls/neondoll/Core/Runtime"
	"github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/DollCard"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
	"github.com/Neon-Dolls/neondoll/test/peerfixture"
)

const (
	ScenarioConversation            = "conversation"
	ScenarioAuthorizedExecution     = "authorized-execution"
	ScenarioAutonomousCommunication = "autonomous-communication"
	ScenarioDollCardMigration       = "dollcard-full-migration"
)

func Core5Profile() Profile {
	return Profile{Name: "core5", Scenarios: []Scenario{
		{ID: ScenarioConversation, Description: "trusted Gateway conversation reaches a correlated Interaction Session", Participants: []Participant{
			{Kind: "core", Mode: "real", Boundary: "production in-process runtime services"},
			{Kind: "gateway", Mode: "simulated", Boundary: "production Gateway.Adapter and Gateway.Ingress"},
			{Kind: "inference", Mode: "simulated", Boundary: "production inference.Provider"},
		}, Run: runConversation},
		{ID: ScenarioAuthorizedExecution, Description: "authorized cognition tool call executes through Body Guard", Participants: []Participant{
			{Kind: "core", Mode: "real", Boundary: "production CognitiveExecution, ToolExecutor, Registry, and Guard"},
			{Kind: "body", Mode: "simulated", Boundary: "production Body interface"},
			{Kind: "inference", Mode: "simulated", Boundary: "production inference.Provider"},
		}, Run: runAuthorizedExecution},
		{ID: ScenarioAutonomousCommunication, Description: "Pulse cognition discovers a trusted peer and emits a durable Gateway Session event", Participants: []Participant{
			{Kind: "core", Mode: "real", Boundary: "production Pulse/DollMind, communication, SessionEvent, and Gateway runtime"},
			{Kind: "gateway", Mode: "simulated", Boundary: "production Gateway.Adapter and Gateway.Ingress"},
			{Kind: "inference", Mode: "simulated", Boundary: "production inference.Provider"},
		}, Run: runAutonomousCommunication},
		{ID: ScenarioDollCardMigration, Description: "a complete Doll migrates between independent Core installations, recovers its Primary offline, restarts, and begins a fresh chat", Participants: []Participant{
			{Kind: "source-core", Mode: "real", Boundary: "production SQLite, Memory, Skill, Peer, authority, and DollCard export"},
			{Kind: "destination-core", Mode: "real", Boundary: "production DollCard restore, migration gate, recovery, restart, and Interaction"},
			{Kind: "gateway", Mode: "simulated", Boundary: "production authenticated Gateway ingress after source shutdown"},
			{Kind: "inference", Mode: "simulated", Boundary: "production Interaction execution with deterministic inference"},
		}, Run: runDollCardFullMigration},
	}}
}

func runDollCardFullMigration(ctx context.Context) error {
	root, err := os.MkdirTemp("", "neondoll-acceptance-dollcard-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	const dollID = "acceptance-migrated-doll"
	const sourcePassphrase = "acceptance source primary credential"
	const recoveryProof = "independently retained acceptance recovery proof"
	const destinationPassphrase = "acceptance destination primary credential"
	repository, err := os.Getwd()
	if err != nil {
		return err
	}
	if filepath.Base(repository) == "acceptance" {
		repository = filepath.Dir(repository)
	}
	binDir := filepath.Join(root, "bin")
	if err = os.MkdirAll(binDir, 0o700); err != nil {
		return err
	}
	cardBinary, daemonBinary := filepath.Join(binDir, "neondollcard"), filepath.Join(binDir, "neondolld")
	for _, target := range []struct{ output, pkg string }{{cardBinary, "./cmd/neondollcard"}, {daemonBinary, "./cmd/neondolld"}} {
		command := exec.CommandContext(ctx, "go", "build", "-o", target.output, target.pkg)
		command.Dir = repository
		if data, buildErr := command.CombinedOutput(); buildErr != nil {
			return fmt.Errorf("build %s: %v: %s", target.pkg, buildErr, data)
		}
	}
	if err = os.MkdirAll(filepath.Join(root, "source"), 0o700); err != nil {
		return err
	}

	sourceRaw, err := persistence.NewStore(filepath.Join(root, "source", "neondoll.db"))
	if err != nil {
		return err
	}
	source := sourceRaw.(dollcard.FullV2Store)
	state := dollstate.NewDollState()
	state.Identity = dollstate.Identity{DollID: dollID, CanonicalName: "Migrating Acceptance Doll"}
	state.Soul = dollstate.Soul{Revision: 1, Content: "Remain continuous across installations."}
	state.Secrets.Items = []dollstate.SecretItem{{Key: "known-code", Value: "portable-secret", Source: "doll"}}
	state.Intentions.Items = []dollstate.IntentionItem{{ID: "unfinished", Subject: "review a consequential source action", WakeTime: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), State: dollstate.IntentionStatePending}}
	if err = source.SaveDoll(ctx, &state); err != nil {
		return err
	}
	sourceMemory, err := memorysqlite.Open(memorysqlite.Config{Path: filepath.Join(root, "source", "memory.sqlite"), DollID: dollID})
	if err != nil {
		return err
	}
	record := memory.Record{SchemaVersion: memory.SchemaVersion, ID: "migration-memory", Revision: 1, CreatedAt: time.Now().UTC(), Source: memory.Source{Type: "interaction", Ref: "migration-source"}, Content: memory.Content{MediaType: "text/plain", Transport: memory.TransportInline, Data: json.RawMessage(`"remembered before migration"`)}, Metadata: memory.Metadata{Kind: "experience", Subject: "migration"}}
	if result, rememberErr := sourceMemory.Remember(ctx, memory.RememberRequest{Record: record}); rememberErr != nil || result.Outcome != memory.RememberStored {
		return fmt.Errorf("source Memory: result=%+v err=%v", result, rememberErr)
	}
	sourceSkillsPath := filepath.Join(root, "source", "skills")
	if err = writeAcceptanceSkill(sourceSkillsPath); err != nil {
		return err
	}
	sourcePeers, err := peer.NewService(sourceRaw.(peer.Store), dollID, peer.WithCredentialKey([]byte("01234567890123456789012345678901")))
	if err != nil {
		return err
	}
	evidence, err := sourcePeers.ObserveGateway(ctx, "migration-gateway", "acceptance", "primary-account", time.Now().UTC())
	if err != nil {
		return err
	}
	bootstrap, err := sourcePeers.BootstrapPrimary(ctx, peer.BootstrapPrimaryRequest{EvidenceID: evidence.EvidenceID, DisplayName: "Original Primary", Passphrase: sourcePassphrase, Provenance: "core-acceptance"})
	if err != nil {
		return err
	}
	resolution, err := sourcePeers.ResolveEvidenceID(ctx, evidence.EvidenceID)
	if err != nil || resolution.Binding == nil {
		return fmt.Errorf("source Primary resolution: %+v %v", resolution, err)
	}
	attribution := peer.NewInteractionAttribution(evidence)
	attribution.SetInitialRecognized(bootstrap.PeerID, resolution.Binding.BindingID)
	authorityCtx := peer.WithInteractionAttribution(ctx, attribution)
	action := peer.ActionScope{Capability: "acceptance.echo", Operation: "echo"}
	if _, err = sourcePeers.IssuePrimaryAuthorityAuthenticated(authorityCtx, peer.PrimaryAuthorityRequest{Effect: peer.EffectProhibit, Action: action}); err != nil {
		return err
	}
	cardPath := filepath.Join(root, "migration.dollcard")
	sourceConfigPath := filepath.Join(root, "source", "config.json")
	if err = config.Save(sourceConfigPath, acceptanceMigrationConfig(dollID, filepath.Join(root, "source"), sourceSkillsPath)); err != nil {
		return err
	}
	artifactPath := filepath.Join(root, "migration.recovery.json")
	if output, commandErr := acceptanceCommand(ctx, repository, []string{"NEONDOLL_PRIMARY_CREDENTIAL=" + sourcePassphrase, "NEONDOLL_DOLLCARD_RECOVERY=" + recoveryProof}, cardBinary, "export", "-config", sourceConfigPath, "-card", cardPath, "-recovery-artifact", artifactPath); commandErr != nil {
		return fmt.Errorf("production export: %v: %s", commandErr, output)
	}
	recoveryArtifact, err := dollcard.ReadMigrationRecoveryArtifact(artifactPath)
	if err != nil {
		return err
	}
	if err = sourceMemory.Close(); err != nil {
		return err
	}
	if err = sourceRaw.Close(); err != nil {
		return err
	}

	destinationPath := filepath.Join(root, "destination", "neondoll.db")
	if err = os.MkdirAll(filepath.Dir(destinationPath), 0o700); err != nil {
		return err
	}
	destinationRaw, err := persistence.NewStore(destinationPath)
	if err != nil {
		return err
	}
	destinationMemoryPath := filepath.Join(root, "destination", "memory.sqlite")
	destinationMemory, err := memorysqlite.Open(memorysqlite.Config{Path: destinationMemoryPath, DollID: dollID})
	if err != nil {
		return err
	}
	destinationSkillsPath := filepath.Join(root, "destination", "skills")
	if err = os.MkdirAll(destinationSkillsPath, 0o700); err != nil {
		return err
	}
	destinationSkills, err := skilllocal.Open(acceptanceSkillConfiguration(destinationSkillsPath), skilllocal.Options{})
	if err != nil {
		return err
	}
	_ = destinationSkills
	destinationConfigPath := filepath.Join(root, "destination", "config.json")
	destinationConfig := acceptanceMigrationConfig(dollID, filepath.Join(root, "destination"), destinationSkillsPath)
	gatewayArtifactPath := filepath.Join(repository, "Core", "Extension", "testdata", "gateway.wasm")
	gatewayArtifact, readErr := os.ReadFile(gatewayArtifactPath)
	if readErr != nil {
		return readErr
	}
	if writeErr := os.WriteFile(filepath.Join(root, "destination", "gateway.wasm"), gatewayArtifact, 0o600); writeErr != nil {
		return writeErr
	}
	gatewayDigest := sha256.Sum256(gatewayArtifact)
	destinationConfig.Extensions = []config.ExtensionManifest{{Version: 1, ExtensionID: "acceptance-recovery", InstanceID: "destination-migration-gateway", Contract: "gateway", ABI: 2, Enabled: true, Artifact: config.ExtensionArtifact{Path: "gateway.wasm", SHA256: fmt.Sprintf("%x", gatewayDigest)}, Configuration: json.RawMessage(`{"version":1}`), Gateway: &config.ExtensionGateway{Platform: "acceptance", DollID: dollID, ConversationPrefix: "synthetic/chat/"}}}
	if err = config.Save(destinationConfigPath, destinationConfig); err != nil {
		return err
	}
	if err = destinationMemory.Close(); err != nil {
		return err
	}
	if err = destinationRaw.Close(); err != nil {
		return err
	}
	tamperedArtifactPath := filepath.Join(root, "tampered.recovery.json")
	tampered := recoveryArtifact
	tampered.ArchiveID = "tampered-archive"
	if err = dollcard.WriteMigrationRecoveryArtifact(tamperedArtifactPath, tampered); err != nil {
		return err
	}
	if _, commandErr := acceptanceCommand(ctx, repository, []string{"NEONDOLL_DOLLCARD_RECOVERY=" + recoveryProof}, cardBinary, "restore", "-config", destinationConfigPath, "-card", cardPath, "-recovery-artifact", tamperedArtifactPath); commandErr == nil {
		return errors.New("tampered recovery material authenticated the migration archive")
	}
	if output, commandErr := acceptanceCommand(ctx, repository, []string{"NEONDOLL_DOLLCARD_RECOVERY=" + recoveryProof}, cardBinary, "restore", "-config", destinationConfigPath, "-card", cardPath, "-recovery-artifact", artifactPath); commandErr != nil {
		return fmt.Errorf("production restore: %v: %s", commandErr, output)
	}
	// Production daemon remains available only as an authenticated recovery
	// ingress. It must not start normal cognition or bootstrap.
	startupCtx, cancelStartup := context.WithTimeout(ctx, 3*time.Second)
	output, commandErr := acceptanceCommand(startupCtx, filepath.Dir(destinationConfigPath), []string{"NEONDOLL_DOLLCARD_RECOVERY_ARTIFACT=" + artifactPath}, daemonBinary)
	startupTimedOut := errors.Is(startupCtx.Err(), context.DeadlineExceeded)
	cancelStartup()
	if !startupTimedOut || !bytes.Contains(output, []byte("recovery-only Gateway active")) {
		return fmt.Errorf("daemon did not enter recovery-only mode: %v: %s", commandErr, output)
	}
	discover := func() (peer.TransportEvidence, error) {
		output, err := acceptanceCommand(ctx, repository, nil, cardBinary, "recovery-evidence", "-config", destinationConfigPath)
		var observations []peer.TransportEvidence
		if err != nil || json.Unmarshal(output, &observations) != nil || len(observations) != 1 {
			return peer.TransportEvidence{}, fmt.Errorf("discover recovery evidence: %v: %s", err, output)
		}
		observation := observations[0]
		if observation.EvidenceID == "" || observation.GatewayInstance != "destination-migration-gateway" ||
			observation.AccountNamespace != "acceptance" || observation.AccountSubject != "9" || observation.FreshUntil == nil {
			return peer.TransportEvidence{}, errors.New("unexpected recovery evidence account")
		}
		return observation, nil
	}
	firstObservation, err := discover()
	if err != nil {
		return err
	}
	destinationEvidenceID := firstObservation.EvidenceID
	// Recreate the disk state immediately after the observation committed but
	// before the adapter wrote its accepted marker or removed the pending item.
	stateRoot := filepath.Join(root, "destination", "extensions", "state")
	statePath := filepath.Join(stateRoot, "destination-migration-gateway.json")
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		return err
	}
	var durableState map[string][]byte
	if err = json.Unmarshal(rawState, &durableState); err != nil {
		return err
	}
	delete(durableState, "gateway/inbound-accepted/1")
	durableState["gateway/pending-inbound"] = []byte(`[{"v":0,"type":"outgoing","payload":{"event_type":"message.incoming","update_id":1,"chat_id":7,"sender_id":9}}]`)
	interruptedState, err := json.Marshal(durableState)
	if err != nil {
		return err
	}
	if err = os.WriteFile(statePath, interruptedState, 0o600); err != nil {
		return err
	}
	restartCtx, cancelRestart := context.WithTimeout(ctx, 2*time.Second)
	restartOutput, restartErr := acceptanceCommand(restartCtx, filepath.Dir(destinationConfigPath), []string{"NEONDOLL_DOLLCARD_RECOVERY_ARTIFACT=" + artifactPath}, daemonBinary)
	restartTimedOut := errors.Is(restartCtx.Err(), context.DeadlineExceeded)
	cancelRestart()
	if !restartTimedOut || !bytes.Contains(restartOutput, []byte("recovery-only Gateway active")) {
		return fmt.Errorf("recovery restart failed: %v: %s", restartErr, restartOutput)
	}
	secondObservation, loadErr := discover()
	if loadErr != nil || !secondObservation.AuthenticatedAt.Equal(firstObservation.AuthenticatedAt) ||
		!secondObservation.FreshUntil.Equal(*firstObservation.FreshUntil) {
		return fmt.Errorf("replayed recovery observation changed: first=%+v second=%+v err=%v", firstObservation, secondObservation, loadErr)
	}
	gatewayState := extension.NewFileStateStore(stateRoot)
	if _, acceptedErr := gatewayState.Get(ctx, "destination-migration-gateway", "gateway/inbound-accepted/1"); acceptedErr != nil {
		return fmt.Errorf("ordinary recovery-mode message was not terminally acknowledged: %w", acceptedErr)
	}
	if pending, pendingErr := gatewayState.Get(ctx, "destination-migration-gateway", "gateway/pending-inbound"); pendingErr != nil || string(pending) != "[]" {
		return fmt.Errorf("recovery Gateway queue remained blocked: %q err=%v", pending, pendingErr)
	}
	if retained, readStateErr := os.ReadFile(filepath.Join(stateRoot, "destination-migration-gateway.json")); readStateErr != nil || bytes.Contains(retained, []byte(recoveryProof)) || bytes.Contains(retained, []byte(destinationPassphrase)) {
		return fmt.Errorf("Gateway retained recovery secret or state unavailable: %v", readStateErr)
	}
	if output, commandErr := acceptanceCommand(ctx, repository, []string{"NEONDOLL_DOLLCARD_RECOVERY=" + recoveryProof, "NEONDOLL_NEW_PRIMARY_CREDENTIAL=" + destinationPassphrase}, cardBinary, "recover", "-config", destinationConfigPath, "-recovery-artifact", artifactPath, "-evidence-id", destinationEvidenceID); commandErr != nil {
		return fmt.Errorf("local offline recovery: %v: %s", commandErr, output)
	}
	if _, commandErr := acceptanceCommand(ctx, repository, []string{"NEONDOLL_DOLLCARD_RECOVERY=" + recoveryProof, "NEONDOLL_NEW_PRIMARY_CREDENTIAL=" + destinationPassphrase}, cardBinary, "recover", "-config", destinationConfigPath, "-recovery-artifact", artifactPath, "-evidence-id", destinationEvidenceID); commandErr == nil {
		return errors.New("replayed local recovery unexpectedly succeeded")
	}
	if retained, readStateErr := os.ReadFile(filepath.Join(stateRoot, "destination-migration-gateway.json")); readStateErr != nil || bytes.Contains(retained, []byte(recoveryProof)) || bytes.Contains(retained, []byte(destinationPassphrase)) {
		return fmt.Errorf("Gateway retained local recovery secret: %v", readStateErr)
	}
	activeCtx, cancelActive := context.WithTimeout(ctx, 2*time.Second)
	activeOutput, activeErr := acceptanceCommand(activeCtx, filepath.Dir(destinationConfigPath), nil, daemonBinary)
	activeTimedOut := errors.Is(activeCtx.Err(), context.DeadlineExceeded)
	cancelActive()
	if !activeTimedOut && !bytes.Contains(activeOutput, []byte(`"message":"Gateway runtime ready"`)) {
		return fmt.Errorf("recovered daemon did not remain operational: %v: %s", activeErr, activeOutput)
	}

	destinationRaw, err = persistence.NewStore(destinationPath)
	if err != nil {
		return err
	}
	defer destinationRaw.Close()
	if err = destinationRaw.(interface {
		RequireDollOperational(context.Context, string) error
	}).RequireDollOperational(ctx, dollID); err != nil {
		return err
	}
	destinationMemory, err = memorysqlite.Open(memorysqlite.Config{Path: destinationMemoryPath, DollID: dollID})
	if err != nil {
		return err
	}
	defer destinationMemory.Close()
	recalled, err := destinationMemory.Recall(ctx, memory.RecallRequest{Query: "remembered", Limit: 5})
	if err != nil || len(recalled.Matches) != 1 {
		return fmt.Errorf("restored Memory=%+v err=%v", recalled, err)
	}
	destinationSkills, err = skilllocal.Open(acceptanceSkillConfiguration(destinationSkillsPath), skilllocal.Options{})
	if err != nil {
		return err
	}
	if _, err = destinationSkills.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "portable-acceptance", Revision: 1}}); err != nil {
		return err
	}
	restoredState, err := destinationRaw.LoadDoll(ctx, dollID)
	if err != nil || len(restoredState.Secrets.Items) != 1 || restoredState.Secrets.Items[0].Value != "portable-secret" || restoredState.Intentions.Items[0].ResumeSafety != dollstate.IntentionResumeRequiresReview {
		return fmt.Errorf("restored state=%+v err=%v", restoredState, err)
	}
	destinationPeers, err := peer.NewService(destinationRaw.(peer.Store), dollID, peer.WithCredentialKey([]byte("abcdefghijklmnopqrstuvwxyzABCDEF")))
	if err != nil {
		return err
	}
	probe, err := destinationPeers.ObserveGateway(ctx, "destination-migration-gateway", "acceptance", "9", time.Now().UTC())
	if err != nil {
		return err
	}
	probeResolution, err := destinationPeers.Resolve(ctx, probe, peer.ScopeConversation, peer.AssuranceAccount)
	if err != nil || probeResolution.Status != peer.ResolutionVerified || probeResolution.PeerID != bootstrap.PeerID {
		bindings, _ := destinationPeers.Bindings(ctx, bootstrap.PeerID)
		return fmt.Errorf("recovered identity resolution=%+v bindings=%+v err=%v", probeResolution, bindings, err)
	}
	authority, err := destinationPeers.ReconcileCurrent(ctx, peer.AuthorityQuery{Action: action})
	if err != nil || (authority.Effect != peer.EffectiveProhibit && authority.Effect != peer.EffectivePendingVerification) {
		return fmt.Errorf("restored authority=%+v err=%v", authority, err)
	}
	pending, err := destinationPeers.PendingImportedAuthority(ctx)
	if err != nil || len(pending) == 0 {
		return fmt.Errorf("pending imported authority=%+v err=%v", pending, err)
	}
	destinationAttribution := peer.NewInteractionAttribution(probe)
	destinationAttribution.SetInitialRecognized(bootstrap.PeerID, probeResolution.Binding.BindingID)
	if err = destinationPeers.ResolveImportedAuthorityAuthenticated(peer.WithInteractionAttribution(ctx, destinationAttribution), pending[0].DecisionID, "dismiss", ""); err != nil {
		return fmt.Errorf("resolve imported authority: %w", err)
	}
	authority, err = destinationPeers.ReconcileCurrent(ctx, peer.AuthorityQuery{Action: action})
	if err != nil || authority.Effect != peer.EffectiveAllow || !authority.DefaultAutonomy {
		return fmt.Errorf("explicit quarantine resolution=%+v err=%v", authority, err)
	}
	resolver, err := externalidentity.NewPeerResolver(destinationPeers)
	if err != nil {
		return err
	}
	services, err := coreruntime.NewServices(ctx, destinationRaw.(session.Store), coreruntime.WithExternalIdentityResolver(resolver), coreruntime.WithPeerIdentityService(destinationPeers))
	if err != nil {
		return err
	}
	provider := &scriptedProvider{responses: []*inference.Response{{Content: "fresh destination response"}}}
	handler := interaction.New(destinationRaw, provider, logger.New(logger.ErrorLevel, io.Discard), interaction.WithModelConfiguration(acceptanceModel()))
	router, err := services.InteractionRouter(handler)
	if err != nil {
		return err
	}
	primaryAuthority, err := peerfixture.PrimaryAuthority(ctx, destinationPeers, string(bootstrap.PeerID))
	if err != nil {
		return err
	}
	runtime, err := coreruntime.NewGatewayRuntime(ctx, services, destinationRaw.(sessionevent.Store), destinationRaw.(permissionrequest.Store), resolver, router, actionpolicy.Default(), coreruntime.WithPermissionDecisionAuthority(primaryAuthority))
	if err != nil {
		return err
	}
	defer runtime.Shutdown(context.Background())
	adapter := &simulatedGateway{id: "destination-migration-gateway"}
	if err = runtime.Register(ctx, adapter); err != nil {
		return err
	}
	event := events.NewDollMessage("post-migration-chat", dollID, "hello after migration")
	response, err := adapter.endpoint().HandlePlatformMessage(ctx, "fresh/destination/chat", gateway.VerifiedSender{Platform: "acceptance", SubjectID: "9"}, &event)
	if err != nil || response == nil || response.Event == nil || response.Event.CorrelationID != event.ID {
		return fmt.Errorf("fresh chat response=%+v err=%v", response, err)
	}
	participants := services.Sessions().(session.ParticipantService)
	bindings, err := participants.ListParticipants(ctx, response.SessionID)
	if err != nil || len(bindings) != 1 || string(bindings[0].PrincipalID) != string(bootstrap.PeerID) {
		return fmt.Errorf("migrated participant=%+v err=%v", bindings, err)
	}
	return nil
}

func acceptanceSkillConfiguration(path string) skill.Configuration {
	configuration := skill.DefaultConfiguration()
	configuration.Directory = path
	return configuration
}

func acceptanceMigrationConfig(dollID, dataDir, skillsDir string) *config.Config {
	value := config.Defaults()
	value.Core.Profile = dollID
	value.Paths.DataDir = dataDir
	value.Paths.SecretsDir = filepath.Join(dataDir, "secrets")
	value.Paths.StateDir = filepath.Join(dataDir, "state")
	value.Skills = acceptanceSkillConfiguration(skillsDir)
	value.Memory = memory.Configuration{Active: "portable", Providers: map[string]memory.ProviderReference{
		"portable": {InstanceID: "portable", ContractVersion: memory.ContractVersion, Implementation: memory.ImplementationSQLite, SQLite: &memory.SQLiteConfiguration{Path: "memory.sqlite"}},
	}}
	value.Console.Enabled = false
	value.HTTP.Enabled = false
	return &value
}

func acceptanceCommand(ctx context.Context, directory string, environment []string, name string, arguments ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, name, arguments...)
	command.Dir = directory
	command.Env = append(os.Environ(), environment...)
	return command.CombinedOutput()
}

func writeAcceptanceSkill(root string) error {
	directory := filepath.Join(root, "portable-acceptance")
	if err := os.MkdirAll(filepath.Join(directory, "assets"), 0o700); err != nil {
		return err
	}
	document := "---\nname: portable-acceptance\ndescription: Portable acceptance knowledge.\nmetadata:\n  neondoll.revision: \"1\"\n---\n\nUse the migrated knowledge."
	if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte(document), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "assets", "marker.bin"), []byte{0, 1, 0xff}, 0o600)
}

type scriptedProvider struct {
	mu        sync.Mutex
	responses []*inference.Response
	requests  []inference.Request
}

func (p *scriptedProvider) ID() inference.ProviderID { return "acceptance-deterministic" }
func (p *scriptedProvider) Infer(_ context.Context, request inference.Request) (*inference.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, request)
	if len(p.responses) == 0 {
		return nil, errors.New("acceptance inference: no scripted response")
	}
	response := p.responses[0]
	p.responses = p.responses[1:]
	copy := *response
	copy.ProviderID = p.ID()
	return &copy, nil
}

func acceptanceModel() config.ModelConfiguration {
	return config.ModelConfiguration{Name: "acceptance", Provider: "deterministic", Model: "acceptance-v1", Endpoint: "in-process://acceptance", Budget: inference.DefaultModelContextBudget()}
}

type simulatedGateway struct {
	id      externalidentity.GatewayInstanceID
	mu      sync.Mutex
	ingress gateway.Ingress
	events  []gateway.OutboundEnvelope
}

func (g *simulatedGateway) InstanceID() externalidentity.GatewayInstanceID { return g.id }
func (*simulatedGateway) SessionEventVersion() int                         { return gateway.StructuredSessionEventVersion }
func (g *simulatedGateway) Start(_ context.Context, ingress gateway.Ingress) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ingress = ingress
	return nil
}
func (g *simulatedGateway) Deliver(_ context.Context, event gateway.OutboundEnvelope) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.events = append(g.events, event)
	return nil
}
func (*simulatedGateway) Stop(context.Context) error { return nil }
func (g *simulatedGateway) endpoint() gateway.Ingress {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ingress
}
func (g *simulatedGateway) delivered() []gateway.OutboundEnvelope {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]gateway.OutboundEnvelope(nil), g.events...)
}

func runConversation(ctx context.Context) error {
	directory, err := os.MkdirTemp("", "neondoll-acceptance-conversation-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	store, err := persistence.NewStore(filepath.Join(directory, "core.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	state := dollstate.NewDollState()
	state.Identity = dollstate.Identity{DollID: "acceptance-doll", CanonicalName: "Acceptance Doll"}
	if err = store.SaveDoll(ctx, &state); err != nil {
		return err
	}
	resolver, peerService, err := peerfixture.New(ctx, store, "acceptance-doll", peerfixture.Binding{PeerID: "owner", BindingID: "owner-acceptance", Gateway: "acceptance-gateway", Platform: "acceptance", Subject: "owner-42", Protected: true})
	if err != nil {
		return err
	}
	services, err := coreruntime.NewServices(ctx, store.(session.Store), coreruntime.WithExternalIdentityResolver(resolver), coreruntime.WithPeerIdentityService(peerService))
	if err != nil {
		return err
	}
	provider := &scriptedProvider{responses: []*inference.Response{{Content: "correlated response"}}}
	handler := interaction.New(store, provider, logger.New(logger.ErrorLevel, io.Discard), interaction.WithModelConfiguration(acceptanceModel()))
	router, err := services.InteractionRouter(handler)
	if err != nil {
		return err
	}
	authority, err := peerfixture.PrimaryAuthority(ctx, peerService, "owner")
	if err != nil {
		return err
	}
	runtime, err := coreruntime.NewGatewayRuntime(ctx, services, store.(sessionevent.Store), store.(permissionrequest.Store), resolver, router, actionpolicy.Default(), coreruntime.WithPermissionDecisionAuthority(authority))
	if err != nil {
		return err
	}
	defer runtime.Shutdown(context.Background())
	adapter := &simulatedGateway{id: "acceptance-gateway"}
	if err = runtime.Register(ctx, adapter); err != nil {
		return err
	}
	event := events.NewDollMessage("acceptance-event-1", "acceptance-doll", "hello")
	response, err := adapter.endpoint().HandlePlatformMessage(ctx, "acceptance/conversation/1", gateway.VerifiedSender{Platform: "acceptance", SubjectID: "owner-42"}, &event)
	if err != nil {
		return err
	}
	if response == nil || response.SessionID == "" || response.Event == nil || response.Event.CorrelationID != event.ID {
		return fmt.Errorf("conversation response lost Session/event correlation: %#v", response)
	}
	resolved, err := services.Sessions().Lookup(ctx, response.SessionID)
	if err != nil {
		return err
	}
	if resolved.Owner.Kind != session.OwnerGateway || resolved.Owner.InstanceID != "acceptance-gateway" || resolved.ExternalConversationRef != "acceptance/conversation/1" {
		return fmt.Errorf("unexpected resolved Session: %#v", resolved)
	}
	participants := services.Sessions().(session.ParticipantService)
	bindings, err := participants.ListParticipants(ctx, response.SessionID)
	if err != nil || len(bindings) != 1 || bindings[0].PrincipalID != "owner" {
		return fmt.Errorf("trusted participant binding missing: %#v, %v", bindings, err)
	}
	return nil
}

type simulatedBody struct {
	id       body.BodyID
	caps     *body.CapabilityRegistry
	mu       sync.Mutex
	requests []body.ExecutionRequest
}

func newSimulatedBody() *simulatedBody {
	caps := body.NewCapabilityRegistry()
	_ = caps.Register(body.Capability{ID: "acceptance.echo", Operations: []string{"echo", "other"}, Available: true})
	return &simulatedBody{id: "acceptance-body", caps: caps}
}
func (b *simulatedBody) ID() body.BodyID             { return b.id }
func (*simulatedBody) Kind() body.BodyKind           { return body.BodyKindRemote }
func (*simulatedBody) Name() string                  { return "acceptance simulated Body" }
func (b *simulatedBody) Describe() []body.Capability { return b.caps.All() }
func (b *simulatedBody) ResolveCapability(capability, operation string) error {
	return b.caps.Resolve(capability, operation)
}
func (b *simulatedBody) RegisterCapability(capability body.Capability) error {
	return b.caps.Register(capability)
}
func (b *simulatedBody) Execute(request body.ExecutionRequest) (*body.ExecutionResult, error) {
	b.mu.Lock()
	b.requests = append(b.requests, request)
	b.mu.Unlock()
	value, _ := request.Arguments["text"].(string)
	return &body.ExecutionResult{ExecutionID: request.ExecutionID, Status: body.StatusSuccess, Output: `{"echo":` + fmt.Sprintf("%q", value) + `}`}, nil
}

func runAuthorizedExecution(ctx context.Context) error {
	registry := body.NewRegistry()
	target := newSimulatedBody()
	if err := registry.Register(target); err != nil {
		return err
	}
	guard := body.NewGuard(registry, body.NewRuleEvaluator(body.AuthorityRule{Doll: "acceptance-doll", Body: target.ID(), Capability: "acceptance.echo", Operation: "echo", Decision: body.AuthorityAllow}))
	executor := dollmind.NewToolExecutor(registry, guard, actionpolicy.Default(), "acceptance-doll")
	provider := &scriptedProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "echo-call", Name: "acceptance.echo__echo", Arguments: map[string]any{"text": "observable"}}}},
		{Content: "Body returned observable"},
	}}
	result, err := cognitiveexecution.Execute(ctx, cognitiveexecution.Request{Provider: provider, ModelConfiguration: acceptanceModel(), Purpose: inference.PurposePlan, ToolExecutor: executor, CognitiveRunID: "acceptance-run", BuildContext: func(_ context.Context, state cognitiveexecution.ContextState) ([]inference.Message, error) {
		messages := []inference.Message{{Role: "system", Content: "Acceptance execution", Tools: state.Tools}}
		for _, exchange := range state.Exchanges {
			content, formatErr := cognitiveexecution.FormatToolExchange(exchange)
			if formatErr != nil {
				return nil, formatErr
			}
			call, toolResult := exchange.Call, exchange.Result
			messages = append(messages, inference.Message{Role: "tool", Content: content, ToolCall: &call, ToolResult: &toolResult})
		}
		return messages, nil
	}})
	if err != nil {
		return err
	}
	if result.Response.Content != "Body returned observable" || len(result.Exchanges) != 1 || result.Exchanges[0].Result.Status != inference.ToolResultSuccess {
		return fmt.Errorf("execution result did not reach cognition: %#v", result)
	}
	target.mu.Lock()
	defer target.mu.Unlock()
	if len(target.requests) != 1 || target.requests[0].Arguments["text"] != "observable" {
		return fmt.Errorf("Body requests=%#v", target.requests)
	}
	return nil
}

type staticInteractionHandler struct{}

func (staticInteractionHandler) HandleInteraction(_ context.Context, _ *session.InteractionSession, event *events.Event) (*events.Event, error) {
	response := events.NewResponse(event.ID, event.DollID, "admitted")
	return &response, nil
}

type acceptanceMind struct {
	state    *dollstate.DollState
	provider inference.Provider
}

func (m *acceptanceMind) Inference() inference.Provider { return m.provider }
func (m *acceptanceMind) State() *dollstate.DollState   { return m.state }
func (*acceptanceMind) Save() error                     { return nil }

func runAutonomousCommunication(ctx context.Context) error {
	directory, err := os.MkdirTemp("", "neondoll-acceptance-communication-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	store, err := persistence.NewStore(filepath.Join(directory, "core.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	resolver, peerService, err := peerfixture.New(ctx, store, "acceptance-doll", peerfixture.Binding{PeerID: "owner", BindingID: "owner-acceptance", Gateway: "acceptance-gateway", Platform: "acceptance", Subject: "owner-42", Protected: true})
	if err != nil {
		return err
	}
	services, err := coreruntime.NewServices(ctx, store.(session.Store), coreruntime.WithExternalIdentityResolver(resolver), coreruntime.WithPeerIdentityService(peerService))
	if err != nil {
		return err
	}
	router, err := services.InteractionRouter(staticInteractionHandler{})
	if err != nil {
		return err
	}
	authority, err := peerfixture.PrimaryAuthority(ctx, peerService, "owner")
	if err != nil {
		return err
	}
	runtime, err := coreruntime.NewGatewayRuntime(ctx, services, store.(sessionevent.Store), store.(permissionrequest.Store), resolver, router, actionpolicy.Default(), coreruntime.WithPermissionDecisionAuthority(authority))
	if err != nil {
		return err
	}
	defer runtime.Shutdown(context.Background())
	adapter := &simulatedGateway{id: "acceptance-gateway"}
	if err = runtime.Register(ctx, adapter); err != nil {
		return err
	}
	inbound := events.NewDollMessage("establish-route", "acceptance-doll", "hello")
	if _, err = adapter.endpoint().HandlePlatformMessage(ctx, "acceptance/conversation/owner", gateway.VerifiedSender{Platform: "acceptance", SubjectID: "owner-42"}, &inbound); err != nil {
		return err
	}
	participants := services.Sessions().(session.ParticipantService)
	communicationService, err := communication.New(resolver, services.Sessions(), participants, runtime.Events())
	if err != nil {
		return err
	}
	registry := body.NewRegistry()
	toolExecutor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, body.NewRuleEvaluator()), actionpolicy.Default(), "acceptance-doll")
	toolExecutor.SetCommunicationSender(communicationService)
	provider := &scriptedProvider{responses: []*inference.Response{
		{Content: `{"summary":"share an update","matters":true,"reason":"acceptance wake"}`},
		{ToolCalls: []inference.ToolCall{{ID: "discover", Name: "core.communication__list_peers", Arguments: map[string]any{}}}},
		{ToolCalls: []inference.ToolCall{{ID: "send", Name: "core.communication__send_text", Arguments: map[string]any{"recipient_principal_id": "owner", "text": "Autonomous acceptance message"}}}},
		{Content: `{"summary":"message queued","proposed_action":"wait","observations":[],"should_reorient":false,"request_future_cognition":false}`},
	}}
	state := dollstate.NewDollState()
	state.Identity = dollstate.Identity{DollID: "acceptance-doll", CanonicalName: "Acceptance Doll"}
	mind := &acceptanceMind{state: &state, provider: provider}
	model := acceptanceModel()
	scheduler := dollmind.New(provider, logger.New(logger.ErrorLevel, io.Discard), mind, dollmind.WithModelConfiguration(model), dollmind.WithTaskModelConfiguration(config.InferenceTaskOrient, provider, model), dollmind.WithTaskModelConfiguration(config.InferenceTaskPlan, provider, model), dollmind.WithToolExecutor(toolExecutor))
	if err = scheduler.EnterPulseWake(ctx, pulse.PulseWake{Pressure: .9, EffectivePressure: .8}); err != nil {
		return err
	}
	deliveries := adapter.delivered()
	if len(deliveries) != 1 {
		return fmt.Errorf("outbound deliveries=%d, want 1", len(deliveries))
	}
	delivery, err := deliveries[0].DecodeDelivery()
	if err != nil {
		return err
	}
	if delivery.TargetPrincipalID != "owner" || delivery.Event.Correlation.CognitiveRunID == "" {
		return fmt.Errorf("delivery correlation=%#v", delivery)
	}
	var payload sessionevent.MessagePayload
	if err = json.Unmarshal(delivery.Event.Payload, &payload); err != nil || len(payload.Parts) != 1 || payload.Parts[0].Text != "Autonomous acceptance message" {
		return fmt.Errorf("outbound payload=%s error=%v", delivery.Event.Payload, err)
	}
	return nil
}
