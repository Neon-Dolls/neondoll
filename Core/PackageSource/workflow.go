package packagesource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
)

func (s *Service) RequestWorkflow(ctx context.Context, sourceID string, request WorkflowRequest) (Workflow, error) {
	source, ok := s.registry.Source(sourceID)
	if !ok || request.Package.SourceID != sourceID {
		return Workflow{}, ErrNotFound
	}
	workflow, err := source.RequestWorkflow(ctx, request)
	if err != nil {
		return Workflow{}, err
	}
	return workflow, s.inspectWorkflow(ctx, sourceID, workflow)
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
	return workflow, s.inspectWorkflow(ctx, sourceID, workflow)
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
	err = s.invalidateWorkflow(ctx, sourceID, workflowID)
	return workflow, err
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

func (s *Service) inspectWorkflow(ctx context.Context, sourceID string, workflow Workflow) error {
	if workflow.State != WorkflowReady || workflow.Plan == nil {
		return s.invalidateWorkflow(ctx, sourceID, workflow.ID)
	}
	retained, err := s.retainPlan(ctx, sourceID, *workflow.Plan, workflow.ID)
	if err != nil {
		return err
	}
	key := sourceID + "\x00" + workflow.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot.Workflows[key] == retained.Reference {
		return nil
	}
	staged, err := cloneSnapshot(s.snapshot)
	if err != nil {
		return err
	}
	staged.Workflows[key] = retained.Reference
	if err = s.persistSnapshot(ctx, staged); err != nil {
		return err
	}
	s.snapshot = staged
	return nil
}

func (s *Service) invalidateWorkflow(ctx context.Context, sourceID, workflowID string) error {
	key := sourceID + "\x00" + workflowID
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.snapshot.Workflows[key]; !exists {
		return nil
	}
	staged, err := cloneSnapshot(s.snapshot)
	if err != nil {
		return err
	}
	delete(staged.Workflows, key)
	if err = s.persistSnapshot(ctx, staged); err != nil {
		return err
	}
	s.snapshot = staged
	return nil
}

func (s *Service) validateWorkflow(ctx context.Context, sourceID, workflowID string, retained RetainedPlan) error {
	s.mu.Lock()
	activeReference := s.snapshot.Workflows[sourceID+"\x00"+workflowID]
	s.mu.Unlock()
	if activeReference != retained.Reference {
		return ErrNotReady
	}
	source, ok := s.registry.Source(sourceID)
	if !ok {
		return ErrNotFound
	}
	workflow, err := source.WorkflowStatus(ctx, workflowID)
	if err != nil {
		return err
	}
	if workflow.State != WorkflowReady || workflow.Plan == nil {
		if invalidateErr := s.invalidateWorkflow(ctx, sourceID, workflowID); invalidateErr != nil {
			return errors.Join(ErrNotReady, invalidateErr)
		}
		return ErrNotReady
	}
	current, err := json.Marshal(workflow.Plan)
	if err != nil {
		return ErrInvalid
	}
	accepted, err := json.Marshal(retained.Plan)
	if err != nil {
		return ErrInvalid
	}
	if !bytes.Equal(current, accepted) {
		return ErrConflict
	}
	return nil
}
