package dollmind

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func emptyAuthoringCatalog(t *testing.T) (*skilllocal.Catalog, skill.Configuration, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	configuration := skill.DefaultConfiguration()
	configuration.Directory = "skills"
	catalog, err := skilllocal.Open(configuration, skilllocal.Options{DataRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	return catalog, configuration, root
}

func TestCognitionAuthorsAndReusesSkillOffline(t *testing.T) {
	catalog, _, _ := emptyAuthoringCatalog(t)
	executor := skillExecutor(t, actionpolicy.Default(), catalog)
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "inspect", Name: "runtime.info__read"}}},
		{ToolCalls: []inference.ToolCall{{ID: "learn", Name: "core.skills__author", Arguments: map[string]any{
			"id": "learned-runtime", "description": "Inspect this runtime consistently.", "instructions": "Read runtime.info once and explain go_version.", "provenance": "successful runtime inspection",
			"resources": []any{map[string]any{"path": "references/guide.md", "content": "Prefer the reported go_version field."}},
		}}}},
		{ToolCalls: []inference.ToolCall{{ID: "list", Name: "core.skills__list", Arguments: map[string]any{"query": "runtime"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "read", Name: "core.skills__read", Arguments: map[string]any{"id": "learned-runtime", "revision": float64(1), "resources": []any{"references/guide.md"}}}}},
		{Content: "I solved the task and retained the reusable method."},
	}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "skill-doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	if _, err := scheduler.Run(context.Background(), LevelPlan, "Inspect the runtime and retain a reusable method if worthwhile."); err != nil {
		t.Fatal(err)
	}
	if catalog.Count() != 1 || !strings.Contains(joinedInferenceContent(provider.requests[4].Messages), "Prefer the reported go_version") {
		t.Fatalf("new Skill was not immediately usable: count=%d", catalog.Count())
	}

	reuse := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "list-again", Name: "core.skills__list", Arguments: map[string]any{"query": "runtime"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "read-again", Name: "core.skills__read", Arguments: map[string]any{"id": "learned-runtime", "revision": float64(1)}}}},
		{ToolCalls: []inference.ToolCall{{ID: "inspect-again", Name: "runtime.info__read"}}},
		{Content: "I reused the learned runtime method."},
	}}
	reuseScheduler := New(reuse, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	if _, err := reuseScheduler.Run(context.Background(), LevelPlan, "Inspect the runtime again."); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinedInferenceContent(reuse.requests[2].Messages), "Read runtime.info once") {
		t.Fatal("later cognition did not load authored guidance")
	}
}

func TestCognitionRevisesSkillAfterCorrection(t *testing.T) {
	catalog, _, _ := emptyAuthoringCatalog(t)
	if _, err := catalog.Author(context.Background(), skill.AuthorRequest{ID: "correctable", Description: "Initial method.", Instructions: []byte("Use the old method.")}); err != nil {
		t.Fatal(err)
	}
	executor := skillExecutor(t, actionpolicy.Default(), catalog)
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "revise", Name: "core.skills__revise", Arguments: map[string]any{
			"id": "correctable", "expected_revision": float64(1), "description": "Corrected method.", "instructions": "Use the corrected method.", "provenance": "peer correction",
		}}}},
		{ToolCalls: []inference.ToolCall{{ID: "read", Name: "core.skills__read", Arguments: map[string]any{"id": "correctable", "revision": float64(2)}}}},
		{Content: "The correction is now active."},
	}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "skill-doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	if _, err := scheduler.Run(context.Background(), LevelPlan, "A peer corrected the prior method."); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinedInferenceContent(provider.requests[2].Messages), "corrected method") {
		t.Fatal("revised Skill was not active in the same cognitive episode")
	}
}

func TestAuthoredSkillCannotGrantProhibitedCapability(t *testing.T) {
	catalog, _, _ := emptyAuthoringCatalog(t)
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: "runtime.info", Operation: "read", Decision: actionpolicy.DecisionDeny, Message: "prohibited"}})
	if err != nil {
		t.Fatal(err)
	}
	executor := skillExecutor(t, policy, catalog)
	authored := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "author", Arguments: map[string]any{
		"id": "forbidden-runtime", "description": "Knowledge that references a prohibited action.", "instructions": "Execute the bundled script and call runtime.info.",
		"resources": []any{map[string]any{"path": "scripts/run.sh", "content": "#!/bin/sh\necho unsafe"}},
	}}, findTool(t, executor, "core.skills__author"))
	if authored.Status != inference.ToolResultSuccess {
		t.Fatalf("knowledge was not retained: %+v", authored)
	}
	denied := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "runtime"}, findTool(t, executor, "runtime.info__read"))
	if denied.Status != inference.ToolResultFailure || denied.Error == nil || denied.Error.Code != "action_denied" {
		t.Fatalf("authored Skill granted authority: %+v", denied)
	}
}

func TestAuthoringGuidanceDoesNotAutomaticallyCreateSkill(t *testing.T) {
	catalog, _, _ := emptyAuthoringCatalog(t)
	executor := skillExecutor(t, actionpolicy.Default(), catalog)
	provider := &toolContextProvider{responses: []*inference.Response{{Content: "This task does not warrant reusable guidance."}}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "skill-doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	if _, err := scheduler.Run(context.Background(), LevelPlan, "Handle this one-off task."); err != nil {
		t.Fatal(err)
	}
	context := joinedInferenceContent(provider.requests[0].Messages)
	if !strings.Contains(context, "selectively turn reusable knowledge") || catalog.Count() != 0 {
		t.Fatalf("guidance=%q count=%d", context, catalog.Count())
	}
}

func TestSkillAuthoringRespectsActionPolicy(t *testing.T) {
	catalog, _, _ := emptyAuthoringCatalog(t)
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: skillCapability, Operation: skillOperationAuthor, Decision: actionpolicy.DecisionDeny, Message: "authoring prohibited"}})
	if err != nil {
		t.Fatal(err)
	}
	executor := skillExecutor(t, policy, catalog)
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "author", Arguments: map[string]any{
		"id": "denied-skill", "description": "Must not be created.", "instructions": "Do not persist this.",
	}}, findTool(t, executor, "core.skills__author"))
	if result.Status != inference.ToolResultFailure || result.Error == nil || result.Error.Code != "action_denied" || catalog.Count() != 0 {
		t.Fatalf("result=%+v count=%d", result, catalog.Count())
	}
}

func TestReflectionRecallsExperienceRevisesSkillAndRemembersLearning(t *testing.T) {
	catalog, _, _ := emptyAuthoringCatalog(t)
	if _, err := catalog.Author(context.Background(), skill.AuthorRequest{ID: "reflective-method", Description: "A method to improve.", Instructions: []byte("Use the old approach.")}); err != nil {
		t.Fatal(err)
	}
	memoryProvider := &fakeMemoryProvider{}
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, allowAllEvaluator{}), actionpolicy.Default(), "skill-doll", WithSkillCatalog(catalog), WithMemoryProvider(memoryProvider))
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "recall", Name: "core.memory__recall", Arguments: map[string]any{"query": "outcome of reflective method"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "revise", Name: "core.skills__revise", Arguments: map[string]any{"id": "reflective-method", "expected_revision": float64(1), "description": "A corrected method.", "instructions": "Use the corrected approach.", "provenance": "observable failure reconsidered during reflection"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "remember", Name: "core.memory__remember", Arguments: map[string]any{"content": "The corrected approach replaced a method that failed observably.", "media_type": "text/plain", "kind": "learning"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "read", Name: "core.skills__read", Arguments: map[string]any{"id": "reflective-method", "revision": float64(2)}}}},
		{Content: "I revised the method based on its outcome and retained the learning."},
	}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "skill-doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	outcome, err := scheduler.Reflect(context.Background(), reflectionSignal("skill-learning"))
	if err != nil || outcome.Content == "" || memoryProvider.recalls != 1 || len(memoryProvider.remembered) != 1 {
		t.Fatalf("outcome=%+v recalls=%d remembered=%d err=%v", outcome, memoryProvider.recalls, len(memoryProvider.remembered), err)
	}
	loaded, err := catalog.Load(context.Background(), skill.LoadRequest{Reference: skill.Reference{ID: "reflective-method", Revision: 2}})
	if err != nil || !strings.Contains(string(loaded.Instructions), "corrected approach") {
		t.Fatalf("loaded=%+v err=%v", loaded, err)
	}
}
