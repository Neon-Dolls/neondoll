package packagesource

import (
	"context"
	"encoding/json"
)

func (s *Service) persist(ctx context.Context) error {
	return s.persistSnapshot(ctx, s.snapshot)
}

func (s *Service) persistSnapshot(ctx context.Context, snapshot serviceSnapshot) error {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return s.state.Put(ctx, s.stateInstance, serviceStateKey, data)
}

func cloneSnapshot(snapshot serviceSnapshot) (serviceSnapshot, error) {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return serviceSnapshot{}, err
	}
	var cloned serviceSnapshot
	if err = json.Unmarshal(data, &cloned); err != nil {
		return serviceSnapshot{}, err
	}
	initializeSnapshotMaps(&cloned)
	return cloned, nil
}

func initializeSnapshotMaps(snapshot *serviceSnapshot) {
	if snapshot.Cursors == nil {
		snapshot.Cursors = map[string]string{}
	}
	if snapshot.Proposals == nil {
		snapshot.Proposals = map[string]StoredProposal{}
	}
	if snapshot.Plans == nil {
		snapshot.Plans = map[string]RetainedPlan{}
	}
	if snapshot.Workflows == nil {
		snapshot.Workflows = map[string]string{}
	}
}
