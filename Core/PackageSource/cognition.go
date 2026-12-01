package packagesource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
)

func (s *Service) SetProposalNotifier(notifier ProposalNotifier) {
	s.mu.Lock()
	s.notifier = notifier
	s.mu.Unlock()
}

func (s *Service) SetErrorReporter(reporter func(error)) {
	s.mu.Lock()
	s.reportError = reporter
	s.mu.Unlock()
}

func (s *Service) report(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	reporter := s.reportError
	s.mu.Unlock()
	if reporter != nil {
		reporter(err)
	}
}

func (s *Service) SourceIDs() []string { return s.registry.IDs() }

func (s *Service) Search(ctx context.Context, sourceID string, request SearchRequest) (SearchResult, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok {
		return SearchResult{}, ErrNotFound
	}
	return source.Search(ctx, request)
}

func (s *Service) Plan(ctx context.Context, sourceID string, request PlanRequest) (RetainedPlan, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok || request.Package.SourceID != sourceID {
		return RetainedPlan{}, ErrNotFound
	}
	plan, err := source.Plan(ctx, request)
	if err != nil {
		return RetainedPlan{}, err
	}
	return s.retainPlan(ctx, sourceID, plan)
}

func (s *Service) RequestWorkflow(ctx context.Context, sourceID string, request WorkflowRequest) (Workflow, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok || request.Package.SourceID != sourceID {
		return Workflow{}, ErrNotFound
	}
	workflow, err := source.RequestWorkflow(ctx, request)
	if err != nil {
		return Workflow{}, err
	}
	return workflow, s.retainWorkflowPlan(ctx, sourceID, workflow)
}

func (s *Service) WorkflowStatus(ctx context.Context, sourceID, workflowID string) (Workflow, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok {
		return Workflow{}, ErrNotFound
	}
	workflow, err := source.WorkflowStatus(ctx, workflowID)
	if err != nil {
		return Workflow{}, err
	}
	return workflow, s.retainWorkflowPlan(ctx, sourceID, workflow)
}

func (s *Service) CancelWorkflow(ctx context.Context, sourceID, workflowID string) (Workflow, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok {
		return Workflow{}, ErrNotFound
	}
	workflow, err := source.CancelWorkflow(ctx, workflowID)
	if err != nil {
		return Workflow{}, err
	}
	s.mu.Lock()
	delete(s.snapshot.Workflows, sourceID+"\x00"+workflowID)
	err = s.persist(ctx)
	s.mu.Unlock()
	return workflow, err
}

func (s *Service) ExecutePlan(ctx context.Context, sourceID, planReference string) (ExecutionReport, error) {
	plan, err := s.retainedPlan(sourceID, planReference)
	if err != nil {
		return ExecutionReport{}, err
	}
	return s.executor.Execute(ctx, plan.Plan)
}

func (s *Service) ExecuteWorkflow(ctx context.Context, sourceID, workflowID string) (ExecutionReport, error) {
	s.mu.Lock()
	reference := s.snapshot.Workflows[sourceID+"\x00"+workflowID]
	s.mu.Unlock()
	if reference == "" {
		return ExecutionReport{}, ErrNotReady
	}
	return s.ExecutePlan(ctx, sourceID, reference)
}

func (s *Service) retainPlan(ctx context.Context, sourceID string, plan InstallationPlan) (RetainedPlan, error) {
	if plan.SourceID != sourceID || plan.Validate() != nil {
		return RetainedPlan{}, ErrInvalid
	}
	retained := RetainedPlan{Reference: plan.ID, Plan: plan}
	key := sourceID + "\x00" + retained.Reference
	encoded, _ := json.Marshal(retained)
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.snapshot.Plans[key]; ok {
		current, _ := json.Marshal(existing)
		if !bytes.Equal(current, encoded) {
			return RetainedPlan{}, ErrConflict
		}
		return existing, nil
	}
	s.snapshot.Plans[key] = retained
	if err := s.persist(ctx); err != nil {
		delete(s.snapshot.Plans, key)
		return RetainedPlan{}, err
	}
	return retained, nil
}

func (s *Service) retainedPlan(sourceID, reference string) (RetainedPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	retained, ok := s.snapshot.Plans[sourceID+"\x00"+reference]
	if !ok {
		return RetainedPlan{}, ErrNotFound
	}
	if retained.Reference != reference || retained.Plan.SourceID != sourceID || retained.Plan.Validate() != nil {
		return RetainedPlan{}, ErrInvalid
	}
	if _, available := s.registry.Source(sourceID); !available {
		return RetainedPlan{}, ErrNotFound
	}
	return retained, nil
}

func (s *Service) retainWorkflowPlan(ctx context.Context, sourceID string, workflow Workflow) error {
	if workflow.State != WorkflowReady || workflow.Plan == nil {
		return nil
	}
	retained, err := s.retainPlan(ctx, sourceID, *workflow.Plan)
	if err != nil {
		return err
	}
	key := sourceID + "\x00" + workflow.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.snapshot.Workflows[key]; existing != "" {
		if existing != retained.Reference {
			return ErrConflict
		}
		return nil
	}
	s.snapshot.Workflows[key] = retained.Reference
	if err = s.persist(ctx); err != nil {
		delete(s.snapshot.Workflows, key)
		return err
	}
	return nil
}

// NotifyPending hands each durable pending proposal to cognition at least
// once. A crash after notification but before the durable marker may repeat
// the signal; the stable source/proposal identity makes that retry explicit.
func (s *Service) NotifyPending(ctx context.Context) error {
	attempted := map[string]bool{}
	var failures []error
	for {
		s.mu.Lock()
		var key string
		var stored StoredProposal
		keys := make([]string, 0, len(s.snapshot.Proposals))
		for candidate := range s.snapshot.Proposals {
			keys = append(keys, candidate)
		}
		sort.Strings(keys)
		for _, candidate := range keys {
			proposal := s.snapshot.Proposals[candidate]
			if proposal.State == ProposalPending && !proposal.Notified && !s.notifying[candidate] && !attempted[candidate] {
				key, stored = candidate, proposal
				break
			}
		}
		if key == "" || s.notifier == nil {
			s.mu.Unlock()
			return errors.Join(failures...)
		}
		attempted[key] = true
		notifier := s.notifier
		s.notifying[key] = true
		s.mu.Unlock()

		err := notifier.NotifyPackageProposal(ctx, stored.Proposal.Plan.SourceID, stored)
		s.mu.Lock()
		delete(s.notifying, key)
		if err == nil {
			current := s.snapshot.Proposals[key]
			previous := current.Notified
			current.Notified = true
			s.snapshot.Proposals[key] = current
			err = s.persist(ctx)
			if err != nil {
				current.Notified = previous
				s.snapshot.Proposals[key] = current
			}
		}
		s.mu.Unlock()
		if err != nil {
			failures = append(failures, err)
		}
	}
}
