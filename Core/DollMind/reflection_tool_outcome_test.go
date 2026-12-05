package dollmind

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	config "github.com/Neon-Dolls/neondoll/Core/Config"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	memory "github.com/Neon-Dolls/neondoll/Core/Memory"
	pulse "github.com/Neon-Dolls/neondoll/Core/Pulse"
	skill "github.com/Neon-Dolls/neondoll/Core/Skill"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func TestFailedMemoryMutationLeavesAssociatedEvidencePending(t *testing.T) {
	now := time.Unix(680, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	for _, id := range []string{"memory-experience", "resolved-experience"} {
		if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: id, Kind: "outcome", Summary: id, OccurredAt: now, Weight: .2}); err != nil {
			t.Fatal(err)
		}
	}
	memoryProvider := &fakeMemoryProvider{remember: func(context.Context, memory.RememberRequest) (memory.RememberResult, error) {
		return memory.RememberResult{}, memory.ErrUnavailable
	}}
	executor := memoryExecutor(memoryProvider)
	executor.SetReflectionRecorder(runner, nil)
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "remember", Name: "core.memory__remember", Arguments: map[string]any{"content": "learned expectation", "media_type": "text/plain", "kind": "experience"}}}},
		{Content: `{"reflection":"The provider failed, so that experience remains unresolved; the other needed no mutation.","evidence_settlements":[{"id":"resolved-experience","revision":2,"disposition":"processed"}]}`},
	}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(executor))
	signal := reflectionSignal("memory-failure")
	signal.Evidence = runner.ReflectiveEvidence()
	if _, err := scheduler.Reflect(context.Background(), signal); err != nil {
		t.Fatal(err)
	}
	remaining := runner.Snapshot().ReflectiveEvidence
	if len(remaining) != 1 || remaining[0].ID != "memory-experience" {
		t.Fatalf("remaining=%+v", remaining)
	}
	if len(provider.requests) != 2 || !strings.Contains(joinedInferenceContent(provider.requests[1].Messages), "memory_unavailable") {
		t.Fatal("Reflection did not observe the failed Memory operation")
	}
}

type failingReflectionSkillManager struct{ err error }

func (f failingReflectionSkillManager) Discover(context.Context, skill.DiscoverRequest) ([]skill.Summary, error) {
	return nil, nil
}
func (f failingReflectionSkillManager) Load(context.Context, skill.LoadRequest) (skill.Loaded, error) {
	return skill.Loaded{}, f.err
}
func (f failingReflectionSkillManager) Author(context.Context, skill.AuthorRequest) (skill.Descriptor, error) {
	return skill.Descriptor{}, f.err
}
func (f failingReflectionSkillManager) Revise(context.Context, skill.ReviseRequest) (skill.Descriptor, error) {
	return skill.Descriptor{}, f.err
}
func (f failingReflectionSkillManager) Retire(context.Context, skill.RetireRequest) (skill.Descriptor, error) {
	return skill.Descriptor{}, f.err
}

func TestFailedSkillRevisionLeavesAssociatedEvidencePending(t *testing.T) {
	now := time.Unix(690, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: "skill-experience", Kind: "outcome", Summary: "Skill needs correction", OccurredAt: now, Weight: .3}); err != nil {
		t.Fatal(err)
	}
	executor := skillExecutor(t, actionpolicy.Default(), failingReflectionSkillManager{err: errors.New("skill persistence unavailable")})
	executor.SetReflectionRecorder(runner, nil)
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "revise", Name: "core.skills__revise", Arguments: map[string]any{"id": "learned", "expected_revision": float64(1), "description": "corrected", "instructions": "Use the corrected method."}}}},
		{Content: "The revision failed, so this remains unresolved."},
	}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(executor))
	signal := reflectionSignal("skill-failure")
	signal.Evidence = runner.ReflectiveEvidence()
	if _, err := scheduler.Reflect(context.Background(), signal); err != nil {
		t.Fatal(err)
	}
	if evidence := runner.Snapshot().ReflectiveEvidence; len(evidence) != 1 || evidence[0].ID != "skill-experience" {
		t.Fatalf("evidence=%+v", evidence)
	}
	if !strings.Contains(joinedInferenceContent(provider.requests[1].Messages), "skill persistence unavailable") {
		t.Fatal("Reflection did not observe the failed Skill revision")
	}
}
