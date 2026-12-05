package dollmind

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Config"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func reflectionSignal(id string) ReflectionSignal {
	return ReflectionSignal{ID: id, Source: ReflectionSourceDoll, Reason: "an unexpected outcome changed my understanding", Context: "the result differed from what I expected", InitiatedAt: time.Unix(100, 0).UTC()}
}

func TestReflectionSignalExecutesThroughSharedCognition(t *testing.T) {
	provider := &universalContextProvider{responses: []string{"I learned that my assumption was incomplete."}}
	model := testModelConfiguration("reflection-model", inference.ModelContextBudget{ContextTokens: 1024, OutputTokens: 128, RequiredOverheadTokens: 64})
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}},
		WithTaskModelConfiguration(config.InferenceTaskReflection, provider, model))

	outcome, err := scheduler.Reflect(context.Background(), reflectionSignal("reflect-1"))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Signal.ID != "reflect-1" || outcome.Content == "" {
		t.Fatalf("outcome = %+v", outcome)
	}
	requests := provider.capturedRequests()
	if len(requests) != 1 || requests[0].Purpose != inference.PurposeReflect || requests[0].Model != "reflection-model" {
		t.Fatalf("request = %+v", requests)
	}
	content := joinedInferenceContent(requests[0].Messages)
	inputBudget, _ := model.Budget.InputTokens()
	if tokens := estimatedInferenceTokens(requests[0].Messages); tokens > inputBudget {
		t.Fatalf("reflection input tokens = %d, budget = %d", tokens, inputBudget)
	}
	for _, want := range []string{"unexpected outcome", "Relevant context", "REFLECTION", "not automatically persisted"} {
		if !strings.Contains(content, want) {
			t.Errorf("reflection context missing %q", want)
		}
	}
}

func TestPlanMayInitiateReflectionButDoesNotDoSoAutomatically(t *testing.T) {
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"matters","matters":true,"reason":"changed"}`}}
	planProvider := &universalContextProvider{responses: []string{`{"summary":"pause and reconsider","request_reflection":true,"reflection_reason":"this changed my understanding"}`}}
	reflectProvider := &universalContextProvider{responses: []string{"No further action is needed."}}
	scheduler := New(reflectProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}},
		WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, testModelConfiguration("orient", inference.DefaultModelContextBudget())),
		WithTaskModelConfiguration(config.InferenceTaskPlan, planProvider, testModelConfiguration("plan", inference.DefaultModelContextBudget())),
		WithTaskModelConfiguration(config.InferenceTaskReflection, reflectProvider, testModelConfiguration("reflect", inference.DefaultModelContextBudget())))

	result, err := scheduler.Enter(context.Background(), events.TypeMessage, "something surprising happened")
	if err != nil {
		t.Fatal(err)
	}
	if result.Level != LevelReflect || result.Reflection == nil || result.Reflection.Signal.Source != ReflectionSourcePlan {
		t.Fatalf("result = %+v", result)
	}
	if len(reflectProvider.capturedRequests()) != 1 {
		t.Fatal("requested reflection was not executed")
	}

	plainPlan := &universalContextProvider{responses: []string{makePlanJSON("ordinary plan")}}
	plain := New(reflectProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}},
		WithTaskModelConfiguration(config.InferenceTaskOrient, &universalContextProvider{responses: []string{`{"summary":"matters","matters":true,"reason":"ordinary"}`}}, testModelConfiguration("orient", inference.DefaultModelContextBudget())),
		WithTaskModelConfiguration(config.InferenceTaskPlan, plainPlan, testModelConfiguration("plan", inference.DefaultModelContextBudget())))
	before := len(reflectProvider.capturedRequests())
	plainResult, err := plain.Enter(context.Background(), events.TypeMessage, "ordinary interaction")
	if err != nil || plainResult.Reflection != nil || len(reflectProvider.capturedRequests()) != before {
		t.Fatalf("ordinary interaction reflected automatically: result=%+v err=%v", plainResult, err)
	}
}

type blockingReflectionProvider struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

type zeroRNG struct{}

func (zeroRNG) Float64() float64 { return 0 }

func TestReflectivePressureAutonomouslyEntersL3ThroughPulseLifecycle(t *testing.T) {
	now := time.Unix(500, 0).UTC()
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"experience warrants reconsideration","matters":true,"reason":"several outcomes remain unprocessed","next_cognition":"reflect"}`}}
	reflectProvider := &universalContextProvider{responses: []string{`{"reflection":"I reconsidered the accumulated outcomes.","evidence_settlements":[{"id":"experience-0","revision":1,"disposition":"processed"},{"id":"experience-1","revision":2,"disposition":"processed"},{"id":"experience-2","revision":3,"disposition":"processed"}]}`}}
	model := testModelConfiguration("reflective-pulse", inference.DefaultModelContextBudget())
	scheduler := New(reflectProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}},
		WithTimeProvider(func() time.Time { return now }),
		WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, model),
		WithTaskModelConfiguration(config.InferenceTaskReflection, reflectProvider, model))
	lifecycle, err := NewLifecycle(scheduler)
	if err != nil {
		t.Fatal(err)
	}
	ticks, acknowledgements := make(chan time.Time, 1), make(chan struct{}, 1)
	runner := pulse.NewTestRunner(config.PulseConfig{Enabled: true, IdleHorizon: 3600}, pulse.NewFakeClock(now), zeroRNG{}, logger.New(logger.ErrorLevel, io.Discard), lifecycle, ticks, acknowledgements)
	for index := 0; index < 3; index++ {
		evidence := pulse.ReflectiveEvidence{ID: fmt.Sprintf("experience-%d", index), Kind: "tool_success", Summary: fmt.Sprintf("observable outcome %d", index), OccurredAt: now.Add(time.Duration(index) * time.Second), Weight: .2}
		if err := runner.RecordReflectiveEvidence(evidence); err != nil {
			t.Fatal(err)
		}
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
	if len(orientProvider.capturedRequests()) != 1 || len(reflectProvider.capturedRequests()) != 1 {
		t.Fatalf("orient=%d reflect=%d", len(orientProvider.capturedRequests()), len(reflectProvider.capturedRequests()))
	}
	if got := runner.Snapshot(); got.ReflectivePressure != 0 || len(got.ReflectiveEvidence) != 0 {
		t.Fatalf("processed evidence was not settled: %+v", got)
	}
	context := joinedInferenceContent(reflectProvider.capturedRequests()[0].Messages)
	if !strings.Contains(context, "observable outcome 0") || !strings.Contains(context, "REFLECTION") {
		t.Fatalf("reflection context lacks bounded evidence: %s", context)
	}
}

func TestReflectiveWakeMayDeclineL3AndPreservesEvidence(t *testing.T) {
	now := time.Unix(600, 0).UTC()
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"nothing needs reflection","matters":false,"reason":"ordinary outcomes","next_cognition":"none"}`}}
	reflectionProvider := &failingReflectionProvider{err: errors.New("must not run")}
	model := testModelConfiguration("decline-reflection", inference.DefaultModelContextBudget())
	scheduler := New(reflectionProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, model))
	wake := pulse.PulseWake{ReflectivePressure: .4, ReflectiveEvidence: []pulse.ReflectiveEvidence{{ID: "keep", Kind: "outcome", Summary: "ordinary outcome", OccurredAt: now, Weight: .4}}}
	outcome, err := scheduler.EnterPulseWakeWithOutcome(context.Background(), wake)
	if err != nil || len(outcome.EvidenceSettlements) != 0 || reflectionProvider.callCount() != 0 {
		t.Fatalf("outcome=%+v calls=%d err=%v", outcome, reflectionProvider.callCount(), err)
	}
}

func TestReflectionExplicitlySettlesOnlyPresentedSubset(t *testing.T) {
	now := time.Unix(650, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	for _, id := range []string{"processed", "dismissed", "pending"} {
		if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: id, Kind: "outcome", Summary: id + " experience", OccurredAt: now, Weight: .2}); err != nil {
			t.Fatal(err)
		}
	}
	executor := NewToolExecutor(nil, nil, actionpolicy.Default(), "doll")
	executor.SetReflectionRecorder(runner, nil)
	provider := &universalContextProvider{responses: []string{`{"reflection":"Two experiences are resolved; one needs more work.","evidence_settlements":[{"id":"processed","revision":1,"disposition":"processed"},{"id":"dismissed","revision":2,"disposition":"dismissed"}]}`}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(executor))
	signal := reflectionSignal("partial-settlement")
	signal.Evidence = runner.ReflectiveEvidence()
	outcome, err := scheduler.Reflect(context.Background(), signal)
	if err != nil || len(outcome.Settlements) != 2 {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	remaining := runner.Snapshot().ReflectiveEvidence
	if len(remaining) != 1 || remaining[0].ID != "pending" {
		t.Fatalf("remaining=%+v", remaining)
	}
}

func TestReflectionWithoutSettlementRetainsEvidenceAndRejectsUnknownReference(t *testing.T) {
	now := time.Unix(660, 0).UTC()
	runner := pulse.NewRunner(config.PulseConfig{Enabled: true}, pulse.NewFakeClock(now), nil, logger.New(logger.ErrorLevel, io.Discard), nil)
	if err := runner.RecordReflectiveEvidence(pulse.ReflectiveEvidence{ID: "known", Kind: "outcome", Summary: "needs thought", OccurredAt: now, Weight: .2}); err != nil {
		t.Fatal(err)
	}
	executor := NewToolExecutor(nil, nil, actionpolicy.Default(), "doll")
	executor.SetReflectionRecorder(runner, nil)
	plain := &universalContextProvider{responses: []string{"I considered it but did not resolve it."}}
	scheduler := New(plain, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(executor))
	signal := reflectionSignal("no-settlement")
	signal.Evidence = runner.ReflectiveEvidence()
	if _, err := scheduler.Reflect(context.Background(), signal); err != nil || len(runner.Snapshot().ReflectiveEvidence) != 1 {
		t.Fatalf("err=%v evidence=%+v", err, runner.Snapshot().ReflectiveEvidence)
	}

	invalid := &universalContextProvider{responses: []string{`{"reflection":"done","evidence_settlements":[{"id":"unknown","revision":1,"disposition":"processed"}]}`}}
	scheduler = New(invalid, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(executor))
	if _, err := scheduler.Reflect(context.Background(), signal); err == nil || len(runner.Snapshot().ReflectiveEvidence) != 1 {
		t.Fatalf("unknown settlement err=%v evidence=%+v", err, runner.Snapshot().ReflectiveEvidence)
	}
}

func TestExternalOrientCanEnterReflectionWithoutPlanning(t *testing.T) {
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"correction changes my understanding","matters":true,"reason":"reconsider the corrected expectation","next_cognition":"reflect"}`}}
	reflectProvider := &universalContextProvider{responses: []string{"I reconsidered the correction."}}
	planProvider := &failingReflectionProvider{err: errors.New("planning must not run")}
	model := testModelConfiguration("external-reflection", inference.DefaultModelContextBudget())
	scheduler := New(reflectProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}},
		WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, model),
		WithTaskModelConfiguration(config.InferenceTaskPlan, planProvider, model),
		WithTaskModelConfiguration(config.InferenceTaskReflection, reflectProvider, model))
	result, err := scheduler.Enter(context.Background(), events.TypeMessage, "That expectation was incorrect.")
	if err != nil || result.Level != LevelReflect || result.Reflection == nil || planProvider.callCount() != 0 {
		t.Fatalf("result=%+v plan_calls=%d err=%v", result, planProvider.callCount(), err)
	}
}

type lifecycleDispatcher struct {
	mu       sync.Mutex
	calls    int
	actions  []OutboundAction
	err      error
	afterRun func()
}

func (dispatcher *lifecycleDispatcher) Dispatch(_ context.Context, action OutboundAction) error {
	dispatcher.mu.Lock()
	dispatcher.calls++
	dispatcher.actions = append(dispatcher.actions, action)
	err := dispatcher.err
	after := dispatcher.afterRun
	dispatcher.mu.Unlock()
	if after != nil {
		after()
	}
	return err
}

func (dispatcher *lifecycleDispatcher) callCount() int {
	dispatcher.mu.Lock()
	defer dispatcher.mu.Unlock()
	return dispatcher.calls
}

type failingReflectionProvider struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (provider *failingReflectionProvider) ID() inference.ProviderID { return "failing-reflection" }
func (provider *failingReflectionProvider) Infer(_ context.Context, _ inference.Request) (*inference.Response, error) {
	provider.mu.Lock()
	provider.calls++
	provider.mu.Unlock()
	return nil, provider.err
}

func (provider *failingReflectionProvider) callCount() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.calls
}

func reflectionActionScheduler(reflectionProvider inference.Provider, dispatcher Dispatcher, requestReflection bool) *Scheduler {
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"act","matters":true,"reason":"requested"}`}}
	plan := `{"summary":"send","outbound_action":{"kind":"send_text","content":"hello"}}`
	if requestReflection {
		plan = `{"summary":"send then reconsider","outbound_action":{"kind":"send_text","content":"hello"},"request_reflection":true,"reflection_reason":"the result matters"}`
	}
	planProvider := &universalContextProvider{responses: []string{plan}}
	return New(reflectionProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}},
		WithDispatcher(dispatcher),
		WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, testModelConfiguration("orient", inference.DefaultModelContextBudget())),
		WithTaskModelConfiguration(config.InferenceTaskPlan, planProvider, testModelConfiguration("plan", inference.DefaultModelContextBudget())),
		WithTaskModelConfiguration(config.InferenceTaskReflection, reflectionProvider, testModelConfiguration("reflect", inference.DefaultModelContextBudget())))
}

func TestPlanDispatchesActionBeforeSuccessfulReflectionExactlyOnce(t *testing.T) {
	dispatcher := &lifecycleDispatcher{}
	reflectionProvider := &universalContextProvider{responses: []string{"considered"}}
	scheduler := reflectionActionScheduler(reflectionProvider, dispatcher, true)

	result, err := scheduler.Enter(context.Background(), events.TypeMessage, "send it")
	if err != nil {
		t.Fatal(err)
	}
	if dispatcher.callCount() != 1 || len(reflectionProvider.capturedRequests()) != 1 {
		t.Fatalf("dispatches=%d reflections=%d", dispatcher.callCount(), len(reflectionProvider.capturedRequests()))
	}
	if result.Level != LevelReflect || result.Reflection == nil {
		t.Fatalf("result = %+v", result)
	}
}

func TestReflectionFailureDoesNotSuppressOrDuplicatePlannedAction(t *testing.T) {
	dispatcher := &lifecycleDispatcher{}
	reflectionProvider := &failingReflectionProvider{err: errors.New("reflection unavailable")}
	scheduler := reflectionActionScheduler(reflectionProvider, dispatcher, true)

	result, err := scheduler.Enter(context.Background(), events.TypeMessage, "send it")
	if err != nil {
		t.Fatalf("plan error = %v", err)
	}
	if result == nil || result.Level != LevelPlan || result.Plan == nil || result.ReflectionError == nil ||
		!strings.Contains(result.ReflectionError.Error(), "enter reflection after plan execution") {
		t.Fatalf("completed plan result = %+v", result)
	}
	if dispatcher.callCount() != 1 || reflectionProvider.callCount() != 1 {
		t.Fatalf("dispatches=%d reflections=%d", dispatcher.callCount(), reflectionProvider.callCount())
	}
}

func TestOutboundFailureRemainsPrimaryAndSkipsReflection(t *testing.T) {
	dispatcher := &lifecycleDispatcher{err: errors.New("gateway unavailable")}
	reflectionProvider := &failingReflectionProvider{err: errors.New("must not run")}
	scheduler := reflectionActionScheduler(reflectionProvider, dispatcher, true)

	result, err := scheduler.Enter(context.Background(), events.TypeMessage, "send it")
	if result != nil || err == nil || !strings.Contains(err.Error(), "enter dispatch") || !strings.Contains(err.Error(), "gateway unavailable") {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	if dispatcher.callCount() != 1 || reflectionProvider.callCount() != 0 {
		t.Fatalf("dispatches=%d reflections=%d", dispatcher.callCount(), reflectionProvider.callCount())
	}
}

func TestCancellationAfterDispatchReturnsCompletedPlanWithoutRedispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dispatcher := &lifecycleDispatcher{afterRun: cancel}
	reflectionProvider := &failingReflectionProvider{err: errors.New("must not be called")}
	scheduler := reflectionActionScheduler(reflectionProvider, dispatcher, true)

	result, err := scheduler.Enter(ctx, events.TypeMessage, "send it")
	if err != nil || result == nil || result.Level != LevelPlan || !errors.Is(result.ReflectionError, context.Canceled) {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	if dispatcher.callCount() != 1 || reflectionProvider.callCount() != 0 {
		t.Fatalf("dispatches=%d reflections=%d", dispatcher.callCount(), reflectionProvider.callCount())
	}
}

func TestOrdinaryActionPlanRetainsSingleDispatchWithoutReflection(t *testing.T) {
	dispatcher := &lifecycleDispatcher{}
	reflectionProvider := &failingReflectionProvider{err: errors.New("must not run")}
	scheduler := reflectionActionScheduler(reflectionProvider, dispatcher, false)

	result, err := scheduler.Enter(context.Background(), events.TypeMessage, "send it")
	if err != nil || result == nil || result.Level != LevelPlan {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	if dispatcher.callCount() != 1 || reflectionProvider.callCount() != 0 {
		t.Fatalf("dispatches=%d reflections=%d", dispatcher.callCount(), reflectionProvider.callCount())
	}
}

func (p *blockingReflectionProvider) ID() inference.ProviderID { return "blocking-reflection" }
func (p *blockingReflectionProvider) Infer(ctx context.Context, request inference.Request) (*inference.Response, error) {
	p.once.Do(func() { close(p.entered) })
	select {
	case <-p.release:
		return &inference.Response{Content: "done", ProviderID: p.ID()}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestReflectionRejectsConcurrentDuplicateAndHonorsCancellation(t *testing.T) {
	provider := &blockingReflectionProvider{entered: make(chan struct{}), release: make(chan struct{})}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}})
	signal := reflectionSignal("same-signal")
	done := make(chan error, 1)
	go func() { _, err := scheduler.Reflect(context.Background(), signal); done <- err }()
	<-provider.entered
	if _, err := scheduler.Reflect(context.Background(), signal); !errors.Is(err, ErrReflectionInProgress) {
		t.Fatalf("duplicate error = %v", err)
	}
	close(provider.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scheduler.Reflect(cancelled, reflectionSignal("cancelled")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled error = %v", err)
	}
}

func TestReflectionCanUseMemoryToolsWithoutRequiringThem(t *testing.T) {
	memoryProvider := &fakeMemoryProvider{}
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "recall-reflection", Name: "core.memory__recall", Arguments: map[string]any{"query": "similar experience"}}}},
		{Content: "The recollection changed how I see this."},
	}}
	scheduler := memoryToolScheduler(provider, memoryProvider)
	outcome, err := scheduler.Reflect(context.Background(), reflectionSignal("memory-reflection"))
	if err != nil {
		t.Fatal(err)
	}
	if memoryProvider.recalls != 1 || outcome.Content == "" || len(provider.requests) != 2 {
		t.Fatalf("recalls=%d outcome=%+v requests=%d", memoryProvider.recalls, outcome, len(provider.requests))
	}

	withoutTools := &universalContextProvider{responses: []string{"Nothing needs to change."}}
	plain := New(withoutTools, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}})
	if _, err := plain.Reflect(context.Background(), reflectionSignal("no-memory-reflection")); err != nil {
		t.Fatal(err)
	}
}

func TestReflectionSignalValidationAndPlanValidation(t *testing.T) {
	if _, err := NewReflectionSignal(ReflectionSourceDoll, "", "", time.Now()); !errors.Is(err, ErrInvalidReflection) {
		t.Fatalf("empty reason error = %v", err)
	}
	if _, err := parsePlan(`{"summary":"reflect","request_reflection":true}`); err == nil {
		t.Fatal("plan reflection without reason accepted")
	}
	plan, err := parsePlan(`{"summary":"no reflection"}`)
	if err != nil || plan.RequestReflection {
		t.Fatalf("ordinary plan = %+v, %v", plan, err)
	}
}

func TestIndependentReflectionThroughLifecycle(t *testing.T) {
	provider := &universalContextProvider{responses: []string{"considered"}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}})
	lifecycle, err := NewLifecycle(scheduler)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := lifecycle.EnterReflection(context.Background(), reflectionSignal("independent"))
	if err != nil || outcome.Signal.ID != "independent" {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
}

func TestReflectionCreatesOrdinaryFutureIntention(t *testing.T) {
	now := time.Unix(700, 0).UTC()
	state := &dollstate.DollState{}
	provider := &universalContextProvider{responses: []string{`{"reflection":"I should test this revised expectation later.","request_future_cognition":true,"future_subject":"test expectation","future_reason":"observe whether it holds","future_wake_time":"1970-01-01T00:13:20Z"}`}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithTimeProvider(func() time.Time { return now }))
	outcome, err := scheduler.Reflect(context.Background(), reflectionSignal("future-reflection"))
	if err != nil || outcome.IntentionID == "" || len(state.Intentions.Items) != 1 || state.Intentions.Items[0].State != dollstate.IntentionStatePending {
		t.Fatalf("outcome=%+v intentions=%+v err=%v", outcome, state.Intentions.Items, err)
	}

	wakeProvider := &toolContextProvider{responses: []*inference.Response{{Content: `{"summary":"test now","matters":true,"reason":"due"}`}, {Content: makePlanJSON("ordinary planning completed")}}}
	wakeScheduler := New(wakeProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithTimeProvider(func() time.Time { return time.Unix(900, 0).UTC() }))
	result, err := wakeScheduler.EnterWake(context.Background(), events.IntentionWakePayload{IntentionID: outcome.IntentionID, Subject: "test expectation", Description: "observe whether it holds"})
	if err != nil || result.Level != LevelPlan || state.Intentions.Items[0].State != dollstate.IntentionStateCompleted {
		t.Fatalf("result=%+v intention=%+v err=%v", result, state.Intentions.Items[0], err)
	}
}

func TestIntentionOrientingToReflectionReschedulesOriginalWhenStillUnresolved(t *testing.T) {
	now := time.Unix(700, 0).UTC()
	state := &dollstate.DollState{Intentions: dollstate.Intentions{Items: []dollstate.IntentionItem{{ID: "original", Subject: "reconsider", Description: "unfinished", WakeTime: now.Format(time.RFC3339), State: dollstate.IntentionStatePending}}}}
	orientProvider := &universalContextProvider{responses: []string{`{"summary":"reflection is appropriate","matters":true,"reason":"understanding must change","next_cognition":"reflect"}`}}
	reflectProvider := &universalContextProvider{responses: []string{`{"reflection":"This remains unfinished.","request_future_cognition":true,"future_subject":"reconsider again","future_reason":"observe more evidence","future_wake_time":"1970-01-01T00:13:20Z"}`}}
	model := testModelConfiguration("intention-reflection", inference.DefaultModelContextBudget())
	scheduler := New(reflectProvider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: state}, WithTimeProvider(func() time.Time { return now }),
		WithTaskModelConfiguration(config.InferenceTaskOrient, orientProvider, model), WithTaskModelConfiguration(config.InferenceTaskReflection, reflectProvider, model))
	result, err := scheduler.EnterWake(context.Background(), events.IntentionWakePayload{IntentionID: "original", Subject: "reconsider", Description: "unfinished"})
	if err != nil || result.Level != LevelReflect || len(state.Intentions.Items) != 1 || state.Intentions.Items[0].ID != "original" || state.Intentions.Items[0].State != dollstate.IntentionStatePending || state.Intentions.Items[0].Subject != "reconsider again" {
		t.Fatalf("result=%+v intentions=%+v err=%v", result, state.Intentions.Items, err)
	}
}

func TestReflectionCannotBypassExplicitSkillProhibition(t *testing.T) {
	catalog, _, _ := emptyAuthoringCatalog(t)
	if _, err := catalog.Author(context.Background(), skill.AuthorRequest{ID: "protected-skill", Description: "Protected.", Instructions: []byte("original")}); err != nil {
		t.Fatal(err)
	}
	policy, err := actionpolicy.New([]actionpolicy.Rule{{Capability: skillCapability, Operation: skillOperationRevise, Decision: actionpolicy.DecisionDeny, Message: "reflection may not revise this"}})
	if err != nil {
		t.Fatal(err)
	}
	executor := skillExecutor(t, policy, catalog)
	provider := &toolContextProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "denied", Name: "core.skills__revise", Arguments: map[string]any{"id": "protected-skill", "expected_revision": float64(1), "description": "Changed.", "instructions": "changed"}}}},
		{Content: "The revision was prohibited, so I made no change."},
	}}
	scheduler := New(provider, logger.New(logger.ErrorLevel, io.Discard), &orientMockAPI{state: &dollstate.DollState{}}, WithToolExecutor(executor))
	if _, err := scheduler.Reflect(context.Background(), reflectionSignal("denied-reflection")); err != nil {
		t.Fatal(err)
	}
	loaded, err := catalog.Load(context.Background(), skill.LoadRequest{Reference: skill.Reference{ID: "protected-skill", Revision: 1}})
	if err != nil || !strings.HasSuffix(string(loaded.Instructions), "\noriginal") {
		t.Fatalf("prohibited revision changed Skill: %+v err=%v", loaded, err)
	}
	if result := provider.requests[1].Messages; !strings.Contains(joinedInferenceContent(result), "action_denied") {
		t.Fatal("authorization denial was not returned to Reflection")
	}
}
