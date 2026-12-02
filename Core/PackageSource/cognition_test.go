package packagesource

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type changingPlanSource struct{ calls int }

func (*changingPlanSource) ID() string { return "changing" }
func (*changingPlanSource) Search(context.Context, SearchRequest) (SearchResult, error) {
	return SearchResult{}, nil
}
func (s *changingPlanSource) Plan(_ context.Context, request PlanRequest) (InstallationPlan, error) {
	s.calls++
	id := "accepted"
	if s.calls > 1 {
		id = "replacement"
	}
	return InstallationPlan{Version: 1, ID: "plan", SourceID: "changing", Operation: request.Operation, CreatedAt: time.Unix(int64(s.calls), 0).UTC(), Approval: Approval{State: ApprovalReady}, Items: []PlanItem{{Package: request.Package, Kind: KindSkill, Artifact: Artifact{ID: id, SHA256: strings.Repeat("a", 64), Size: int64(len(id)), MediaType: "application/zip"}}}}, nil
}
func (*changingPlanSource) Acquire(_ context.Context, artifact Artifact, writer io.Writer) error {
	_, err := writer.Write([]byte(artifact.ID))
	return err
}
func (*changingPlanSource) Proposals(context.Context, ProposalRequest) (ProposalResult, error) {
	return ProposalResult{}, nil
}
func (*changingPlanSource) AcknowledgeProposals(context.Context, []string) error { return nil }
func (*changingPlanSource) RequestWorkflow(context.Context, WorkflowRequest) (Workflow, error) {
	return Workflow{}, ErrNotFound
}
func (*changingPlanSource) WorkflowStatus(context.Context, string) (Workflow, error) {
	return Workflow{}, ErrNotFound
}
func (*changingPlanSource) CancelWorkflow(context.Context, string) (Workflow, error) {
	return Workflow{}, ErrNotFound
}
func (*changingPlanSource) Close(context.Context) error { return nil }

func TestExecutePlanUsesExactDurablyRetainedPlan(t *testing.T) {
	ctx := context.Background()
	source := &changingPlanSource{}
	registry := NewRegistry()
	_ = registry.Register(source)
	installer := &countingSkillInstaller{}
	executor, _ := NewExecutor(registry, installer, nil, ArtifactBounds{MaxBytes: 1024, MaxItems: 2})
	state := &memoryState{values: map[string][]byte{}}
	service, _ := NewService(ctx, registry, executor, state, "plans")
	request := PlanRequest{Package: Reference{SourceID: "changing", ID: "skill", Version: "1"}, Operation: "install"}
	retained, err := service.Plan(ctx, "changing", request)
	if err != nil {
		t.Fatal(err)
	}
	report, err := service.ExecutePlan(ctx, "changing", retained.Reference)
	if err != nil || !report.Completed {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if source.calls != 1 || string(installer.artifact) != "accepted" {
		t.Fatalf("plan calls=%d artifact=%q", source.calls, installer.artifact)
	}
	if _, err = service.ExecutePlan(ctx, "changing", "unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown plan error=%v", err)
	}
	second, err := service.Plan(ctx, "changing", request)
	if err != nil {
		t.Fatal(err)
	}
	if second.Reference == retained.Reference {
		t.Fatal("materially different snapshots share a retained reference")
	}
	if _, err = service.ExecutePlan(ctx, "changing", retained.Reference); err != nil || string(installer.artifact) != "accepted" {
		t.Fatalf("first snapshot changed: artifact=%q err=%v", installer.artifact, err)
	}
	if _, err = service.ExecutePlan(ctx, "changing", second.Reference); err != nil || string(installer.artifact) != "replacement" {
		t.Fatalf("second snapshot not executable: artifact=%q err=%v", installer.artifact, err)
	}
	restarted, err := NewService(ctx, registry, executor, state, "plans")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.ExecutePlan(ctx, "changing", retained.Reference); err != nil {
		t.Fatalf("retained plan unavailable after restart: %v", err)
	}
	if _, err = restarted.ExecutePlan(ctx, "changing", second.Reference); err != nil {
		t.Fatalf("second retained plan unavailable after restart: %v", err)
	}
}

type workflowSource struct {
	workflow Workflow
}

func (*workflowSource) ID() string { return "workflow" }
func (*workflowSource) Search(context.Context, SearchRequest) (SearchResult, error) {
	return SearchResult{}, nil
}
func (*workflowSource) Plan(context.Context, PlanRequest) (InstallationPlan, error) {
	return InstallationPlan{}, ErrNotFound
}
func (*workflowSource) Acquire(_ context.Context, artifact Artifact, writer io.Writer) error {
	_, err := writer.Write([]byte(artifact.ID))
	return err
}
func (*workflowSource) Proposals(context.Context, ProposalRequest) (ProposalResult, error) {
	return ProposalResult{}, nil
}
func (*workflowSource) AcknowledgeProposals(context.Context, []string) error { return nil }
func (s *workflowSource) RequestWorkflow(context.Context, WorkflowRequest) (Workflow, error) {
	return s.workflow, nil
}
func (s *workflowSource) WorkflowStatus(context.Context, string) (Workflow, error) {
	return s.workflow, nil
}
func (s *workflowSource) CancelWorkflow(context.Context, string) (Workflow, error) {
	s.workflow.State, s.workflow.Plan = WorkflowCancelled, nil
	return s.workflow, nil
}
func (*workflowSource) Close(context.Context) error { return nil }

func workflowPlan(artifact string, createdAt time.Time) InstallationPlan {
	return InstallationPlan{
		Version: 1, ID: "source-plan", SourceID: "workflow", Operation: "install", CreatedAt: createdAt,
		Approval: Approval{State: ApprovalReady},
		Items:    []PlanItem{{Package: Reference{SourceID: "workflow", ID: "skill", Version: "1"}, Kind: KindSkill, Artifact: Artifact{ID: artifact, SHA256: strings.Repeat("a", 64), Size: int64(len(artifact)), MediaType: "application/zip"}}},
	}
}

func TestWorkflowPlansRequireCurrentSourceValidity(t *testing.T) {
	ctx := context.Background()
	firstPlan := workflowPlan("first", time.Unix(1, 0).UTC())
	source := &workflowSource{workflow: Workflow{ID: "workflow-1", State: WorkflowReady, Plan: &firstPlan, UpdatedAt: time.Now().UTC()}}
	registry := NewRegistry()
	_ = registry.Register(source)
	installer := &countingSkillInstaller{}
	executor, _ := NewExecutor(registry, installer, nil, ArtifactBounds{MaxBytes: 1024, MaxItems: 2})
	state := &memoryState{values: map[string][]byte{}}
	service, _ := NewService(ctx, registry, executor, state, "workflows")
	if _, err := service.RequestWorkflow(ctx, "workflow", WorkflowRequest{Package: Reference{SourceID: "workflow", ID: "skill", Version: "1"}, Operation: "install"}); err != nil {
		t.Fatal(err)
	}
	firstReference := service.snapshot.Workflows["workflow\x00workflow-1"]
	if _, err := service.ExecuteWorkflow(ctx, "workflow", "workflow-1"); err != nil || string(installer.artifact) != "first" {
		t.Fatalf("ready workflow artifact=%q err=%v", installer.artifact, err)
	}
	secondPlan := workflowPlan("second", time.Unix(2, 0).UTC())
	source.workflow.Plan = &secondPlan
	if _, err := service.ExecuteWorkflow(ctx, "workflow", "workflow-1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed workflow plan executed: %v", err)
	}
	if _, err := service.ExecutePlan(ctx, "workflow", firstReference); !errors.Is(err, ErrConflict) {
		t.Fatalf("generic execution bypassed changed workflow: %v", err)
	}
	if _, err := service.WorkflowStatus(ctx, "workflow", "workflow-1"); err != nil {
		t.Fatal(err)
	}
	secondReference := service.snapshot.Workflows["workflow\x00workflow-1"]
	if firstReference == secondReference {
		t.Fatal("changed workflow did not require a new retained snapshot")
	}
	if _, err := service.ExecuteWorkflow(ctx, "workflow", "workflow-1"); err != nil || string(installer.artifact) != "second" {
		t.Fatalf("re-inspected workflow artifact=%q err=%v", installer.artifact, err)
	}
	if _, err := service.CancelWorkflow(ctx, "workflow", "workflow-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExecutePlan(ctx, "workflow", secondReference); !errors.Is(err, ErrNotReady) {
		t.Fatalf("cancelled workflow plan remained executable: %v", err)
	}
	restarted, _ := NewService(ctx, registry, executor, state, "workflows")
	if _, err := restarted.ExecuteWorkflow(ctx, "workflow", "workflow-1"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("workflow invalidation lost after restart: %v", err)
	}
}

func TestSourceSideWorkflowCancellationIsRespected(t *testing.T) {
	ctx := context.Background()
	plan := workflowPlan("first", time.Unix(1, 0).UTC())
	source := &workflowSource{workflow: Workflow{ID: "workflow-1", State: WorkflowReady, Plan: &plan}}
	registry := NewRegistry()
	_ = registry.Register(source)
	executor, _ := NewExecutor(registry, &countingSkillInstaller{}, nil, ArtifactBounds{MaxBytes: 1024, MaxItems: 2})
	state := &memoryState{values: map[string][]byte{}}
	service, _ := NewService(ctx, registry, executor, state, "source-cancel")
	_, _ = service.RequestWorkflow(ctx, "workflow", WorkflowRequest{Package: Reference{SourceID: "workflow", ID: "skill", Version: "1"}, Operation: "install"})
	reference := service.snapshot.Workflows["workflow\x00workflow-1"]
	source.workflow.State, source.workflow.Plan = WorkflowCancelled, nil
	if _, err := service.ExecutePlan(ctx, "workflow", reference); !errors.Is(err, ErrNotReady) {
		t.Fatalf("source cancellation bypassed: %v", err)
	}
	if service.snapshot.Workflows["workflow\x00workflow-1"] != "" {
		t.Fatal("source cancellation was not durably invalidated")
	}
}

func TestWorkflowInvalidationPersistenceFailureRemainsSafeAndRetryable(t *testing.T) {
	ctx := context.Background()
	plan := workflowPlan("first", time.Unix(1, 0).UTC())
	source := &workflowSource{workflow: Workflow{ID: "workflow-1", State: WorkflowReady, Plan: &plan}}
	registry := NewRegistry()
	_ = registry.Register(source)
	executor, _ := NewExecutor(registry, &countingSkillInstaller{}, nil, ArtifactBounds{MaxBytes: 1024, MaxItems: 2})
	state := &memoryState{values: map[string][]byte{}}
	service, _ := NewService(ctx, registry, executor, state, "failed-invalidation")
	_, _ = service.RequestWorkflow(ctx, "workflow", WorkflowRequest{Package: Reference{SourceID: "workflow", ID: "skill", Version: "1"}, Operation: "install"})
	reference := service.snapshot.Workflows["workflow\x00workflow-1"]
	state.mu.Lock()
	state.fail = 1
	state.mu.Unlock()
	if _, err := service.CancelWorkflow(ctx, "workflow", "workflow-1"); err == nil {
		t.Fatal("invalidation persistence failure was hidden")
	}
	if service.snapshot.Workflows["workflow\x00workflow-1"] != reference {
		t.Fatal("failed persistence modified committed workflow binding")
	}
	if _, err := service.ExecutePlan(ctx, "workflow", reference); !errors.Is(err, ErrNotReady) {
		t.Fatalf("failed invalidation enabled execution: %v", err)
	}
	if service.snapshot.Workflows["workflow\x00workflow-1"] != "" {
		t.Fatal("workflow invalidation was not retried")
	}
	restarted, _ := NewService(ctx, registry, executor, state, "failed-invalidation")
	if _, err := restarted.ExecuteWorkflow(ctx, "workflow", "workflow-1"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("retried invalidation lost after restart: %v", err)
	}
}

type failingProposalSource struct{ *proposalSource }

func (*failingProposalSource) ID() string { return "a-failing" }
func (*failingProposalSource) Proposals(context.Context, ProposalRequest) (ProposalResult, error) {
	return ProposalResult{}, errors.New("source unavailable")
}

func TestPollingFailureIsolatedFromHealthySourceAndNotification(t *testing.T) {
	ctx := context.Background()
	plan := InstallationPlan{Version: 1, ID: "healthy-plan", SourceID: "proposal-source", Operation: "install", CreatedAt: time.Now().UTC(), Approval: Approval{State: ApprovalReady}, ProposalID: "healthy", Items: []PlanItem{{Package: Reference{SourceID: "proposal-source", ID: "skill", Version: "1"}, Kind: KindSkill, Artifact: Artifact{ID: "artifact", SHA256: strings.Repeat("a", 64), Size: 0, MediaType: "application/zip"}}}}
	healthy := &proposalSource{proposal: Proposal{ID: "healthy", Plan: plan, CreatedAt: time.Now().UTC()}}
	registry := NewRegistry()
	_ = registry.Register(&failingProposalSource{proposalSource: &proposalSource{}})
	_ = registry.Register(healthy)
	executor, _ := NewExecutor(registry, &countingSkillInstaller{}, nil, ArtifactBounds{MaxBytes: 1024, MaxItems: 2})
	state := &memoryState{values: map[string][]byte{}}
	service, _ := NewService(ctx, registry, executor, state, "isolated")
	if err := service.Poll(ctx); err == nil {
		t.Fatal("failing source was not reported")
	}
	if proposals := service.Proposals(); len(proposals) != 1 || proposals[0].Proposal.ID != "healthy" {
		t.Fatalf("healthy source was blocked: %+v", proposals)
	}
	notifier := &proposalNotifier{}
	service.SetProposalNotifier(notifier)
	if err := service.NotifyPending(ctx); err != nil || notifier.calls != 1 {
		t.Fatalf("persisted proposal not delivered: calls=%d err=%v", notifier.calls, err)
	}
}

func TestNotificationMarkerPersistenceFailureRetries(t *testing.T) {
	ctx := context.Background()
	plan := InstallationPlan{Version: 1, ID: "retry-plan", SourceID: "proposal-source", Operation: "install", CreatedAt: time.Now().UTC(), Approval: Approval{State: ApprovalReady}, ProposalID: "retry", Items: []PlanItem{{Package: Reference{SourceID: "proposal-source", ID: "skill", Version: "1"}, Kind: KindSkill, Artifact: Artifact{ID: "artifact", SHA256: strings.Repeat("a", 64), Size: 0, MediaType: "application/zip"}}}}
	source := &proposalSource{proposal: Proposal{ID: "retry", Plan: plan, CreatedAt: time.Now().UTC()}}
	registry := NewRegistry()
	_ = registry.Register(source)
	executor, _ := NewExecutor(registry, &countingSkillInstaller{}, nil, ArtifactBounds{MaxBytes: 1024, MaxItems: 2})
	state := &memoryState{values: map[string][]byte{}}
	service, _ := NewService(ctx, registry, executor, state, "retry")
	if err := service.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	notifier := &proposalNotifier{}
	service.SetProposalNotifier(notifier)
	state.mu.Lock()
	state.fail = 1
	state.mu.Unlock()
	if err := service.NotifyPending(ctx); err == nil {
		t.Fatal("notification marker persistence failure hidden")
	}
	if proposals := service.Proposals(); proposals[0].Notified {
		t.Fatal("failed marker suppressed retry")
	}
	if err := service.NotifyPending(ctx); err != nil || notifier.calls != 2 {
		t.Fatalf("retry calls=%d err=%v", notifier.calls, err)
	}
	restarted, _ := NewService(ctx, registry, executor, state, "retry")
	restarted.SetProposalNotifier(notifier)
	if err := restarted.NotifyPending(ctx); err != nil || notifier.calls != 2 {
		t.Fatalf("restart replayed durable marker: calls=%d err=%v", notifier.calls, err)
	}
}

func TestNotificationFailureDoesNotBlockUnrelatedProposal(t *testing.T) {
	ctx := context.Background()
	makeProposal := func(id string) Proposal {
		return Proposal{
			ID: id,
			Plan: InstallationPlan{
				Version: 1, ID: "plan-" + id, SourceID: "proposal-source", Operation: "install",
				CreatedAt: time.Now().UTC(), Approval: Approval{State: ApprovalReady}, ProposalID: id,
				Items: []PlanItem{{Package: Reference{SourceID: "proposal-source", ID: "skill-" + id, Version: "1"}, Kind: KindSkill, Artifact: Artifact{ID: "artifact-" + id, SHA256: strings.Repeat("a", 64), MediaType: "application/zip"}}},
			},
			CreatedAt: time.Now().UTC(),
		}
	}
	source := &unorderedProposalSource{
		proposalSource: &proposalSource{acknowledged: map[string]bool{}},
		proposals:      []Proposal{makeProposal("a-fails"), makeProposal("b-succeeds")},
	}
	registry := NewRegistry()
	_ = registry.Register(source)
	executor, _ := NewExecutor(registry, &countingSkillInstaller{}, nil, ArtifactBounds{MaxBytes: 1024, MaxItems: 3})
	state := &memoryState{values: map[string][]byte{}}
	service, _ := NewService(ctx, registry, executor, state, "independent-notifications")
	if err := service.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	notifier := &proposalNotifier{failures: 1}
	service.SetProposalNotifier(notifier)
	if err := service.NotifyPending(ctx); err == nil {
		t.Fatal("notification failure was not reported")
	}
	if notifier.calls != 2 {
		t.Fatalf("failed notification blocked unrelated proposal: calls=%d", notifier.calls)
	}
	notified := 0
	for _, proposal := range service.Proposals() {
		if proposal.Notified {
			notified++
		}
	}
	if notified != 1 {
		t.Fatalf("notified proposals=%d, want 1", notified)
	}
}
