package dollmind

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/Config"
	contextbuilder "github.com/Neon-Dolls/neondoll/Core/ContextBuilder"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
	"github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type cognitionContextCall struct {
	runID    string
	purpose  inference.Purpose
	messages []inference.Message
}

func TestAutonomousCognitionUsesFreshCompactedRunWithoutSessionTranscript(t *testing.T) {
	store, err := persistence.NewStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sessions := session.New(store.(session.Store))
	interactionSession, err := sessions.Create(context.Background(), session.CreateRequest{Owner: session.Owner{Kind: session.OwnerGateway, InstanceID: "gateway"}, ExternalConversationRef: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	history := store.(contextbuilder.HistoryStore)
	if _, err = history.AppendSessionMessages(context.Background(), interactionSession.ID, []contextbuilder.NewHistoryMessage{{TurnID: session.NewTurnID(), Role: contextbuilder.RoleUser, Content: "SESSION TRANSCRIPT SENTINEL"}}); err != nil {
		t.Fatal(err)
	}

	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "fresh-cognition", CanonicalName: "Spark"}}
	state.Intentions.Items = append(state.Intentions.Items, dollstate.IntentionItem{ID: "active-intention", Subject: "inspect outcome", Description: "resolve the active intention", State: dollstate.IntentionStatePending})
	state.Goals.Items = append(state.Goals.Items, dollstate.GoalItem{ID: "large-goal", Name: "large optional goal", Description: strings.Repeat("large operational detail ", 600), State: dollstate.GoalStateActive})
	provider := &cognitionContextProvider{}
	model := testModelConfiguration("tight-cognition", inference.ModelContextBudget{ContextTokens: 1200, OutputTokens: 160, RequiredOverheadTokens: 160})
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), &orientMockAPI{state: state}, WithModelConfiguration(model), WithTaskModelConfiguration(config.InferenceTaskOrient, provider, model), WithTaskModelConfiguration(config.InferenceTaskPlan, provider, model))
	wake := pulse.PulseWake{Pressure: .8, EffectivePressure: .7, Subjects: []pulse.SubjectActivation{{SubjectID: "active-intention", Unfinished: 1}}}
	if err = scheduler.EnterPulseWake(context.Background(), wake); err != nil {
		t.Fatal(err)
	}
	calls := provider.snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls=%d", len(calls))
	}
	first := joinedInferenceContent(calls[0].messages)
	for _, required := range []string{"Cognition Run objective", "wake evidence", "active-intention", "resolve the active intention", "Deterministic compact context record"} {
		if !strings.Contains(first, required) {
			t.Errorf("fresh cognition context missing %q", required)
		}
	}
	if strings.Contains(first, "SESSION TRANSCRIPT SENTINEL") {
		t.Fatal("autonomous cognition inherited an Interaction Session transcript")
	}
	var compacted *inference.Message
	for index := range calls[0].messages {
		message := &calls[0].messages[index]
		if strings.HasPrefix(message.Provenance, "context.compacted.") {
			compacted = message
		}
	}
	if compacted == nil || compacted.Role == "system" || compacted.TrustLevel == "" {
		t.Fatalf("provider-visible compact cognition data lost role/trust: %+v", compacted)
	}
	if calls[0].messages[0].Role != "system" || calls[0].messages[0].Provenance != "" || calls[0].messages[0].TrustLevel != "" {
		t.Fatalf("cognition instructions were not kept separate: %+v", calls[0].messages[0])
	}
	canonicalFound := false
	for _, message := range calls[0].messages {
		if message.Provenance == "doll.identity" && message.TrustLevel == string(contextbuilder.TrustCanonicalState) {
			canonicalFound = true
		}
	}
	if !canonicalFound {
		t.Fatal("canonical cognition trust did not reach provider request")
	}
	for _, call := range calls {
		if tokens := estimatedInferenceTokens(call.messages); tokens > 880 {
			t.Fatalf("tight cognition context tokens=%d, input budget=880", tokens)
		}
	}
}

type cognitionContextProvider struct {
	mu    sync.Mutex
	calls []cognitionContextCall
}

func (provider *cognitionContextProvider) ID() inference.ProviderID { return "context-test" }

func (provider *cognitionContextProvider) Infer(ctx context.Context, request inference.Request) (*inference.Response, error) {
	provider.mu.Lock()
	provider.calls = append(provider.calls, cognitionContextCall{
		runID:    CognitionRunID(ctx),
		purpose:  request.Purpose,
		messages: append([]inference.Message(nil), request.Messages...),
	})
	provider.mu.Unlock()
	if request.Purpose == inference.PurposeOrient {
		return &inference.Response{Content: `{"summary":"pulse orientation","matters":true,"reason":"a goal needs attention"}`}, nil
	}
	return &inference.Response{Content: `{"summary":"continue deliberately","observations":[],"request_future_cognition":false}`}, nil
}

func (provider *cognitionContextProvider) snapshot() []cognitionContextCall {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return append([]cognitionContextCall(nil), provider.calls...)
}

func TestPulseExecutionUsesOneBoundedCognitionRunAcrossOrientAndPlan(t *testing.T) {
	state := &dollstate.DollState{
		Identity: dollstate.Identity{DollID: "doll-context", CanonicalName: "Spark"},
		Soul:     dollstate.Soul{Content: "curious and careful"},
	}
	for index := 0; index < 500; index++ {
		state.Goals.Items = append(state.Goals.Items, dollstate.GoalItem{
			Name:        "goal",
			Description: strings.Repeat("large optional context ", 20),
		})
	}
	provider := &cognitionContextProvider{}
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), &orientMockAPI{state: state})
	wake := pulse.PulseWake{Pressure: 0.72, EffectivePressure: 0.61, RandomSample: 0.04}

	if err := scheduler.EnterPulseWake(context.Background(), wake); err != nil {
		t.Fatalf("EnterPulseWake: %v", err)
	}
	calls := provider.snapshot()
	if len(calls) != 2 {
		t.Fatalf("inference calls = %d, want Orient and Plan", len(calls))
	}
	if calls[0].runID == "" || calls[1].runID != calls[0].runID {
		t.Fatalf("run IDs = %q, %q; want one non-empty identity", calls[0].runID, calls[1].runID)
	}
	if calls[0].purpose != inference.PurposeOrient || calls[1].purpose != inference.PurposePlan {
		t.Fatalf("purposes = %q, %q", calls[0].purpose, calls[1].purpose)
	}
	orientContext := joinedInferenceContent(calls[0].messages)
	for _, required := range []string{"doll-context", "Spark", "Cognition Run objective", "Operational wake evidence", "0.7200"} {
		if !strings.Contains(orientContext, required) {
			t.Errorf("Orient context missing %q", required)
		}
	}
	if strings.Contains(orientContext, strings.Repeat("large optional context ", 20)) {
		t.Error("oversized optional Goals should not displace bounded required context")
	}
	if got := len([]rune(orientContext)); got > defaultCognitiveInputBudget*4 {
		t.Fatalf("bounded context has %d runes, budget approximation permits at most %d", got, defaultCognitiveInputBudget*4)
	}
	if planContext := joinedInferenceContent(calls[1].messages); !strings.Contains(planContext, "L1 Orientation") || !strings.Contains(planContext, "pulse orientation") {
		t.Fatalf("Plan context does not include run-local L1 working state: %s", planContext)
	}
}

func TestSeparatePulseCognitionRunsAreIsolated(t *testing.T) {
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "isolated", CanonicalName: "Spark"}}
	provider := &cognitionContextProvider{}
	scheduler := New(provider, logger.New(logger.ErrorLevel, nil), &orientMockAPI{state: state})

	for _, pressure := range []float64{0.31, 0.89} {
		if err := scheduler.EnterPulseWake(context.Background(), pulse.PulseWake{Pressure: pressure, EffectivePressure: pressure}); err != nil {
			t.Fatalf("EnterPulseWake(%v): %v", pressure, err)
		}
	}
	calls := provider.snapshot()
	if len(calls) != 4 {
		t.Fatalf("inference calls = %d, want four", len(calls))
	}
	if calls[0].runID != calls[1].runID || calls[2].runID != calls[3].runID || calls[0].runID == calls[2].runID {
		t.Fatalf("run identities are not stable and isolated: %q %q %q %q", calls[0].runID, calls[1].runID, calls[2].runID, calls[3].runID)
	}
	if strings.Contains(joinedInferenceContent(calls[2].messages), "0.3100") {
		t.Error("second cognition run inherited first run's wake evidence")
	}
}

func joinedInferenceContent(messages []inference.Message) string {
	parts := make([]string, len(messages))
	for index, message := range messages {
		parts[index] = message.Content
	}
	return strings.Join(parts, "\n")
}
