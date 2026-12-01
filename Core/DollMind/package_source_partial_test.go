package dollmind

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	packagesource "github.com/Neon-Dolls/neondoll/Core/PackageSource"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type partialPackageSource struct{}

func (*partialPackageSource) ID() string { return "partial-source" }
func (*partialPackageSource) Search(context.Context, packagesource.SearchRequest) (packagesource.SearchResult, error) {
	return packagesource.SearchResult{}, nil
}
func (*partialPackageSource) Plan(_ context.Context, request packagesource.PlanRequest) (packagesource.InstallationPlan, error) {
	item := func(id string) packagesource.PlanItem {
		return packagesource.PlanItem{Package: packagesource.Reference{SourceID: "partial-source", ID: id, Version: "1"}, Kind: packagesource.KindSkill, Artifact: packagesource.Artifact{ID: id, SHA256: strings.Repeat("a", 64), Size: int64(len(id)), MediaType: "application/zip"}}
	}
	return packagesource.InstallationPlan{Version: 1, ID: "partial-plan", SourceID: "partial-source", Operation: request.Operation, CreatedAt: time.Unix(1, 0).UTC(), Approval: packagesource.Approval{State: packagesource.ApprovalReady}, Items: []packagesource.PlanItem{item("one"), item("two")}}, nil
}
func (*partialPackageSource) Acquire(_ context.Context, artifact packagesource.Artifact, writer io.Writer) error {
	_, err := writer.Write([]byte(artifact.ID))
	return err
}
func (*partialPackageSource) Proposals(context.Context, packagesource.ProposalRequest) (packagesource.ProposalResult, error) {
	return packagesource.ProposalResult{}, nil
}
func (*partialPackageSource) AcknowledgeProposals(context.Context, []string) error { return nil }
func (*partialPackageSource) RequestWorkflow(context.Context, packagesource.WorkflowRequest) (packagesource.Workflow, error) {
	return packagesource.Workflow{}, packagesource.ErrNotFound
}
func (*partialPackageSource) WorkflowStatus(context.Context, string) (packagesource.Workflow, error) {
	return packagesource.Workflow{}, packagesource.ErrNotFound
}
func (*partialPackageSource) CancelWorkflow(context.Context, string) (packagesource.Workflow, error) {
	return packagesource.Workflow{}, packagesource.ErrNotFound
}
func (*partialPackageSource) Close(context.Context) error { return nil }

type partialSkillInstaller struct{ calls int }

func (i *partialSkillInstaller) Install(context.Context, skill.ID, string, []byte) error {
	i.calls++
	if i.calls == 2 {
		return errors.New("second install failed")
	}
	return nil
}

func TestCognitionReceivesPartialPackageExecutionReport(t *testing.T) {
	ctx := context.Background()
	registry := packagesource.NewRegistry()
	_ = registry.Register(&partialPackageSource{})
	installer := &partialSkillInstaller{}
	packageExecutor, _ := packagesource.NewExecutor(registry, installer, nil, packagesource.ArtifactBounds{MaxBytes: 1024, MaxItems: 4})
	service, _ := packagesource.NewService(ctx, registry, packageExecutor, &packageToolState{values: map[string][]byte{}}, "partial")
	retained, err := service.Plan(ctx, "partial-source", packagesource.PlanRequest{Package: packagesource.Reference{SourceID: "partial-source", ID: "requested", Version: "1"}, Operation: "install"})
	if err != nil {
		t.Fatal(err)
	}
	bodyRegistry := body.NewRegistry()
	toolExecutor := NewToolExecutor(bodyRegistry, body.NewGuard(bodyRegistry, allowAllEvaluator{}), actionpolicy.Default(), "doll", WithPackageSources(service))
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "plan", Name: "core.package_sources__plan", Arguments: map[string]any{"source_id": "partial-source", "package_id": "requested", "version": "1", "operation": "install"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "execute", Name: "core.package_sources__execute_plan", Arguments: map[string]any{"source_id": "partial-source", "plan_reference": retained.Reference}}}},
		{Content: "I will account for the partial installation."},
	}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(toolExecutor))
	if _, err := scheduler.Run(ctx, LevelPlan, "Acquire the package."); err != nil {
		t.Fatal(err)
	}
	visible := joinedInferenceContent(provider.requests[2].Messages)
	if !strings.Contains(visible, "partial:true") || !strings.Contains(visible, "one") || !strings.Contains(visible, "second install failed") {
		t.Fatalf("partial report missing from cognition: %s", visible)
	}
}
