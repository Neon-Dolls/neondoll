package packagesource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
	return s.retainPlan(ctx, sourceID, plan, "")
}

func (s *Service) ExecutePlan(ctx context.Context, sourceID, planReference string) (ExecutionReport, error) {
	plan, err := s.retainedPlan(sourceID, planReference)
	if err != nil {
		return ExecutionReport{}, err
	}
	if plan.Workflow != "" {
		if err = s.validateWorkflow(ctx, sourceID, plan.Workflow, plan); err != nil {
			return ExecutionReport{}, err
		}
	}
	return s.executor.Execute(ctx, plan.Plan)
}

func (s *Service) retainPlan(ctx context.Context, sourceID string, plan InstallationPlan, workflowID string) (RetainedPlan, error) {
	if plan.SourceID != sourceID || plan.Validate() != nil {
		return RetainedPlan{}, ErrInvalid
	}
	encodedPlan, err := json.Marshal(plan)
	if err != nil {
		return RetainedPlan{}, ErrInvalid
	}
	var snapshot InstallationPlan
	if json.Unmarshal(encodedPlan, &snapshot) != nil {
		return RetainedPlan{}, ErrInvalid
	}
	identity := append(append(append([]byte(sourceID), 0), []byte(workflowID)...), 0)
	digest := sha256.Sum256(append(identity, encodedPlan...))
	retained := RetainedPlan{Reference: fmt.Sprintf("retained-v1-%x", digest[:]), Plan: snapshot, Workflow: workflowID}
	key := sourceID + "\x00" + retained.Reference
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.snapshot.Plans[key]; ok {
		encoded, _ := json.Marshal(retained)
		current, _ := json.Marshal(existing)
		if !bytes.Equal(current, encoded) {
			return RetainedPlan{}, ErrConflict
		}
		return cloneRetainedPlan(existing)
	}
	staged, err := cloneSnapshot(s.snapshot)
	if err != nil {
		return RetainedPlan{}, err
	}
	staged.Plans[key] = retained
	if err = s.persistSnapshot(ctx, staged); err != nil {
		return RetainedPlan{}, err
	}
	s.snapshot = staged
	return cloneRetainedPlan(retained)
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
	return cloneRetainedPlan(retained)
}

func cloneRetainedPlan(retained RetainedPlan) (RetainedPlan, error) {
	data, err := json.Marshal(retained)
	if err != nil {
		return RetainedPlan{}, err
	}
	var cloned RetainedPlan
	if err = json.Unmarshal(data, &cloned); err != nil {
		return RetainedPlan{}, err
	}
	return cloned, nil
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
			var staged serviceSnapshot
			staged, err = cloneSnapshot(s.snapshot)
			if err == nil {
				current := staged.Proposals[key]
				current.Notified = true
				staged.Proposals[key] = current
				err = s.persistSnapshot(ctx, staged)
				if err == nil {
					s.snapshot = staged
				}
			}
		}
		s.mu.Unlock()
		if err != nil {
			failures = append(failures, err)
		}
	}
}
