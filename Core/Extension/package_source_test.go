package extension

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	packagesource "github.com/Neon-Dolls/neondoll/Core/PackageSource"
	packagesourcelocal "github.com/Neon-Dolls/neondoll/Core/PackageSource/Local"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
)

func packageSourceManifest(t *testing.T, root, id string) Manifest {
	t.Helper()
	path := filepath.Join(findRepoRoot(t), "Core/Extension/testdata/package_source.wasm")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	relative, err := filepath.Rel(root, path)
	if err != nil {
		t.Fatal(err)
	}
	return Manifest{Version: ManifestVersion, ExtensionID: "synthetic-package-source", InstanceID: id, Contract: ContractPackageSource, ABI: PackageSourceABIVersion, Enabled: true, Artifact: Artifact{Path: relative, SHA256: fmt.Sprintf("%x", digest)}}
}

func TestLocalBootstrapInstallsExternalWASMPackageSource(t *testing.T) {
	ctx := context.Background()
	repoRoot, dataRoot := findRepoRoot(t), t.TempDir()
	artifact, err := os.ReadFile(filepath.Join(repoRoot, "Core/Extension/testdata/package_source.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(artifact)
	packagesRoot := filepath.Join(dataRoot, "packages", "local")
	if err = os.MkdirAll(packagesRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(packagesRoot, "external.wasm"), artifact, 0o600); err != nil {
		t.Fatal(err)
	}
	extensionManifest := Manifest{Version: 1, ExtensionID: "external-source", InstanceID: "external-source", Contract: ContractPackageSource, ABI: PackageSourceABIVersion, Enabled: true, Artifact: Artifact{Path: "module.wasm", SHA256: fmt.Sprintf("%x", digest)}, Requested: []Capability{CapabilityState}, Granted: []Capability{CapabilityState}}
	rawExtension, _ := json.Marshal(extensionManifest)
	packageManifest := map[string]any{"version": 1, "id": "external-source", "package_version": "1", "kind": "extension", "name": "External Source", "description": "independent source", "artifact_path": "external.wasm", "artifact_sha256": fmt.Sprintf("%x", digest), "artifact_media_type": "application/wasm", "extension_manifest": json.RawMessage(rawExtension)}
	rawPackage, _ := json.Marshal(packageManifest)
	if err = os.WriteFile(filepath.Join(packagesRoot, "external.json"), rawPackage, 0o600); err != nil {
		t.Fatal(err)
	}
	localSource, err := packagesourcelocal.Open(dataRoot, packagesource.DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	registry := packagesource.NewRegistry()
	if err = registry.Register(localSource); err != nil {
		t.Fatal(err)
	}
	runtime, err := NewWASMRuntime(ctx, NewFileStateStore(filepath.Join(dataRoot, "state")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(runtime, &testHost{ingress: &testIngress{}}, dataRoot, nil, WithPackageSourceRegistry(registry))
	if err != nil {
		t.Fatal(err)
	}
	executor, _ := packagesource.NewExecutor(registry, nil, manager, packagesource.ArtifactBounds{MaxBytes: 16 << 20, MaxItems: 4})
	search, err := localSource.Search(ctx, packagesource.SearchRequest{Limit: 10})
	if err != nil || len(search.Packages) != 1 {
		t.Fatalf("search=%+v err=%v", search, err)
	}
	plan, err := localSource.Plan(ctx, packagesource.PlanRequest{Package: search.Packages[0].Reference, Operation: "install"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := executor.Execute(ctx, plan)
	if err != nil || !report.Completed {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if _, ok := registry.Source("external-source"); !ok {
		t.Fatalf("external source not registered: %v", registry.IDs())
	}
	installedManifest, err := os.ReadFile(filepath.Join(dataRoot, "extensions", "installed", "external-source", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var staged Manifest
	if json.Unmarshal(installedManifest, &staged) != nil || len(staged.Granted) != 0 {
		t.Fatalf("Package Source granted itself capabilities: %+v", staged.Granted)
	}
	if err = manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	restartedRegistry := packagesource.NewRegistry()
	restartedLocal, err := packagesourcelocal.Open(dataRoot, packagesource.DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	if err = restartedRegistry.Register(restartedLocal); err != nil {
		t.Fatal(err)
	}
	restartedRuntime, err := NewWASMRuntime(ctx, NewFileStateStore(filepath.Join(dataRoot, "state-restarted")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewManager(restartedRuntime, &testHost{ingress: &testIngress{}}, dataRoot, nil, WithPackageSourceRegistry(restartedRegistry))
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Shutdown(ctx)
	if err = restarted.LoadEnabled(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := restartedRegistry.Source("external-source"); !ok {
		t.Fatalf("installed source not reconstructed: %v", restartedRegistry.IDs())
	}
}

func TestIndependentWASMPackageSourceContract(t *testing.T) {
	ctx := context.Background()
	root := findRepoRoot(t)
	runtime, err := NewWASMRuntime(ctx, NewFileStateStore(filepath.Join(t.TempDir(), "state")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(ctx)
	manifest := packageSourceManifest(t, root, "wasm-source")
	if err = runtime.Load(ctx, manifest, root); err != nil {
		t.Fatal(err)
	}
	source := NewWASMPackageSource(manifest, runtime)
	search, err := source.Search(ctx, packagesource.SearchRequest{Limit: 10})
	if err != nil || len(search.Packages) != 1 || search.Packages[0].Reference.SourceID != "wasm-source" {
		t.Fatalf("search=%+v err=%v", search, err)
	}
	pendingState, err := runtime.state.Get(ctx, "wasm-source", packageSourceProposalStateKey)
	if err != nil || !bytes.Contains(pendingState, []byte("proposal-1")) {
		t.Fatalf("proposal emitted during search was not durable: %q err=%v", pendingState, err)
	}
	recoveredSource := NewWASMPackageSource(manifest, runtime)
	recoveredProposals, err := recoveredSource.Proposals(ctx, packagesource.ProposalRequest{Limit: 10})
	if err != nil || len(recoveredProposals.Proposals) != 1 {
		t.Fatalf("recovered proposals=%+v err=%v", recoveredProposals, err)
	}
	plan, err := source.Plan(ctx, packagesource.PlanRequest{Package: search.Packages[0].Reference, Operation: "install"})
	if err != nil || plan.SourceID != "wasm-source" || plan.Items[0].Package.SourceID != "wasm-source" {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	var artifact bytes.Buffer
	if err = source.Acquire(ctx, plan.Items[0].Artifact, &artifact); err != nil || artifact.Len() != 430 || !bytes.HasPrefix(artifact.Bytes(), []byte("PK")) {
		t.Fatalf("artifact length=%d err=%v", artifact.Len(), err)
	}
	workflow, err := source.RequestWorkflow(ctx, packagesource.WorkflowRequest{Package: search.Packages[0].Reference, Operation: "install", Correlation: "turn-1"})
	if err != nil || workflow.State != packagesource.WorkflowReady {
		t.Fatalf("workflow=%+v err=%v", workflow, err)
	}
	status, err := source.WorkflowStatus(ctx, workflow.ID)
	if err != nil || status.State != packagesource.WorkflowReady {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	cancelled, err := source.CancelWorkflow(ctx, workflow.ID)
	if err != nil || cancelled.State != packagesource.WorkflowCancelled {
		t.Fatalf("cancel=%+v err=%v", cancelled, err)
	}
	proposals, err := source.Proposals(ctx, packagesource.ProposalRequest{Limit: 10})
	if err != nil || len(proposals.Proposals) != 1 || proposals.Proposals[0].Plan.SourceID != "wasm-source" {
		t.Fatalf("proposals=%+v err=%v", proposals, err)
	}
	if err = source.AcknowledgeProposals(ctx, []string{"proposal-1"}); err != nil {
		t.Fatal(err)
	}
	pendingState, err = runtime.state.Get(ctx, "wasm-source", packageSourceProposalStateKey)
	if err != nil || bytes.Contains(pendingState, []byte("proposal-1")) {
		t.Fatalf("acknowledged proposal retained: %q err=%v", pendingState, err)
	}
}

type packageCognitionState struct {
	mu     sync.Mutex
	values map[string][]byte
}

func (s *packageCognitionState) Get(_ context.Context, instance, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[instance+"/"+key]
	if !ok {
		return nil, packagesource.ErrStateNotFound
	}
	return append([]byte(nil), value...), nil
}

func (s *packageCognitionState) Put(_ context.Context, instance, key string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[instance+"/"+key] = append([]byte(nil), value...)
	return nil
}

func TestWASMPackageSourceInstallsSkillThroughCognitiveCapability(t *testing.T) {
	ctx := context.Background()
	repoRoot, dataRoot := findRepoRoot(t), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	runtime, err := NewWASMRuntime(ctx, NewFileStateStore(filepath.Join(dataRoot, "extension-state")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(ctx)
	manifest := packageSourceManifest(t, repoRoot, "wasm-source")
	if err = runtime.Load(ctx, manifest, repoRoot); err != nil {
		t.Fatal(err)
	}
	registry := packagesource.NewRegistry()
	if err = registry.Register(NewWASMPackageSource(manifest, runtime)); err != nil {
		t.Fatal(err)
	}
	skillConfig := skill.DefaultConfiguration()
	skillConfig.Directory = "skills"
	catalog, err := skilllocal.Open(skillConfig, skilllocal.Options{DataRoot: dataRoot})
	if err != nil {
		t.Fatal(err)
	}
	installer, _ := packagesource.NewExecutor(registry, catalog, nil, packagesource.ArtifactBounds{MaxBytes: 1 << 20, MaxItems: 4})
	service, err := packagesource.NewService(ctx, registry, installer, &packageCognitionState{values: map[string][]byte{}}, "wasm-cognition")
	if err != nil {
		t.Fatal(err)
	}
	bodyRegistry := body.NewRegistry()
	toolExecutor := dollmind.NewToolExecutor(bodyRegistry, body.NewGuard(bodyRegistry, allowBodyActions{}), actionpolicy.Default(), "doll", dollmind.WithSkillCatalog(catalog), dollmind.WithPackageSources(service))
	find := func(name string) *inference.Tool {
		for _, candidate := range toolExecutor.Tools() {
			if candidate.Name == name {
				tool := candidate
				return &tool
			}
		}
		t.Fatalf("missing tool %s", name)
		return nil
	}
	search := toolExecutor.ExecuteCall(ctx, inference.ToolCall{ID: "search", Arguments: map[string]any{"source_id": "wasm-source", "kind": "skill"}}, find("core.package_sources__search"))
	if search.Status != inference.ToolResultSuccess {
		t.Fatalf("search=%+v", search)
	}
	planResult := toolExecutor.ExecuteCall(ctx, inference.ToolCall{ID: "plan", Arguments: map[string]any{"source_id": "wasm-source", "package_id": "wasm-skill", "version": "1", "operation": "install"}}, find("core.package_sources__plan"))
	if planResult.Status != inference.ToolResultSuccess {
		t.Fatalf("plan=%+v", planResult)
	}
	retained := planResult.Result["package_source"].(packagesource.RetainedPlan)
	installed := toolExecutor.ExecuteCall(ctx, inference.ToolCall{ID: "install", Arguments: map[string]any{"source_id": "wasm-source", "plan_reference": retained.Reference}}, find("core.package_sources__execute_plan"))
	if installed.Status != inference.ToolResultSuccess || catalog.Count() != 1 {
		t.Fatalf("install=%+v count=%d", installed, catalog.Count())
	}
	loaded, err := catalog.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: "wasm-skill", Revision: 1}, Resources: []string{"references/guide.md"}})
	if err != nil || !bytes.Contains(loaded.Instructions, []byte("runtime.info")) || !bytes.Equal(loaded.Resources[0].Data, []byte("portable WASM-source resource")) {
		t.Fatalf("loaded=%+v err=%v", loaded, err)
	}
}

type allowBodyActions struct{}

func (allowBodyActions) Evaluate(body.AuthorityRequest) body.AuthorityResult {
	return body.AuthorityResult{Decision: body.AuthorityAllow}
}

func TestManagerRegistersMultipleWASMPackageSources(t *testing.T) {
	ctx := context.Background()
	root := findRepoRoot(t)
	registry := packagesource.NewRegistry()
	runtime, err := NewWASMRuntime(ctx, NewFileStateStore(filepath.Join(t.TempDir(), "state")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := &testHost{ingress: &testIngress{}}
	manager, err := NewManager(runtime, host, root, []Manifest{packageSourceManifest(t, root, "source-one"), packageSourceManifest(t, root, "source-two")}, WithPackageSourceRegistry(registry))
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.LoadEnabled(ctx); err != nil {
		t.Fatal(err)
	}
	if ids := registry.IDs(); len(ids) != 2 || ids[0] != "source-one" || ids[1] != "source-two" {
		t.Fatalf("sources=%v", ids)
	}
	if err = manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if len(registry.IDs()) != 0 {
		t.Fatalf("sources remain after shutdown: %v", registry.IDs())
	}
}

func TestWASMPackageSourceConcurrentSearchAndProposalPollDoNotLoseEvents(t *testing.T) {
	ctx := context.Background()
	root := findRepoRoot(t)
	runtime, err := NewWASMRuntime(ctx, NewFileStateStore(filepath.Join(t.TempDir(), "state")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(ctx)
	manifest := packageSourceManifest(t, root, "wasm-source")
	if err = runtime.Load(ctx, manifest, root); err != nil {
		t.Fatal(err)
	}
	source := NewWASMPackageSource(manifest, runtime)
	var wait sync.WaitGroup
	wait.Add(2)
	errorsFound := make(chan error, 2)
	go func() {
		defer wait.Done()
		_, err := source.Search(ctx, packagesource.SearchRequest{Limit: 10})
		errorsFound <- err
	}()
	go func() {
		defer wait.Done()
		_, err := source.Proposals(ctx, packagesource.ProposalRequest{Limit: 10})
		errorsFound <- err
	}()
	wait.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatal(err)
		}
	}
	proposals, err := source.Proposals(ctx, packagesource.ProposalRequest{Limit: 10})
	if err != nil || len(proposals.Proposals) != 1 {
		t.Fatalf("proposals=%+v err=%v", proposals, err)
	}
}
