package dollmind

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Config"
	contextbuilder "github.com/Neon-Dolls/neondoll/Core/ContextBuilder"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
	"github.com/Neon-Dolls/neondoll/DollLink/Events"
	"github.com/Neon-Dolls/neondoll/DollState"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

// Level maps to the Doll Mind cognition hierarchy.
type Level int

const (
	LevelReflex  Level = 0
	LevelOrient  Level = 1
	LevelPlan    Level = 2
	LevelReflect Level = 3
	LevelDream   Level = 4
)

// (DefaultRetryDuration removed per M9 P3 review — Core must not invent
// automatic future wake times when cognition completes or fails.)

func (l Level) String() string {
	switch l {
	case LevelReflex:
		return "reflex"
	case LevelOrient:
		return "orient"
	case LevelPlan:
		return "plan"
	case LevelReflect:
		return "reflect"
	case LevelDream:
		return "dream"
	default:
		return "unknown"
	}
}

// MindAPI is the interface between cognition and the inference provider.
type MindAPI interface {
	Inference() inference.Provider
	State() *dollstate.DollState
	// Save durably persists the current Doll State through the Core
	// persistence boundary. Called by Plan after materialising Intention.
	Save() error
}

// Result from a cognition cycle.
type Result struct {
	Level       Level
	Actions     []Action
	StateDirty  bool
	Orientation *Orientation // set when Level is LevelOrient
	Plan        *Plan        // set when Level is LevelPlan
	Reflection  *ReflectionOutcome
	// ReflectionError reports failure of an optional Reflection follow-on.
	// A non-nil value does not invalidate the completed Plan or dispatched
	// action and must not cause the Plan to be replayed.
	ReflectionError error
}

// Action represents something the Doll should do.
type Action struct {
	Type    string
	Payload map[string]any
}

// ActionKind identifies the kind of outbound action Spark may propose.
// Each kind maps to a deterministic Core-mapped action in Doll Link.
type ActionKind string

const (
	// ActionKindSendText means Spark wants to send text content to
	// a connected Body / client through Doll Link.
	ActionKindSendText ActionKind = "send_text"
)

// OutboundAction is a purely semantic proposal of an action Spark wants
// to take. It does NOT contain transport details, connection IDs,
// WebSocket frames, or implementation specifics — those are Core's
// responsibility to resolve in Phase 2.
type OutboundAction struct {
	Kind    ActionKind `json:"kind"`
	Content string     `json:"content"`
}

// Dispatcher dispatches semantic OutboundAction proposals from Plan to
// their Doll Link transport. The Mind has no direct transport access —
// all outbound actions go through this interface.
type Dispatcher interface {
	Dispatch(ctx context.Context, action OutboundAction) error
}

// Option configures the Scheduler.
type Option func(*Scheduler)

// WithDispatcher sets the outbound action dispatcher.
func WithDispatcher(d Dispatcher) Option {
	return func(s *Scheduler) { s.dispatcher = d }
}

// Scheduler manages cognition cycles.
type Scheduler struct {
	provider           inference.Provider
	log                *logger.Logger
	mindAPI            MindAPI
	dispatcher         Dispatcher
	timeProvider       func() time.Time
	toolExecutor       *ToolExecutor
	modelConfiguration config.ModelConfiguration
	contextPolicy      contextbuilder.WindowPolicy
	taskModels         map[config.InferenceTask]taskModel
	reflectionMu       sync.Mutex
	activeReflections  map[string]struct{}
}

type taskModel struct {
	provider      inference.Provider
	configuration config.ModelConfiguration
}

func New(provider inference.Provider, log *logger.Logger, mindAPI MindAPI, opts ...Option) *Scheduler {
	s := &Scheduler{
		provider:     provider,
		log:          log,
		mindAPI:      mindAPI,
		timeProvider: time.Now,
		modelConfiguration: config.ModelConfiguration{
			Name: "default", Provider: "openai", Model: "default", Endpoint: inference.DefaultBaseURL,
			Budget: inference.DefaultModelContextBudget(),
		},
		taskModels:        make(map[config.InferenceTask]taskModel),
		contextPolicy:     contextbuilder.CognitionWindowPolicy(nil),
		activeReflections: make(map[string]struct{}),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ToolCallLimit is the maximum number of tool calls allowed in a single
// Cognition Run (Core 2 default). This counts actual tool calls, not
// provider round-trips.
const ToolCallLimit = cognitiveexecution.DefaultToolCallLimit

// WithTimeProvider sets the reference time source for DueIntentions and
// Intention validation. Production defaults to time.Now; tests use a
// fixed reference time for deterministic behaviour.
func WithTimeProvider(tp func() time.Time) Option {
	return func(s *Scheduler) { s.timeProvider = tp }
}

// WithToolExecutor sets the tool executor for tool-enabled cognition.
// When set, Plan() uses the provider-native tool loop: tools are projected
// from the local body, tool calls are executed via Guard.Execute, and results
// are fed back to the provider until final content is produced.
func WithToolExecutor(executor *ToolExecutor) Option {
	return func(s *Scheduler) { s.toolExecutor = executor }
}

// WithModelConfiguration sets the complete model selected by Core.
func WithModelConfiguration(model config.ModelConfiguration) Option {
	return func(s *Scheduler) { s.modelConfiguration = model }
}

// WithContextWindowPolicy overrides the fresh Cognition Run context strategy.
// It does not permit a run to read Interaction Session history.
func WithContextWindowPolicy(policy contextbuilder.WindowPolicy) Option {
	return func(s *Scheduler) { s.contextPolicy = policy }
}

// WithTaskModelConfiguration binds a Core inference task to its resolved model
// and provider at the runtime composition boundary.
func WithTaskModelConfiguration(task config.InferenceTask, provider inference.Provider, model config.ModelConfiguration) Option {
	return func(s *Scheduler) {
		s.taskModels[task] = taskModel{provider: provider, configuration: model}
	}
}

func (s *Scheduler) modelForTask(task config.InferenceTask) (taskModel, int, error) {
	selected, ok := s.taskModels[task]
	if !ok {
		selected = taskModel{provider: s.provider, configuration: s.modelConfiguration}
	}
	if selected.provider == nil {
		return taskModel{}, 0, fmt.Errorf("cognition model for task %q has no provider", task)
	}
	if err := config.ValidateModelConfiguration(selected.configuration); err != nil {
		return taskModel{}, 0, err
	}
	inputBudget, err := selected.configuration.Budget.InputTokens()
	if err != nil {
		return taskModel{}, 0, err
	}
	return selected, inputBudget, nil
}

// Enter is the cognition entry boundary.
//
// It runs L0 Reflex to determine whether inference is needed:
//
//   - PathSleep  → LevelReflex result (deterministic, handled at L0).
//   - PathOrient → L1 Orient; if the event matters, L2 Plan produces a
//     structured plan. Returns LevelPlan when both L1 and L2
//     complete, LevelOrient when L1 decides the event does not
//     warrant planning.
//
// Enter may mutate Doll State through L2 Plan when the plan requests
// future cognition, materialising a pending Intention into state.
func (s *Scheduler) Enter(ctx context.Context, eventType events.Type, input string) (*Result, error) {
	path := L0Reflex(eventType)

	switch path {
	case PathSleep:
		s.log.Info("cognition sleep — L0 handled deterministically",
			map[string]any{"event_type": string(eventType)})
		return &Result{Level: LevelReflex}, nil
	case PathOrient:
		var err error
		var run *cognitionRunExecution
		ctx, run, err = s.ensureCognitionRun(ctx, cognitionObjective(eventType), "")
		if err != nil {
			return nil, fmt.Errorf("enter cognition run: %w", err)
		}
		s.log.Info("cognition orient — L1 orientation requested",
			map[string]any{"event_type": string(eventType)})
		orient, err := s.Orient(ctx, eventType, input)
		if err != nil {
			return nil, fmt.Errorf("enter orient: %w", err)
		}
		if !orient.Matters {
			return &Result{Level: LevelOrient, Orientation: orient}, nil
		}
		if orient.NextCognition == "none" {
			return &Result{Level: LevelOrient, Orientation: orient}, nil
		}
		if orient.NextCognition == "reflect" {
			source := ReflectionSourceDoll
			if eventType == events.TypePulseSpontaneous {
				source = ReflectionSourcePulse
			}
			signal, signalErr := NewReflectionSignal(source, orient.Reason, input, s.timeProvider())
			if signalErr != nil {
				return nil, fmt.Errorf("enter reflection signal: %w", signalErr)
			}
			signal.IntentionID = run.intention()
			signal.Evidence = reflectionEvidenceFromContext(ctx)
			if len(signal.Evidence) == 0 && s.toolExecutor != nil {
				signal.Evidence = s.toolExecutor.reflectiveEvidence()
			}
			outcome, reflectErr := s.Reflect(ctx, signal)
			if reflectErr != nil {
				return nil, fmt.Errorf("enter reflection: %w", reflectErr)
			}
			return &Result{Level: LevelReflect, Orientation: orient, Reflection: outcome, Plan: outcome.FuturePlan}, nil
		}
		// Event matters — proceed to L2 planning
		s.log.Info("cognition plan — L2 planning requested",
			map[string]any{"event_type": string(eventType), "orientation": orient.Summary})
		plan, dirty, err := s.Plan(ctx, eventType, input, orient)
		if err != nil {
			return nil, fmt.Errorf("enter plan: %w", err)
		}
		result := &Result{Level: LevelPlan, Orientation: orient, Plan: plan, StateDirty: dirty}

		// Dispatch an independently planned action before optional Reflection.
		// Reflection is cognition about the completed plan, not an execution
		// gate. Preserve the established dispatch failure boundary: when the
		// dispatcher fails, return that error and do not obscure it with a
		// second inference attempt.
		if plan.OutboundAction != nil && s.dispatcher != nil {
			if err := s.dispatcher.Dispatch(ctx, *plan.OutboundAction); err != nil {
				s.log.Warn("outbound action dispatch failed", map[string]any{"error": err.Error()})
				return nil, fmt.Errorf("enter dispatch: %w", err)
			}
		}

		if plan.RequestReflection {
			signal, signalErr := NewReflectionSignal(ReflectionSourcePlan, plan.ReflectionReason, plan.Summary, s.timeProvider())
			if signalErr != nil {
				result.ReflectionError = fmt.Errorf("enter reflection signal after plan execution: %w", signalErr)
				s.log.Warn("optional reflection signal failed after plan execution", map[string]any{"error": signalErr.Error()})
				return result, nil
			}
			if run := cognitionRunFromContext(ctx); run != nil {
				signal.IntentionID = run.intention()
				var available []pulse.ReflectiveEvidence
				if s.toolExecutor != nil {
					available = s.toolExecutor.reflectiveEvidence()
				}
				wanted := make(map[string]struct{})
				for _, exchange := range run.snapshotToolExchanges() {
					wanted[run.id+":"+exchange.Call.ID] = struct{}{}
				}
				for _, evidence := range available {
					if _, ok := wanted[evidence.ID]; ok {
						signal.Evidence = append(signal.Evidence, evidence)
					}
				}
				if len(signal.Evidence) == 0 {
					signal.Evidence = available
				}
			}
			outcome, reflectErr := s.Reflect(ctx, signal)
			if reflectErr != nil {
				s.log.Warn("optional reflection failed after plan execution", map[string]any{"error": reflectErr.Error()})
				result.ReflectionError = fmt.Errorf("enter reflection after plan execution: %w", reflectErr)
				return result, nil
			}
			result.Level = LevelReflect
			result.Reflection = outcome
		}

		return result, nil
	default:
		// Defensive: unknown mind paths fall back to sleep.
		return &Result{Level: LevelReflex}, nil
	}
}

// EnterWake is the cognition entry boundary for internal wake events.
//
// The lifecycle is minimal and preserves the originating identity:
//
//	pending → wake cognition → completed or rescheduled pending → Save
//
// A failed cognition leaves the Intention pending with the error surfaced.
// A plan can explicitly request future cognition. In that case the same
// Intention is rescheduled with the plan's updated subject, reason, and wake
// time. This keeps unfinished business durable without persisting a Cognitive
// Run or creating a duplicate intention. Otherwise a successful wake fulfills
// the Intention. matters=false still means the reconsideration was fulfilled.
//
// Steps:
//  1. Find the Intention in Doll State (must be Pending)
//  2. Build inference-facing text from payload fields
//  3. Enter cognition (L0 → L1 → optional L2)
//  4. If cognition succeeds → mark Completed
//  5. If cognition fails → leave Pending, surface the error
//  6. Persist via MindAPI.Save()
func (s *Scheduler) EnterWake(ctx context.Context, payload events.IntentionWakePayload) (*Result, error) {
	if s.mindAPI == nil {
		return nil, fmt.Errorf("enter wake: mind API not set")
	}

	// 1. Find the Intention — must be Pending.
	state := s.mindAPI.State()
	found := false
	for i := range state.Intentions.Items {
		if state.Intentions.Items[i].ID == payload.IntentionID {
			if state.Intentions.Items[i].State != dollstate.IntentionStatePending {
				return nil, fmt.Errorf("enter wake: intention %q is in state %q, expected %q",
					payload.IntentionID, state.Intentions.Items[i].State, dollstate.IntentionStatePending)
			}
			if state.Intentions.Items[i].ResumeSafety == dollstate.IntentionResumeRequiresReview {
				return nil, fmt.Errorf("enter wake: intention %q requires explicit restore review: %s", payload.IntentionID, state.Intentions.Items[i].ResumeReason)
			}
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("enter wake: intention %q not found in state", payload.IntentionID)
	}

	// 2. Build inference-facing text from payload fields.
	text := payload.Subject
	if payload.Description != "" {
		text += "\n" + payload.Description
	}
	if payload.IntentionID != "" {
		text += "\nIntentionID: " + payload.IntentionID
	}

	// 3. Enter cognition (L0 → L1 → optional L2) with the durable
	//    intention identity correlated through any tool/permission boundary.
	ctx, run, err := s.ensureCognitionRun(ctx, cognitionObjective(events.TypeInternalWake), text)
	if err != nil {
		return nil, fmt.Errorf("enter wake: cognition run: %w", err)
	}
	run.setIntentionID(payload.IntentionID)
	result, err := s.Enter(ctx, events.TypeInternalWake, text)
	if err != nil {
		// Cognition failed — leave Intention Pending, surface the error.
		// The caller can decide whether to retry. Core does not invent
		// an automatic new wake time.
		return nil, fmt.Errorf("enter wake: cognition failed: %w", err)
	}

	// 4. Preserve unfinished business only when the plan explicitly asks for a
	//    later wake. Otherwise the reconsideration obligation is fulfilled.
	waiting, waitErr := s.toolExecutor.intentionAwaitingPermission(ctx, payload.IntentionID, permissionResolutionFromContext(ctx))
	if waitErr != nil {
		return nil, fmt.Errorf("enter wake: permission state: %w", waitErr)
	}
	if waiting {
		// The durable permission lifecycle now owns progress. Keep the same
		// due intention pending, but DueIntentions suppresses it until the
		// resolution outcome has been handed back to cognition.
	} else if result.Plan != nil && result.Plan.RequestFutureCognition {
		if err := s.rescheduleIntention(payload.IntentionID, result.Plan); err != nil {
			return nil, fmt.Errorf("enter wake: reschedule intention: %w", err)
		}
		result.StateDirty = true
	} else {
		s.completeIntention(payload.IntentionID)
	}

	// 5. Persist final state.
	if err := s.mindAPI.Save(); err != nil {
		return nil, fmt.Errorf("enter wake: persist completed state: %w", err)
	}

	return result, nil
}

func (s *Scheduler) rescheduleIntention(id string, plan *Plan) error {
	if _, err := s.validateFutureCognition(plan); err != nil {
		return err
	}
	state := s.mindAPI.State()
	for i := range state.Intentions.Items {
		if state.Intentions.Items[i].ID == id {
			state.Intentions.Items[i].Subject = plan.FutureSubject
			state.Intentions.Items[i].Description = plan.FutureReason
			state.Intentions.Items[i].WakeTime = plan.FutureWakeTime
			state.Intentions.Items[i].State = dollstate.IntentionStatePending
			return nil
		}
	}
	return fmt.Errorf("intention %q not found", id)
}

// completeIntention marks an intention as Completed — it will not be
// rediscovered as due by any future recognition loop.
func (s *Scheduler) completeIntention(id string) {
	state := s.mindAPI.State()
	for i := range state.Intentions.Items {
		if state.Intentions.Items[i].ID == id {
			state.Intentions.Items[i].State = dollstate.IntentionStateCompleted
			return
		}
	}
}

// Run executes a cognition cycle at the given level, always calling the provider.
func (s *Scheduler) Run(ctx context.Context, level Level, input string) (*Result, error) {
	ctx, run, err := s.ensureCognitionRun(ctx, "Execute direct "+level.String()+" cognition.", "")
	if err != nil {
		return nil, fmt.Errorf("run cognition context: %w", err)
	}
	if err := run.appendRecord(contextbuilder.CognitionWorkingRecord{
		Role:       contextbuilder.RoleUser,
		Content:    input,
		Provenance: "cognition_run.input",
		Required:   true,
	}); err != nil {
		return nil, fmt.Errorf("run cognition input: %w", err)
	}
	selected, _, err := s.modelForTask(config.InferenceTaskDirectCognition)
	if err != nil {
		return nil, fmt.Errorf("run model context budget: %w", err)
	}
	s.log.Info("cognition run starting",
		map[string]any{"level": level.String(), "input_len": len(input), "run_id": run.id})

	resp, err := s.executeCognition(ctx, run, selected, inference.PurposeRespond, 0,
		"Respond to the direct cognition input at level "+level.String()+".")
	if err != nil {
		return nil, err
	}

	result := &Result{
		Level: level,
		Actions: []Action{{
			Type:    "respond",
			Payload: map[string]any{"text": resp.Content},
		}},
	}

	s.log.Info("cognition run complete",
		map[string]any{"level": level.String(), "tokens": resp.TokensUsed})
	return result, nil
}

// EnterPulseWake admits a spontaneous Pulse cognition run into DollMind.
//
// It is the first-class entry point for spontaneous cognition originating
// from the Pulse runtime, NOT from an external event or due Intention.
//
// The lifecycle is minimal:
//
//	PulseWake → L1 Orient → matters=false: returned (no L2)
//	                        matters=true:  existing L2 Plan path
//
// EnterPulseWake deliberately does NOT use EnterWake (which requires a
// pending Intention, marks it Completed, and persists). It does NOT create
// a synthetic user message, Intention, or Interaction Session. The wake
// evidence is presented as operational context, not as a semantic event.
//
// Errors are surfaced directly; occupancy release is the caller's
// responsibility.
func (s *Scheduler) EnterPulseWake(ctx context.Context, wake pulse.PulseWake) error {
	_, err := s.EnterPulseWakeWithOutcome(ctx, wake)
	return err
}

func (s *Scheduler) EnterPulseWakeWithOutcome(ctx context.Context, wake pulse.PulseWake) (pulse.WakeOutcome, error) {
	input := FormatWakeEvidence(wake)
	ctx, run, err := s.ensureCognitionRun(
		ctx,
		"Orient to this spontaneous internal wake and plan only if it matters.",
		input,
	)
	if err != nil {
		return pulse.WakeOutcome{}, fmt.Errorf("enter pulse wake: %w", err)
	}
	s.log.Info("pulse cognition run starting", map[string]any{"run_id": run.id})
	ctx = withReflectionEvidence(ctx, wake.ReflectiveEvidence)
	result, err := s.Enter(ctx, events.TypePulseSpontaneous, input)
	if err != nil {
		s.log.Warn("pulse wake cognition failed",
			map[string]any{"error": err.Error(), "pressure": wake.Pressure})
		return pulse.WakeOutcome{}, fmt.Errorf("enter pulse wake: %w", err)
	}
	outcome := pulse.WakeOutcome{}
	if result != nil && result.Reflection != nil && !result.Reflection.SettlementCommitted {
		outcome.EvidenceSettlements = append(outcome.EvidenceSettlements, result.Reflection.Settlements...)
	}
	return outcome, nil
}

func cognitionObjective(eventType events.Type) string {
	switch eventType {
	case events.TypeInternalWake:
		return "Reconsider the due internal intention and plan only if it matters."
	case events.TypeCommand:
		return "Orient to the command and plan an appropriate response if it matters."
	case events.TypeMessage:
		return "Orient to the incoming message and plan an appropriate response if it matters."
	case events.TypePulseSpontaneous:
		return "Orient to this spontaneous internal wake and plan only if it matters."
	default:
		return "Orient to the internal cognition event and plan only if it matters."
	}
}

// FormatWakeEvidence formats a PulseWake as inference-facing context text
// for the Orient prompt. It presents operational facts without semantic
// interpretation — Pulse decides that a cognitive moment may begin, Doll
// Mind decides what that moment means.
func FormatWakeEvidence(wake pulse.PulseWake) string {
	text := "This cognition was initiated by your own continuing internal runtime state.\n" +
		"No external event triggered it.\n" +
		"No Intention is due.\n\n" +
		"Operational wake evidence:\n" +
		"  Pressure:              " + fmt.Sprintf("%.4f", wake.Pressure) + "\n" +
		"  Effective pressure:    " + fmt.Sprintf("%.4f", wake.EffectivePressure) + "\n"
	if len(wake.ActivationSignals) > 0 {
		text += "  Activation signals:    " + fmt.Sprintf("%v", wake.ActivationSignals) + "\n"
	}
	if wake.ReflectivePressure > 0 {
		text += "  Reflective pressure:   " + fmt.Sprintf("%.4f", wake.ReflectivePressure) + "\n"
	}
	if len(wake.ReflectiveEvidence) > 0 {
		text += "  Unprocessed reflective evidence:\n"
		for _, evidence := range wake.ReflectiveEvidence {
			text += fmt.Sprintf("    - [%s] %s (%s revision %d, count %d)\n", evidence.Kind, evidence.Summary, evidence.ID, evidence.Revision, evidence.Count)
		}
	}
	if wake.Inhibition.Cooldown > 0 || wake.Inhibition.Budget > 0 {
		text += "  Inhibition (cooldown/budget): " +
			fmt.Sprintf("%.4f/%.4f\n",
				wake.Inhibition.Cooldown,
				wake.Inhibition.Budget)
	}
	if len(wake.Subjects) > 0 {
		text += "  Subjects:\n"
		for _, s := range wake.Subjects {
			var subjSignals string
			if s.Neglect > 0 {
				subjSignals += fmt.Sprintf("neglect=%.4f ", s.Neglect)
			}
			if s.Change > 0 {
				subjSignals += fmt.Sprintf("change=%.4f ", s.Change)
			}
			if s.Unfinished > 0 {
				subjSignals += fmt.Sprintf("unfinished=%.4f ", s.Unfinished)
			}
			text += "    - " + s.SubjectID + " (" + subjSignals + ")\n"
		}
	} else {
		text += "  Subjects: (none — idle-only wake)\n"
	}
	text += "  Random sample:         " + fmt.Sprintf("%.4f", wake.RandomSample) + "\n"
	return text
}

// Make Scheduler implement pulse.MindEntrance
var _ pulse.MindEntrance = (*Scheduler)(nil)
