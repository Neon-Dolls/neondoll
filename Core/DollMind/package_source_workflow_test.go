package dollmind

import (
	"context"
	"io"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	packagesource "github.com/Neon-Dolls/neondoll/Core/PackageSource"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func TestCognitionInspectsAndCancelsPackageWorkflow(t *testing.T) {
	root := t.TempDir()
	writePackageSkill(t, root, "workflow-skill", false)
	catalog, _, service := packageToolServices(t, root)
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, allowAllEvaluator{}), actionpolicy.Default(), "doll", WithSkillCatalog(catalog), WithPackageSources(service))
	request := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "request", Arguments: map[string]any{"source_id": "local", "package_id": "workflow-skill", "version": "1", "operation": "install"}}, findTool(t, executor, "core.package_sources__request_workflow"))
	if request.Status != inference.ToolResultSuccess {
		t.Fatalf("request=%+v", request)
	}
	workflowID := "local-workflow:local:install:workflow-skill@1"
	status := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "status", Arguments: map[string]any{"source_id": "local", "workflow_id": workflowID}}, findTool(t, executor, "core.package_sources__workflow_status"))
	if status.Status != inference.ToolResultSuccess {
		t.Fatalf("status=%+v", status)
	}
	cancelled := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "cancel", Arguments: map[string]any{"source_id": "local", "workflow_id": workflowID}}, findTool(t, executor, "core.package_sources__cancel_workflow"))
	if cancelled.Status != inference.ToolResultSuccess {
		t.Fatalf("cancel=%+v", cancelled)
	}
	execute := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "execute", Arguments: map[string]any{"source_id": "local", "workflow_id": workflowID}}, findTool(t, executor, "core.package_sources__execute_workflow"))
	if execute.Status != inference.ToolResultFailure || execute.Error == nil || execute.Error.Code != "package_workflow_not_ready" {
		t.Fatalf("cancelled workflow executed: %+v", execute)
	}
}

func TestProactiveProposalReachesCognitionAndIsRejected(t *testing.T) {
	root := t.TempDir()
	writePackageSkill(t, root, "proposed-skill", true)
	catalog, _, service := packageToolServices(t, root)
	if err := service.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, allowAllEvaluator{}), actionpolicy.Default(), "doll", WithSkillCatalog(catalog), WithPackageSources(service))
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "inspect", Name: "core.package_sources__proposals"}}},
		{ToolCalls: []inference.ToolCall{{ID: "reject", Name: "core.package_sources__reject_proposal", Arguments: map[string]any{"source_id": "local", "proposal_id": "local:proposed-skill@1", "reason": "not relevant now"}}}},
		{Content: "Proposal evaluated and rejected."},
	}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	lifecycle, err := NewLifecycle(scheduler)
	if err != nil {
		t.Fatal(err)
	}
	service.SetProposalNotifier(lifecycle)
	if err = service.NotifyPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	proposals := service.Proposals()
	if len(proposals) != 1 || proposals[0].State != packagesource.ProposalRejected || !proposals[0].Notified {
		t.Fatalf("proposal outcome=%+v", proposals)
	}
	if catalog.Count() != 0 {
		t.Fatal("rejected proposal installed a Skill")
	}
}

func TestCognitionAcceptsAndRejectsDurableProposals(t *testing.T) {
	root := t.TempDir()
	writePackageSkill(t, root, "accepted-skill", true)
	writePackageSkill(t, root, "rejected-skill", true)
	catalog, _, service := packageToolServices(t, root)
	if err := service.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, allowAllEvaluator{}), actionpolicy.Default(), "doll", WithSkillCatalog(catalog), WithPackageSources(service))
	listed := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "proposals"}, findTool(t, executor, "core.package_sources__proposals"))
	if listed.Status != inference.ToolResultSuccess {
		t.Fatalf("proposals=%+v", listed)
	}
	rejected := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "reject", Arguments: map[string]any{"source_id": "local", "proposal_id": "local:rejected-skill@1", "reason": "not relevant"}}, findTool(t, executor, "core.package_sources__reject_proposal"))
	if rejected.Status != inference.ToolResultSuccess {
		t.Fatalf("reject=%+v", rejected)
	}
	accepted := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "accept", Arguments: map[string]any{"source_id": "local", "proposal_id": "local:accepted-skill@1"}}, findTool(t, executor, "core.package_sources__accept_proposal"))
	if accepted.Status != inference.ToolResultSuccess || catalog.Count() != 1 {
		t.Fatalf("accept=%+v count=%d", accepted, catalog.Count())
	}
}
