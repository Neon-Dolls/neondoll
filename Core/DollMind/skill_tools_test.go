package dollmind

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Config"
	contextbuilder "github.com/Neon-Dolls/neondoll/Core/ContextBuilder"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type capturedReflectionEvidence struct{ items []pulse.ReflectiveEvidence }

func (capture *capturedReflectionEvidence) RecordReflectiveEvidence(item pulse.ReflectiveEvidence) error {
	capture.items = append(capture.items, item)
	return nil
}

func exampleSkillCatalog(t *testing.T) *skilllocal.Catalog {
	t.Helper()
	directory, err := filepath.Abs(filepath.Join("..", "..", "examples", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	configuration := skill.DefaultConfiguration()
	configuration.Directory = directory
	catalog, err := skilllocal.Open(configuration, skilllocal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func skillExecutor(t *testing.T, policy actionpolicy.Policy, catalog skill.Catalog) *ToolExecutor {
	t.Helper()
	registry := body.NewRegistry()
	return NewToolExecutor(registry, body.NewGuard(registry, allowAllEvaluator{}), policy, "skill-doll", WithSkillCatalog(catalog))
}

func findTool(t *testing.T, executor *ToolExecutor, name string) *inference.Tool {
	t.Helper()
	for _, tool := range executor.Tools() {
		if tool.Name == name {
			copy := tool
			return &copy
		}
	}
	t.Fatalf("tool %q not exposed", name)
	return nil
}

func TestSkillAssistedCognitionDiscoversLoadsAndUsesExistingCapability(t *testing.T) {
	catalog := exampleSkillCatalog(t)
	executor := skillExecutor(t, actionpolicy.Default(), catalog)
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "list-skill", Name: "core.skills__list", Arguments: map[string]any{"query": "runtime"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "read-skill", Name: "core.skills__read", Arguments: map[string]any{"id": "runtime-inspection", "revision": float64(1)}}}},
		{ToolCalls: []inference.ToolCall{{ID: "inspect-runtime", Name: "runtime.info__read"}}},
		{Content: "The runtime was inspected through the existing Local Body capability."},
	}}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "skill-doll", CanonicalName: "Spark"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor))
	if _, err := scheduler.Run(context.Background(), LevelReflect, "Inspect this Core runtime using learned guidance."); err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 4 {
		t.Fatalf("inference requests = %d, want 4", len(provider.requests))
	}
	first := joinedInferenceContent(provider.requests[0].Messages)
	if !strings.Contains(first, "selectively loaded catalog") || strings.Contains(first, "Use Core's existing `runtime.info` capability") {
		t.Fatalf("initial context did not preserve progressive disclosure: %s", first)
	}
	listed := joinedInferenceContent(provider.requests[1].Messages)
	if !strings.Contains(listed, "runtime-inspection") || strings.Contains(listed, "Use Core's existing `runtime.info` capability") {
		t.Fatalf("catalog result loaded full instructions: %s", listed)
	}
	for _, index := range []int{2, 3} {
		content := joinedInferenceContent(provider.requests[index].Messages)
		if strings.Count(content, "Use Core's existing `runtime.info` capability") != 1 {
			t.Fatalf("request %d duplicated or omitted selected instructions: %s", index, content)
		}
	}
	if !strings.Contains(joinedInferenceContent(provider.requests[3].Messages), "go_version") {
		t.Fatalf("real runtime.info result missing: %+v", provider.requests[3].Messages)
	}
}

func TestSkillInstructionsCannotBypassActionPolicy(t *testing.T) {
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: "runtime.info", Operation: "read", Decision: actionpolicy.DecisionDeny, Message: "explicitly prohibited"}})
	if err != nil {
		t.Fatal(err)
	}
	executor := skillExecutor(t, policy, exampleSkillCatalog(t))
	read := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "read", Arguments: map[string]any{"id": "runtime-inspection", "revision": float64(1)}}, findTool(t, executor, "core.skills__read"))
	if read.Status != inference.ToolResultSuccess || !strings.Contains(read.Result["instructions"].(string), "allowed-tools") {
		t.Fatalf("Skill read = %+v", read)
	}
	result := executor.ExecuteCall(context.Background(), inference.ToolCall{ID: "runtime"}, findTool(t, executor, "runtime.info__read"))
	if result.Status != inference.ToolResultFailure || result.Error == nil || result.Error.Code != "action_denied" {
		t.Fatalf("Skill bypassed ActionPolicy: %+v", result)
	}
}

func TestSelectedSkillInstructionsRespectCognitionBudget(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "budget-skill")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	document := "---\nname: budget-skill\ndescription: Large deterministic instructions used to verify bounded cognitive context.\n---\n\n" + strings.Repeat("detailed guidance ", 1000)
	if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	configuration := skill.DefaultConfiguration()
	configuration.Directory = root
	catalog, err := skilllocal.Open(configuration, skilllocal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	executor := skillExecutor(t, actionpolicy.Default(), catalog)
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "read", Name: "core.skills__read", Arguments: map[string]any{"id": "budget-skill", "revision": float64(1)}}}},
		{Content: "must not run"},
	}}
	model := testModelConfiguration("small-skill-context", inference.ModelContextBudget{ContextTokens: 1400, OutputTokens: 128, RequiredOverheadTokens: 96})
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "skill-doll"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithToolExecutor(executor), WithTaskModelConfiguration(config.InferenceTaskDirectCognition, provider, model))
	_, err = scheduler.Run(context.Background(), LevelReflect, "Use learned guidance.")
	if err == nil || !strings.Contains(err.Error(), contextbuilder.ErrRequiredContextExceedsBudget.Error()) {
		t.Fatalf("budget error = %v", err)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("provider received %d requests after oversized required Skill result", len(provider.requests))
	}
}

func TestNoInstalledSkillsLeavesCognitionUnchanged(t *testing.T) {
	registry := body.NewRegistry()
	executor := NewToolExecutor(registry, body.NewGuard(registry, allowAllEvaluator{}), actionpolicy.Default(), "doll")
	for _, tool := range executor.Tools() {
		if tool.CapabilityID == skillCapability {
			t.Fatalf("Skill tool exposed without configured catalog: %+v", tool)
		}
	}
}

func TestSkillSelectionAndObservableOutcomeAreBoundedReflectionEvidence(t *testing.T) {
	executor := skillExecutor(t, actionpolicy.Default(), exampleSkillCatalog(t))
	capture := &capturedReflectionEvidence{}
	executor.SetReflectionRecorder(capture, nil)
	tool := findTool(t, executor, "core.skills__record_selection")
	correlation := cognitiveexecution.ToolCorrelation{CognitiveRunID: "run-selection", OperationStartedAt: time.Unix(100, 0).UTC()}
	result := executor.ExecuteCorrelatedCall(context.Background(), correlation, inference.ToolCall{ID: "selection", Name: tool.Name, Arguments: map[string]any{
		"task_reference": "task-runtime", "surface": "reflection", "selected_id": "runtime-inspection", "selected_revision": float64(1),
		"alternatives": []any{map[string]any{"id": "other-skill", "revision": float64(2)}}, "summary": "Selected the Skill whose declared purpose matches runtime inspection.", "outcome": "runtime.info returned go_version",
	}}, tool)
	if result.Status != inference.ToolResultSuccess || len(capture.items) < 1 {
		t.Fatalf("result=%+v evidence=%+v", result, capture.items)
	}
	if capture.items[0].Kind != "skill_selection" || !strings.Contains(capture.items[0].Summary, "other-skill") || !strings.Contains(capture.items[0].Summary, "go_version") || len(capture.items[0].Summary) > pulse.MaxReflectiveEvidenceSummary {
		t.Fatalf("selection evidence=%+v", capture.items[0])
	}
}

func TestSkillSelectionOutcomeCorrelationSurvivesRestart(t *testing.T) {
	now := time.Unix(200, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	executor := skillExecutor(t, actionpolicy.Default(), exampleSkillCatalog(t))
	executor.SetReflectionRecorder(runner, nil)
	tool := findTool(t, executor, "core.skills__record_selection")
	selected := executor.ExecuteCorrelatedCall(context.Background(), cognitiveexecution.ToolCorrelation{CognitiveRunID: "selection-run", OperationStartedAt: now}, inference.ToolCall{ID: "choose", Name: tool.Name, Arguments: map[string]any{
		"task_reference": "task-runtime", "surface": "interaction", "selected_id": "runtime-inspection", "selected_revision": float64(1), "alternatives": []any{map[string]any{"id": "other-skill", "revision": float64(2)}}, "summary": "Selected the relevant runtime Skill.",
	}}, tool)
	if selected.Status != inference.ToolResultSuccess {
		t.Fatalf("selection=%+v", selected)
	}
	reference, _ := selected.Result["selection_reference"].(string)
	if reference == "" {
		t.Fatalf("missing reference: %+v", selected.Result)
	}

	restarted := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	restarted.RestoreFromCheckpoint(runner.ToCheckpoint())
	executor = skillExecutor(t, actionpolicy.Default(), exampleSkillCatalog(t))
	executor.SetReflectionRecorder(restarted, nil)
	tool = findTool(t, executor, "core.skills__record_selection")
	outcomeCall := inference.ToolCall{ID: "later-outcome", Name: tool.Name, Arguments: map[string]any{"selection_reference": reference, "outcome": "runtime inspection succeeded"}}
	outcome := executor.ExecuteCorrelatedCall(context.Background(), cognitiveexecution.ToolCorrelation{CognitiveRunID: "later-run", OperationStartedAt: now.Add(time.Hour)}, outcomeCall, tool)
	if outcome.Status != inference.ToolResultSuccess {
		t.Fatalf("outcome=%+v", outcome)
	}
	evidence := restarted.ReflectiveEvidence()
	if len(evidence) != 1 || evidence[0].ID != reference || evidence[0].Revision != 2 || !strings.Contains(evidence[0].Summary, "runtime inspection succeeded") || !strings.Contains(evidence[0].Summary, "other-skill") {
		t.Fatalf("correlated evidence=%+v", evidence)
	}
	postOutcome := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	postOutcome.RestoreFromCheckpoint(restarted.ToCheckpoint())
	reflectionProvider := &universalContextProvider{responses: []string{"The recorded outcome is useful."}}
	reflectionScheduler := New(reflectionProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}})
	signal := reflectionSignal("selection-reflection")
	signal.Evidence = postOutcome.ReflectiveEvidence()
	if _, err := reflectionScheduler.Reflect(context.Background(), signal); err != nil {
		t.Fatal(err)
	}
	reflectionContext := joinedInferenceContent(reflectionProvider.capturedRequests()[0].Messages)
	if !strings.Contains(reflectionContext, "runtime inspection succeeded") || !strings.Contains(reflectionContext, "other-skill") || !strings.Contains(reflectionContext, reference) {
		t.Fatalf("reflection context lacks correlated selection: %s", reflectionContext)
	}
	// An identical later submission is idempotent and does not grow state.
	again := executor.ExecuteCorrelatedCall(context.Background(), cognitiveexecution.ToolCorrelation{CognitiveRunID: "another-run", OperationStartedAt: now.Add(2 * time.Hour)}, outcomeCall, tool)
	if again.Status != inference.ToolResultSuccess || len(restarted.ReflectiveEvidence()) != 1 || restarted.ReflectiveEvidence()[0].Revision != 2 {
		t.Fatalf("repeated outcome=%+v evidence=%+v", again, restarted.ReflectiveEvidence())
	}
	invalid := executor.ExecuteCorrelatedCall(context.Background(), cognitiveexecution.ToolCorrelation{CognitiveRunID: "invalid-run", OperationStartedAt: now}, inference.ToolCall{ID: "invalid", Name: tool.Name, Arguments: map[string]any{"selection_reference": "skill-selection:unknown", "outcome": "must not attach"}}, tool)
	if invalid.Status != inference.ToolResultFailure {
		t.Fatalf("invalid=%+v evidence=%+v", invalid, restarted.ReflectiveEvidence())
	}
	var preserved bool
	for _, item := range restarted.ReflectiveEvidence() {
		if item.ID == reference && item.Revision == 2 && strings.Contains(item.Summary, "runtime inspection succeeded") {
			preserved = true
		}
	}
	if !preserved {
		t.Fatalf("invalid reference modified the selection: %+v", restarted.ReflectiveEvidence())
	}
}

func TestCorrelatedSkillMutationProducesOperationalReflectiveEvidence(t *testing.T) {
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
	executor := skillExecutor(t, actionpolicy.Default(), catalog)
	capture := &capturedReflectionEvidence{}
	executor.SetReflectionRecorder(capture, nil)
	tool := findTool(t, executor, "core.skills__author")
	result := executor.ExecuteCorrelatedCall(context.Background(), cognitiveexecution.ToolCorrelation{CognitiveRunID: "run-learning", OperationStartedAt: time.Unix(100, 0).UTC(), Purpose: inference.PurposePlan}, inference.ToolCall{ID: "author", Name: tool.Name, Arguments: map[string]any{"id": "learned", "description": "Learned method.", "instructions": "Use this method."}}, tool)
	if result.Status != inference.ToolResultSuccess || len(capture.items) != 1 || capture.items[0].Kind != "tool_success" || capture.items[0].ID != "run-learning:author" {
		t.Fatalf("result=%+v evidence=%+v", result, capture.items)
	}
}
