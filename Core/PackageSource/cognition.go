package packagesource

import "context"

func (s *Service) SetProposalNotifier(notifier ProposalNotifier) {
	s.mu.Lock()
	s.notifier = notifier
	s.mu.Unlock()
}

func (s *Service) SourceIDs() []string { return s.registry.IDs() }

func (s *Service) Search(ctx context.Context, sourceID string, request SearchRequest) (SearchResult, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok {
		return SearchResult{}, ErrNotFound
	}
	return source.Search(ctx, request)
}

func (s *Service) Plan(ctx context.Context, sourceID string, request PlanRequest) (InstallationPlan, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok || request.Package.SourceID != sourceID {
		return InstallationPlan{}, ErrNotFound
	}
	return source.Plan(ctx, request)
}

func (s *Service) RequestWorkflow(ctx context.Context, sourceID string, request WorkflowRequest) (Workflow, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok || request.Package.SourceID != sourceID {
		return Workflow{}, ErrNotFound
	}
	return source.RequestWorkflow(ctx, request)
}

func (s *Service) WorkflowStatus(ctx context.Context, sourceID, workflowID string) (Workflow, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok {
		return Workflow{}, ErrNotFound
	}
	return source.WorkflowStatus(ctx, workflowID)
}

func (s *Service) CancelWorkflow(ctx context.Context, sourceID, workflowID string) (Workflow, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok {
		return Workflow{}, ErrNotFound
	}
	return source.CancelWorkflow(ctx, workflowID)
}

func (s *Service) ExecutePlan(ctx context.Context, sourceID string, request PlanRequest) (ExecutionReport, error) {
	plan, err := s.Plan(ctx, sourceID, request)
	if err != nil {
		return ExecutionReport{}, err
	}
	return s.executor.Execute(ctx, plan)
}

func (s *Service) ExecuteWorkflow(ctx context.Context, sourceID, workflowID string) (ExecutionReport, error) {
	workflow, err := s.WorkflowStatus(ctx, sourceID, workflowID)
	if err != nil {
		return ExecutionReport{}, err
	}
	if workflow.State != WorkflowReady || workflow.Plan == nil {
		return ExecutionReport{}, ErrNotReady
	}
	return s.executor.Execute(ctx, *workflow.Plan)
}

// NotifyPending hands each durable pending proposal to cognition at least
// once. A crash after notification but before the durable marker may repeat
// the signal; the stable source/proposal identity makes that retry explicit.
func (s *Service) NotifyPending(ctx context.Context) error {
	for {
		s.mu.Lock()
		var key string
		var stored StoredProposal
		for candidate, proposal := range s.snapshot.Proposals {
			if proposal.State == ProposalPending && !proposal.Notified && !s.notifying[candidate] && (key == "" || candidate < key) {
				key, stored = candidate, proposal
			}
		}
		if key == "" || s.notifier == nil {
			s.mu.Unlock()
			return nil
		}
		notifier := s.notifier
		s.notifying[key] = true
		s.mu.Unlock()

		err := notifier.NotifyPackageProposal(ctx, stored.Proposal.Plan.SourceID, stored)
		s.mu.Lock()
		delete(s.notifying, key)
		if err == nil {
			current := s.snapshot.Proposals[key]
			current.Notified = true
			s.snapshot.Proposals[key] = current
			err = s.persist(ctx)
		}
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
}
