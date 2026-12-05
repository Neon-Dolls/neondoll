package dollmind

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	config "github.com/Neon-Dolls/neondoll/Core/Config"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	pulse "github.com/Neon-Dolls/neondoll/Core/Pulse"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	dollstate "github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type countingReflectionStore struct {
	*pulse.Runner
	settlementCalls int
}

func (store *countingReflectionStore) SettleReflectiveEvidence(settlements []pulse.EvidenceSettlement) error {
	store.settlementCalls++
	return store.Runner.SettleReflectiveEvidence(settlements)
}

func reflectionStoreExecutor(store *countingReflectionStore) *ToolExecutor {
	executor := NewToolExecutor(nil, nil, actionpolicy.Default(), "doll")
	executor.SetReflectionRecorder(store, nil)
	return executor
}

func TestPulseDrivenReflectionHasOnePulseOwnedSettlement(t *testing.T) {
	now := time.Unix(1200, 0).UTC()
	ticks, acknowledgements := make(chan time.Time, 1), make(chan struct{}, 1)
	runner := pulse.NewTestRunner(config.PulseConfig{Enabled: true, IdleHorizon: 3600}, pulse.NewFakeClock(now), zeroRNG{}, logger.New(logger.ErrorLevel, io.Discard), nil, ticks, acknowledgements)
	store := &countingReflectionStore{Runner: runner}
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"reflect","matters":true,"reason":"process evidence","next_cognition":"reflect"}`}}
	reflectProvider := &universalContextProvider{responses: []string{`{"reflection":"processed","evidence_settlements":[{"id":"pulse-evidence","revision":1,"disposition":"processed"}]}`}}
	model := testModelConfiguration("pulse-owner", inference.DefaultModelContextBudget())
	scheduler := New(reflectProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(reflectionStoreExecutor(store)), WithTimeProvider(func() time.Time { return now }), WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, model), WithTaskModelConfiguration(config.InferenceTaskReflection, reflectProvider, model))
	lifecycle, err := NewLifecycle(scheduler)
	if err != nil {
		t.Fatal(err)
	}
	runner.SetMindEntrance(lifecycle)
	if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: "pulse-evidence", Kind: "outcome", Summary: "process me", OccurredAt: now, Weight: .9}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer runner.Stop()
	ticks <- now
	select {
	case <-acknowledgements:
	case <-time.After(5 * time.Second):
		t.Fatal("Pulse lifecycle timed out")
	}
	if store.settlementCalls != 0 || len(runner.ReflectiveEvidence()) != 0 {
		t.Fatalf("DollMind settlements=%d evidence=%+v", store.settlementCalls, runner.ReflectiveEvidence())
	}
}

func TestDirectReflectionCommitsSettlementOnce(t *testing.T) {
	now := time.Unix(1300, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	store := &countingReflectionStore{Runner: runner}
	if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: "direct", Kind: "outcome", Summary: "direct", OccurredAt: now, Weight: .2}); err != nil {
		t.Fatal(err)
	}
	provider := &universalContextProvider{responses: []string{`{"reflection":"done","evidence_settlements":[{"id":"direct","revision":1,"disposition":"processed"}]}`}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(reflectionStoreExecutor(store)))
	signal := reflectionSignal("direct-owner")
	signal.Evidence = runner.ReflectiveEvidence()
	if _, err := scheduler.Reflect(context.Background(), signal); err != nil {
		t.Fatal(err)
	}
	if store.settlementCalls != 1 || len(runner.ReflectiveEvidence()) != 0 {
		t.Fatalf("settlements=%d evidence=%+v", store.settlementCalls, runner.ReflectiveEvidence())
	}
}

func TestPlanFollowingReflectionCommitsSettlementOnce(t *testing.T) {
	now := time.Unix(1400, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	store := &countingReflectionStore{Runner: runner}
	if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: "plan-evidence", Kind: "outcome", Summary: "plan outcome", OccurredAt: now, Weight: .2}); err != nil {
		t.Fatal(err)
	}
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"plan","matters":true,"reason":"act","next_cognition":"plan"}`}}
	planProvider := &universalContextProvider{responses: []string{`{"summary":"act then reflect","request_reflection":true,"reflection_reason":"evaluate it"}`}}
	reflectProvider := &universalContextProvider{responses: []string{`{"reflection":"evaluated","evidence_settlements":[{"id":"plan-evidence","revision":1,"disposition":"processed"}]}`}}
	model := testModelConfiguration("plan-owner", inference.DefaultModelContextBudget())
	scheduler := New(reflectProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(reflectionStoreExecutor(store)), WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, model), WithTaskModelConfiguration(config.InferenceTaskPlan, planProvider, model), WithTaskModelConfiguration(config.InferenceTaskReflection, reflectProvider, model))
	result, err := scheduler.Enter(context.Background(), events.TypeMessage, "act")
	if err != nil || result.Reflection == nil {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if store.settlementCalls != 1 || len(runner.ReflectiveEvidence()) != 0 {
		t.Fatalf("settlements=%d evidence=%+v", store.settlementCalls, runner.ReflectiveEvidence())
	}
}

func TestDirectSettlementPersistenceFailureIsSurfacedOnce(t *testing.T) {
	now := time.Unix(1500, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	store := &countingReflectionStore{Runner: runner}
	if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: "durable", Kind: "outcome", Summary: "must remain", OccurredAt: now, Weight: .2}); err != nil {
		t.Fatal(err)
	}
	runner.CheckpointWriter = func(pulse.PulseCheckpoint) error { return errors.New("checkpoint unavailable") }
	provider := &universalContextProvider{responses: []string{`{"reflection":"processed","evidence_settlements":[{"id":"durable","revision":1,"disposition":"processed"}]}`}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(reflectionStoreExecutor(store)))
	signal := reflectionSignal("failed-settlement")
	signal.Evidence = runner.ReflectiveEvidence()
	if _, err := scheduler.Reflect(context.Background(), signal); err == nil {
		t.Fatal("settlement persistence failure was hidden")
	}
	if store.settlementCalls != 1 || len(runner.ReflectiveEvidence()) != 1 {
		t.Fatalf("settlements=%d evidence=%+v", store.settlementCalls, runner.ReflectiveEvidence())
	}
}
