package dollmind

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Neon-Dolls/neondoll/Core/Config"
	contextbuilder "github.com/Neon-Dolls/neondoll/Core/ContextBuilder"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
)

// ReflectionSource identifies the cognitive boundary that deliberately
// created a Reflection signal. It is provenance, not authority.
type ReflectionSource string

const (
	ReflectionSourceDoll  ReflectionSource = "doll"
	ReflectionSourcePlan  ReflectionSource = "plan"
	ReflectionSourcePulse ReflectionSource = "pulse"
)

var (
	ErrInvalidReflection    = errors.New("dollmind: invalid reflection signal")
	ErrReflectionInProgress = errors.New("dollmind: reflection signal already in progress")
)

// ReflectionSignal is an ephemeral, Core-owned opportunity to reconsider
// something. Durable future reconsideration remains an Intention; Cognitive
// Runs and processed Reflection signals are intentionally not persisted.
type ReflectionSignal struct {
	ID          string
	Source      ReflectionSource
	Reason      string
	Context     string
	InitiatedAt time.Time
	IntentionID string
	Evidence    []pulse.ReflectiveEvidence
}

type reflectionEvidenceContextKey struct{}

func withReflectionEvidence(ctx context.Context, evidence []pulse.ReflectiveEvidence) context.Context {
	return context.WithValue(ctx, reflectionEvidenceContextKey{}, append([]pulse.ReflectiveEvidence(nil), evidence...))
}

func reflectionEvidenceFromContext(ctx context.Context) []pulse.ReflectiveEvidence {
	evidence, _ := ctx.Value(reflectionEvidenceContextKey{}).([]pulse.ReflectiveEvidence)
	return append([]pulse.ReflectiveEvidence(nil), evidence...)
}

// ReflectionOutcome is the bounded cognition result. Content is deliberately
// open-ended and is not automatically persisted as memory or Self state.
type ReflectionOutcome struct {
	Signal              ReflectionSignal
	Content             string
	IntentionID         string
	Settlements         []pulse.EvidenceSettlement
	FuturePlan          *Plan
	SettlementCommitted bool
}

// NewReflectionSignal creates a stable signal identity at the actual moment
// Core recognizes the opportunity. Callers may preserve that value across a
// retry, but signals are not durable scheduling records.
func NewReflectionSignal(source ReflectionSource, reason, context string, at time.Time) (ReflectionSignal, error) {
	signal := ReflectionSignal{
		ID:          uuid.NewString(),
		Source:      source,
		Reason:      strings.TrimSpace(reason),
		Context:     strings.TrimSpace(context),
		InitiatedAt: at.UTC(),
	}
	if err := signal.Validate(); err != nil {
		return ReflectionSignal{}, err
	}
	return signal, nil
}

func (signal ReflectionSignal) Validate() error {
	if strings.TrimSpace(signal.ID) == "" || strings.TrimSpace(signal.Reason) == "" || signal.InitiatedAt.IsZero() {
		return ErrInvalidReflection
	}
	switch signal.Source {
	case ReflectionSourceDoll, ReflectionSourcePlan, ReflectionSourcePulse:
		return nil
	default:
		return ErrInvalidReflection
	}
}

// Reflect executes one distinct Reflection signal through the shared,
// tool-enabled CognitiveExecution engine. The signal ID prevents concurrent
// duplicate processing without turning Reflection into a persistent job queue.
func (s *Scheduler) Reflect(ctx context.Context, signal ReflectionSignal) (*ReflectionOutcome, error) {
	if err := signal.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.reflectionMu.Lock()
	if _, exists := s.activeReflections[signal.ID]; exists {
		s.reflectionMu.Unlock()
		return nil, ErrReflectionInProgress
	}
	s.activeReflections[signal.ID] = struct{}{}
	s.reflectionMu.Unlock()
	defer func() {
		s.reflectionMu.Lock()
		delete(s.activeReflections, signal.ID)
		s.reflectionMu.Unlock()
	}()

	evidence := formatReflectionEvidence(signal)
	ctx, run, err := s.ensureCognitionRun(ctx, "Reflect on a meaningful experience or change in understanding.", "")
	if err != nil {
		return nil, fmt.Errorf("reflection cognition run: %w", err)
	}
	if signal.IntentionID != "" && run.intention() == "" {
		run.setIntentionID(signal.IntentionID)
	}
	if err := run.appendRecord(contextbuilder.CognitionWorkingRecord{
		Role:       contextbuilder.RoleUser,
		Content:    evidence,
		Provenance: "cognition_run.reflection_signal",
		Required:   true,
	}); err != nil {
		return nil, fmt.Errorf("reflection signal context: %w", err)
	}
	selected, _, err := s.modelForTask(config.InferenceTaskReflection)
	if err != nil {
		return nil, fmt.Errorf("reflection model context budget: %w", err)
	}
	response, err := s.executeCognition(ctx, run, selected, inference.PurposeReflect, 0.3, reflectionInstruction)
	if err != nil {
		return nil, fmt.Errorf("reflection cognitive execution: %w", err)
	}
	content, future, settlements, err := parseReflectionResponse(response.Content, signal.Evidence)
	if err != nil {
		return nil, fmt.Errorf("reflection response: %w", err)
	}
	outcome := &ReflectionOutcome{Signal: signal, Content: content, Settlements: settlements, FuturePlan: future}
	if future != nil {
		if signal.IntentionID == "" {
			before := len(s.mindAPI.State().Intentions.Items)
			if _, err := s.materialiseIntention(future); err != nil {
				return nil, fmt.Errorf("reflection intention: %w", err)
			}
			outcome.IntentionID = s.mindAPI.State().Intentions.Items[before].ID
		}
	}
	if signal.Source != ReflectionSourcePulse && s.toolExecutor != nil {
		if err := s.toolExecutor.settleReflectiveEvidence(settlements); err != nil {
			return nil, fmt.Errorf("reflection evidence settlement: %w", err)
		}
		outcome.SettlementCommitted = true
	}
	return outcome, nil
}

type reflectionResponse struct {
	Reflection             string                     `json:"reflection"`
	RequestFutureCognition bool                       `json:"request_future_cognition,omitempty"`
	FutureSubject          string                     `json:"future_subject,omitempty"`
	FutureReason           string                     `json:"future_reason,omitempty"`
	FutureWakeTime         string                     `json:"future_wake_time,omitempty"`
	EvidenceSettlements    []pulse.EvidenceSettlement `json:"evidence_settlements,omitempty"`
}

func parseReflectionResponse(raw string, presented []pulse.ReflectiveEvidence) (string, *Plan, []pulse.EvidenceSettlement, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed, nil, nil, nil
	}
	var parsed reflectionResponse
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", nil, nil, err
	}
	if strings.TrimSpace(parsed.Reflection) == "" {
		return "", nil, nil, errors.New("structured reflection is missing reflection")
	}
	if err := pulse.ValidateEvidenceSettlements(presented, parsed.EvidenceSettlements); err != nil {
		return "", nil, nil, fmt.Errorf("structured reflection evidence settlement: %w", err)
	}
	if !parsed.RequestFutureCognition {
		return parsed.Reflection, nil, parsed.EvidenceSettlements, nil
	}
	return parsed.Reflection, &Plan{RequestFutureCognition: true, FutureSubject: parsed.FutureSubject, FutureReason: parsed.FutureReason, FutureWakeTime: parsed.FutureWakeTime}, parsed.EvidenceSettlements, nil
}

func formatReflectionEvidence(signal ReflectionSignal) string {
	text := "Reflection signal " + signal.ID + "\n" +
		"Initiated by: " + string(signal.Source) + "\n" +
		"Recognized at: " + signal.InitiatedAt.Format(time.RFC3339Nano) + "\n" +
		"Why reflection may be worthwhile: " + signal.Reason
	if signal.Context != "" {
		text += "\nRelevant context: " + signal.Context
	}
	if signal.IntentionID != "" {
		text += "\nOriginating intention: " + signal.IntentionID
	}
	if len(signal.Evidence) > 0 {
		text += "\nPresented evidence (settle only exact IDs and revisions you actually processed or deliberately dismissed):"
		for _, evidence := range signal.Evidence {
			text += fmt.Sprintf("\n- %s revision %d [%s]: %s", evidence.ID, evidence.Revision, evidence.Kind, evidence.Summary)
		}
	}
	return text
}

const reflectionInstruction = `This is REFLECTION: an open opportunity to reconsider what happened, why it matters, whether your prior understanding still fits, and whether anything is worth learning, remembering, investigating, or approaching differently. You may selectively use Recall, Remember, and Skill discovery/authoring/revision/retirement tools through their ordinary authorization boundaries. Tool results are observable outcomes: never report a failed mutation as successful learning. Memory is contextual evidence, not authority. You may conclude that nothing should change, and you need not take an action or retain a memory. Do not initiate another Reflection from this Reflection. Your reflection is not automatically persisted as Memory or Self. Natural language settles no evidence. To explicitly process or dismiss presented evidence, return only JSON: {"reflection":"your considered reflection","evidence_settlements":[{"id":"presented stable ID","revision":1,"disposition":"processed or dismissed"}],"request_future_cognition":false}. Include only evidence you actually resolved; failed or incomplete work may remain pending. If future cognition is genuinely warranted, also provide future_subject, future_reason, and future_wake_time. Core will use the ordinary durable Intention lifecycle; do not use this merely to continue Reflection recursively.`
