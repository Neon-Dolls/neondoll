package pulse

// RecordReflectiveEvidence durably retains one bounded operational fact and
// adds its deterministic pressure contribution. Duplicate IDs are idempotent.
func (r *Runner) RecordReflectiveEvidence(evidence ReflectiveEvidence) error {
	if evidence.ID == "" || evidence.Kind == "" || evidence.OccurredAt.IsZero() || len(evidence.Summary) == 0 || len(evidence.Summary) > MaxReflectiveEvidenceSummary || evidence.Weight <= 0 || evidence.Weight > 1 {
		return ErrInvalidReflectiveEvidence
	}
	r.mu.Lock()
	for _, existing := range r.reflectiveEvidence {
		if existing.ID == evidence.ID {
			r.mu.Unlock()
			return nil
		}
	}
	if len(r.reflectiveEvidence) >= MaxReflectiveEvidence {
		r.mu.Unlock()
		return ErrReflectiveEvidenceFull
	}
	evidence.OccurredAt = evidence.OccurredAt.UTC()
	previousPressure := r.reflectivePressure
	r.reflectiveEvidence = append(r.reflectiveEvidence, evidence)
	r.reflectivePressure = 1 - (1-r.reflectivePressure)*(1-evidence.Weight)
	if r.CheckpointWriter != nil {
		if err := r.CheckpointWriter(r.toCheckpointLocked()); err != nil {
			r.reflectiveEvidence = r.reflectiveEvidence[:len(r.reflectiveEvidence)-1]
			r.reflectivePressure = previousPressure
			r.mu.Unlock()
			return err
		}
	}
	r.mu.Unlock()
	return nil
}

// SettleReflectiveEvidence removes only evidence that completed L3 actually
// processed. Persistence failure restores the prior committed snapshot.
func (r *Runner) SettleReflectiveEvidence(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	settled := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		settled[id] = struct{}{}
	}
	r.mu.Lock()
	previous := append([]ReflectiveEvidence(nil), r.reflectiveEvidence...)
	previousPressure := r.reflectivePressure
	remaining := r.reflectiveEvidence[:0]
	for _, evidence := range r.reflectiveEvidence {
		if _, ok := settled[evidence.ID]; !ok {
			remaining = append(remaining, evidence)
		}
	}
	r.reflectiveEvidence, r.reflectivePressure = remaining, pressureForEvidence(remaining)
	if r.CheckpointWriter != nil {
		if err := r.CheckpointWriter(r.toCheckpointLocked()); err != nil {
			r.reflectiveEvidence, r.reflectivePressure = previous, previousPressure
			r.mu.Unlock()
			return err
		}
	}
	r.mu.Unlock()
	return nil
}

func pressureForEvidence(evidence []ReflectiveEvidence) float64 {
	pressure := 0.0
	for _, item := range evidence {
		pressure = 1 - (1-pressure)*(1-clampSignal(item.Weight))
	}
	return pressure
}

func validReflectiveEvidence(input []ReflectiveEvidence) []ReflectiveEvidence {
	result := make([]ReflectiveEvidence, 0, min(len(input), MaxReflectiveEvidence))
	seen := make(map[string]struct{})
	for _, item := range input {
		if len(result) == MaxReflectiveEvidence || item.ID == "" || item.Kind == "" || item.OccurredAt.IsZero() || item.Summary == "" || len(item.Summary) > MaxReflectiveEvidenceSummary || item.Weight <= 0 || item.Weight > 1 {
			continue
		}
		if _, ok := seen[item.ID]; ok {
			continue
		}
		seen[item.ID] = struct{}{}
		result = append(result, item)
	}
	return result
}
