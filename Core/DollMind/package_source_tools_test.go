package dollmind

import (
	"context"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	packagesource "github.com/Neon-Dolls/neondoll/Core/PackageSource"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func TestCognitionAcquiresLoadsAndUsesSkillWithoutRestart(t *testing.T) {
	root := t.TempDir()
	writePackageSkill(t, root, "acquired-runtime", false)
	catalog, registry, service := packageToolServices(t, root)
	bodyRegistry := body.NewRegistry()
	executor := NewToolExecutor(bodyRegistry, body.NewGuard(bodyRegistry, allowAllEvaluator{}), actionpolicy.Default(), "skill-doll", WithSkillCatalog(catalog), WithPackageSources(service))
	responses := []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "sources", Name: "core.package_sources__list"}}},
		{ToolCalls: []inference.ToolCall{{ID: "search", Name: "core.package_sources__search", Arguments: map[string]any{"source_id": "local", "query": "runtime", "kind": "skill"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "plan", Name: "core.package_sources__plan", Arguments: map[string]any{"source_id": "local", "package_id": "acquired-runtime", "version": "1", "operation": "install"}}}},
		nil,
		{ToolCalls: []inference.ToolCall{{ID: "list-skill", Name: "core.skills__list", Arguments: map[string]any{"query": "runtime"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "read-skill", Name: "core.skills__read", Arguments: map[string]any{"id": "acquired-runtime", "revision": float64(1), "resources": []any{"references/guide.md"}}}}},
		{ToolCalls: []inference.ToolCall{{ID: "runtime", Name: "runtime.info__read"}}},
		{Content: "Installed guidance was applied to the original task."},
	}
	provider := &toolContextProvider{respond: func(index int, request inference.Request) *inference.Response {
		if index == 3 {
			reference := regexp.MustCompile(`retained-v1-[0-9a-f]+`).FindString(joinedInferenceContent(request.Messages))
			return &inference.Response{ToolCalls: []inference.ToolCall{{ID: "install", Name: "core.package_sources__execute_plan", Arguments: map[string]any{"source_id": "local", "plan_reference": reference}}}}
		}
		return responses[index]
	}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "skill-doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	if _, err := scheduler.Run(context.Background(), LevelPlan, "Inspect this runtime; acquire relevant knowledge if it is missing."); err != nil {
		t.Fatal(err)
	}
	if catalog.Count() != 1 {
		t.Fatalf("installed skills=%d", catalog.Count())
	}
	last := joinedInferenceContent(provider.requests[len(provider.requests)-1].Messages)
	if !strings.Contains(last, "portable supporting resource") || !strings.Contains(last, "go_version") {
		t.Fatalf("installed Skill was not loaded and applied: %s", last)
	}
	if err := registry.Unregister(context.Background(), "local"); err != nil {
		t.Fatal(err)
	}
	loaded, err := catalog.Load(context.Background(), skill.LoadRequest{Reference: skill.Reference{ID: "acquired-runtime", Revision: 1}})
	if err != nil || !strings.Contains(string(loaded.Instructions), "runtime.info") {
		t.Fatalf("installed Skill depends on original source: loaded=%+v err=%v", loaded, err)
	}
	configuration := skill.DefaultConfiguration()
	configuration.Directory = "skills"
	restarted, err := skilllocal.Open(configuration, skilllocal.Options{DataRoot: root})
	if err != nil || restarted.Count() != 1 {
		t.Fatalf("restart catalog count=%d err=%v", restarted.Count(), err)
	}
}

func TestPackageAcquisitionDoesNotGrantDeniedCapability(t *testing.T) {
	root := t.TempDir()
	writePackageSkill(t, root, "denied-runtime", false)
	catalog, _, service := packageToolServices(t, root)
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: "runtime.info", Operation: "read", Decision: actionpolicy.DecisionDeny, Message: "prohibited"}})
	if err != nil {
		t.Fatal(err)
	}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, allowAllEvaluator{}), policy, "skill-doll", WithSkillCatalog(catalog), WithPackageSources(service))
	plan := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "plan", Arguments: map[string]any{"source_id": "local", "package_id": "denied-runtime", "version": "1", "operation": "install"}}, findTool(t, executor, "core.package_sources__plan"))
	if plan.Status != inference.ToolResultSuccess {
		t.Fatalf("plan failed: %+v", plan)
	}
	retained := plan.Result["package_source"].(packagesource.RetainedPlan)
	install := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "install", Arguments: map[string]any{"source_id": "local", "plan_reference": retained.Reference}}, findTool(t, executor, "core.package_sources__execute_plan"))
	if install.Status != inference.ToolResultSuccess {
		t.Fatalf("installation failed: %+v", install)
	}
	read := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "read", Arguments: map[string]any{"id": "denied-runtime", "revision": float64(1)}}, findTool(t, executor, "core.skills__read"))
	if read.Status != inference.ToolResultSuccess {
		t.Fatalf("Skill unavailable: %+v", read)
	}
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "execute"}, findTool(t, executor, "runtime.info__read"))
	if result.Status != inference.ToolResultFailure || result.Error == nil || result.Error.Code != "action_denied" {
		t.Fatalf("installed Skill granted authority: %+v", result)
	}
}
