package pulse

import (
	"fmt"
	"math"
)

const reflectiveOverflowID = "pulse:reflective-overflow"

// RecordReflectiveEvidence durably retains one bounded operational fact.
// Duplicate IDs are idempotent. Repetitive outcomes are coalesced, and a
// saturated buffer retains a bounded overflow summary while admitting more
// significant evidence.
func (r *Runner) RecordReflectiveEvidence(evidence ReflectiveEvidence) error {
	if err := validateReflectiveEvidence(evidence); err != nil {
		return err
	}
	evidence = normalizeReflectiveEvidence(evidence)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.reflectiveEvidence {
		if existing.ID == evidence.ID {
			if existing.Kind == evidence.Kind && existing.Summary == evidence.Summary && existing.Weight == evidence.Weight {
				return nil
			}
			return ErrInvalidReflectiveEvidence
		}
	}
	previous := append([]ReflectiveEvidence(nil), r.reflectiveEvidence...)
	previousPressure := r.reflectivePressure
	if index := coalescibleEvidence(r.reflectiveEvidence, evidence); index >= 0 {
		r.reflectiveEvidence[index] = mergeEvidence(r.reflectiveEvidence[index], evidence)
	} else if len(r.reflectiveEvidence) < MaxReflectiveEvidence {
		r.reflectiveEvidence = append(r.reflectiveEvidence, evidence)
	} else {
		r.retainAtCapacity(evidence)
	}
	r.reflectivePressure = pressureForEvidence(r.reflectiveEvidence)
	if r.CheckpointWriter != nil {
		if err := r.CheckpointWriter(r.toCheckpointLocked()); err != nil {
			r.reflectiveEvidence, r.reflectivePressure = previous, previousPressure
			return err
		}
	}
	return nil
}

// UpdateReflectiveEvidence atomically replaces an exact evidence revision.
func (r *Runner) UpdateReflectiveEvidence(expectedRevision uint64, evidence ReflectiveEvidence) error {
	if err := validateReflectiveEvidence(evidence); err != nil || expectedRevision == 0 {
		return ErrInvalidReflectiveEvidence
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	index := evidenceIndex(r.reflectiveEvidence, evidence.ID)
	if index < 0 {
		return ErrReflectiveEvidenceMissing
	}
	if r.reflectiveEvidence[index].Revision != expectedRevision {
		return ErrReflectiveEvidenceStale
	}
	previous := r.reflectiveEvidence[index]
	previousPressure := r.reflectivePressure
	evidence.Revision = expectedRevision + 1
	if evidence.Count == 0 {
		evidence.Count = previous.Count
	}
	evidence.OccurredAt = evidence.OccurredAt.UTC()
	r.reflectiveEvidence[index] = evidence
	r.reflectivePressure = pressureForEvidence(r.reflectiveEvidence)
	if r.CheckpointWriter != nil {
		if err := r.CheckpointWriter(r.toCheckpointLocked()); err != nil {
			r.reflectiveEvidence[index], r.reflectivePressure = previous, previousPressure
			return err
		}
	}
	return nil
}

// ReflectiveEvidence returns an immutable committed snapshot.
func (r *Runner) ReflectiveEvidence() []ReflectiveEvidence {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ReflectiveEvidence(nil), r.reflectiveEvidence...)
}

// SettleReflectiveEvidence removes only exact revisions explicitly processed
// or dismissed by Reflection. Newer or displaced evidence remains untouched.
func (r *Runner) SettleReflectiveEvidence(settlements []EvidenceSettlement) error {
	if len(settlements) == 0 {
		return nil
	}
	wanted := make(map[string]uint64, len(settlements))
	for _, settlement := range settlements {
		if settlement.ID == "" || settlement.Revision == 0 || (settlement.Disposition != EvidenceProcessed && settlement.Disposition != EvidenceDismissed) {
			return ErrInvalidReflectiveEvidence
		}
		if _, duplicate := wanted[settlement.ID]; duplicate {
			return ErrInvalidReflectiveEvidence
		}
		wanted[settlement.ID] = settlement.Revision
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := append([]ReflectiveEvidence(nil), r.reflectiveEvidence...)
	previousPressure := r.reflectivePressure
	remaining := r.reflectiveEvidence[:0]
	changed := false
	for _, evidence := range r.reflectiveEvidence {
		if revision, ok := wanted[evidence.ID]; !ok || revision != evidence.Revision {
			remaining = append(remaining, evidence)
		} else {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	r.reflectiveEvidence, r.reflectivePressure = remaining, pressureForEvidence(remaining)
	if r.CheckpointWriter != nil {
		if err := r.CheckpointWriter(r.toCheckpointLocked()); err != nil {
			r.reflectiveEvidence, r.reflectivePressure = previous, previousPressure
			return err
		}
	}
	return nil
}

// ValidateEvidenceSettlements constrains a decision to the exact evidence
// snapshot presented to cognition.
func ValidateEvidenceSettlements(presented []ReflectiveEvidence, settlements []EvidenceSettlement) error {
	available := make(map[string]uint64, len(presented))
	for _, evidence := range presented {
		available[evidence.ID] = evidence.Revision
	}
	seen := make(map[string]struct{}, len(settlements))
	for _, settlement := range settlements {
		if settlement.ID == "" || settlement.Revision == 0 || (settlement.Disposition != EvidenceProcessed && settlement.Disposition != EvidenceDismissed) {
			return ErrInvalidReflectiveEvidence
		}
		if revision, ok := available[settlement.ID]; !ok || revision != settlement.Revision {
			return fmt.Errorf("%w: settlement %s revision %d was not presented", ErrInvalidReflectiveEvidence, settlement.ID, settlement.Revision)
		}
		if _, duplicate := seen[settlement.ID]; duplicate {
			return fmt.Errorf("%w: duplicate settlement %s", ErrInvalidReflectiveEvidence, settlement.ID)
		}
		seen[settlement.ID] = struct{}{}
	}
	return nil
}

func (r *Runner) retainAtCapacity(incoming ReflectiveEvidence) {
	overflow := evidenceIndex(r.reflectiveEvidence, reflectiveOverflowID)
	weakest := weakestEvidence(r.reflectiveEvidence, true)
	if overflow >= 0 {
		if weakest >= 0 && incoming.Weight > r.reflectiveEvidence[weakest].Weight {
			displaced := r.reflectiveEvidence[weakest]
			r.reflectiveEvidence[weakest] = incoming
			r.reflectiveEvidence[overflow] = mergeOverflow(r.reflectiveEvidence[overflow], displaced)
			return
		}
		r.reflectiveEvidence[overflow] = mergeOverflow(r.reflectiveEvidence[overflow], incoming)
		return
	}
	if incoming.Weight <= r.reflectiveEvidence[weakest].Weight {
		r.reflectiveEvidence[weakest] = newOverflow(r.reflectiveEvidence[weakest], incoming)
		return
	}
	second := weakestEvidenceExcept(r.reflectiveEvidence, weakest)
	displaced := r.reflectiveEvidence[weakest]
	r.reflectiveEvidence[weakest] = incoming
	r.reflectiveEvidence[second] = newOverflow(displaced, r.reflectiveEvidence[second])
}

func newOverflow(first, second ReflectiveEvidence) ReflectiveEvidence {
	count := saturatingAdd(first.Count, second.Count)
	latest := first.OccurredAt
	if second.OccurredAt.After(latest) {
		latest = second.OccurredAt
	}
	return ReflectiveEvidence{ID: reflectiveOverflowID, Kind: "overflow", Summary: fmt.Sprintf("%d displaced or lower-significance operational outcomes remain unprocessed", count), OccurredAt: latest, Weight: combinedWeight(first.Weight, second.Weight), Revision: 1, Count: count}
}

func mergeOverflow(overflow, item ReflectiveEvidence) ReflectiveEvidence {
	overflow.Count = saturatingAdd(overflow.Count, item.Count)
	overflow.Revision++
	if item.OccurredAt.After(overflow.OccurredAt) {
		overflow.OccurredAt = item.OccurredAt
	}
	overflow.Weight = combinedWeight(overflow.Weight, item.Weight)
	overflow.Summary = fmt.Sprintf("%d displaced or lower-significance operational outcomes remain unprocessed", overflow.Count)
	return overflow
}

func coalescibleEvidence(items []ReflectiveEvidence, incoming ReflectiveEvidence) int {
	if incoming.Kind != "tool_success" && incoming.Kind != "tool_failure" {
		return -1
	}
	for index, item := range items {
		if item.Kind == incoming.Kind && item.Summary == incoming.Summary {
			return index
		}
	}
	return -1
}

func mergeEvidence(existing, incoming ReflectiveEvidence) ReflectiveEvidence {
	existing.Count = saturatingAdd(existing.Count, incoming.Count)
	existing.Revision++
	if incoming.OccurredAt.After(existing.OccurredAt) {
		existing.OccurredAt = incoming.OccurredAt
	}
	existing.Weight = combinedWeight(existing.Weight, incoming.Weight)
	return existing
}

func combinedWeight(a, b float64) float64 { return 1 - (1-a)*(1-b) }

func saturatingAdd(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}

func weakestEvidence(items []ReflectiveEvidence, skipOverflow bool) int {
	return weakestEvidenceExceptKind(items, -1, skipOverflow)
}

func weakestEvidenceExcept(items []ReflectiveEvidence, excluded int) int {
	return weakestEvidenceExceptKind(items, excluded, false)
}

func weakestEvidenceExceptKind(items []ReflectiveEvidence, excluded int, skipOverflow bool) int {
	index := -1
	for candidate := range items {
		if candidate == excluded || (skipOverflow && items[candidate].ID == reflectiveOverflowID) {
			continue
		}
		if index < 0 || items[candidate].Weight < items[index].Weight || (items[candidate].Weight == items[index].Weight && items[candidate].OccurredAt.Before(items[index].OccurredAt)) {
			index = candidate
		}
	}
	return index
}

func evidenceIndex(items []ReflectiveEvidence, id string) int {
	for index := range items {
		if items[index].ID == id {
			return index
		}
	}
	return -1
}

func pressureForEvidence(evidence []ReflectiveEvidence) float64 {
	pressure := 0.0
	for _, item := range evidence {
		pressure = combinedWeight(pressure, clampSignal(item.Weight))
	}
	return pressure
}

func validateReflectiveEvidence(item ReflectiveEvidence) error {
	if item.ID == "" || item.Kind == "" || item.OccurredAt.IsZero() || item.Summary == "" || len(item.Summary) > MaxReflectiveEvidenceSummary || item.Weight <= 0 || item.Weight > 1 {
		return ErrInvalidReflectiveEvidence
	}
	return nil
}

func normalizeReflectiveEvidence(item ReflectiveEvidence) ReflectiveEvidence {
	item.OccurredAt = item.OccurredAt.UTC()
	if item.Revision == 0 {
		item.Revision = 1
	}
	if item.Count == 0 {
		item.Count = 1
	}
	return item
}

func validReflectiveEvidence(input []ReflectiveEvidence) []ReflectiveEvidence {
	result := make([]ReflectiveEvidence, 0, min(len(input), MaxReflectiveEvidence))
	seen := make(map[string]struct{})
	for _, item := range input {
		if len(result) == MaxReflectiveEvidence || validateReflectiveEvidence(item) != nil {
			continue
		}
		if _, ok := seen[item.ID]; ok {
			continue
		}
		seen[item.ID] = struct{}{}
		result = append(result, normalizeReflectiveEvidence(item))
	}
	return result
}
