package pulse

import "fmt"

func (r *Runner) retainAtCapacity(incoming ReflectiveEvidence) {
	overflow := evidenceIndex(r.reflectiveEvidence, reflectiveOverflowID)
	weakest := weakestEvidence(r.reflectiveEvidence, true)
	if overflow >= 0 {
		if weakest >= 0 && incoming.Weight > r.reflectiveEvidence[weakest].Weight {
			displaced := r.reflectiveEvidence[weakest]
			incoming.Revision = r.nextEvidenceRevisionLocked()
			r.reflectiveEvidence[weakest] = incoming
			r.reflectiveEvidence[overflow] = r.mergeOverflow(r.reflectiveEvidence[overflow], displaced)
			return
		}
		r.reflectiveEvidence[overflow] = r.mergeOverflow(r.reflectiveEvidence[overflow], incoming)
		return
	}
	if incoming.Weight <= r.reflectiveEvidence[weakest].Weight {
		r.reflectiveEvidence[weakest] = r.newOverflow(r.reflectiveEvidence[weakest], incoming)
		return
	}
	second := weakestEvidenceExcept(r.reflectiveEvidence, weakest)
	displaced := r.reflectiveEvidence[weakest]
	incoming.Revision = r.nextEvidenceRevisionLocked()
	r.reflectiveEvidence[weakest] = incoming
	r.reflectiveEvidence[second] = r.newOverflow(displaced, r.reflectiveEvidence[second])
}

func (r *Runner) newOverflow(first, second ReflectiveEvidence) ReflectiveEvidence {
	count := saturatingAdd(first.Count, second.Count)
	latest := first.OccurredAt
	if second.OccurredAt.After(latest) {
		latest = second.OccurredAt
	}
	return ReflectiveEvidence{ID: reflectiveOverflowID, Kind: "overflow", Summary: fmt.Sprintf("%d displaced or lower-significance operational outcomes remain unprocessed", count), OccurredAt: latest, Weight: combinedWeight(first.Weight, second.Weight), Revision: r.nextEvidenceRevisionLocked(), Count: count}
}

func (r *Runner) mergeOverflow(overflow, item ReflectiveEvidence) ReflectiveEvidence {
	overflow.Count = saturatingAdd(overflow.Count, item.Count)
	overflow.Revision = r.nextEvidenceRevisionLocked()
	if item.OccurredAt.After(overflow.OccurredAt) {
		overflow.OccurredAt = item.OccurredAt
	}
	overflow.Weight = combinedWeight(overflow.Weight, item.Weight)
	overflow.Summary = fmt.Sprintf("%d displaced or lower-significance operational outcomes remain unprocessed", overflow.Count)
	return overflow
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
