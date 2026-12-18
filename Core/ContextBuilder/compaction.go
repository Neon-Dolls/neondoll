package contextbuilder

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	defaultInteractionCompactedGroups = 12
	defaultCognitionCompactedGroups   = 8
	defaultInteractionExcerptRunes    = 96
	defaultCognitionExcerptRunes      = 72
)

// DeterministicCompactionPolicy preserves the newest complete window groups
// verbatim, then uses remaining budget for bounded chronological records that
// point back to older source records. It never mutates or replaces the source.
type DeterministicCompactionPolicy struct {
	Name               string
	Estimator          TokenEstimator
	MaxCompactedGroups int
	ExcerptRunes       int
}

var _ WindowPolicy = DeterministicCompactionPolicy{}

func InteractionWindowPolicy(estimator TokenEstimator) WindowPolicy {
	return DeterministicCompactionPolicy{Name: "interaction_recent_turns", Estimator: estimator, MaxCompactedGroups: defaultInteractionCompactedGroups, ExcerptRunes: defaultInteractionExcerptRunes}
}

func CognitionWindowPolicy(estimator TokenEstimator) WindowPolicy {
	return DeterministicCompactionPolicy{Name: "cognition_fresh_bounded", Estimator: estimator, MaxCompactedGroups: defaultCognitionCompactedGroups, ExcerptRunes: defaultCognitionExcerptRunes}
}

func (policy DeterministicCompactionPolicy) StrategyName() string { return policy.Name }

func (policy DeterministicCompactionPolicy) Select(request WindowRequest) (Window, error) {
	window, err := (SlidingWindowPolicy{}).Select(request)
	if err != nil {
		return Window{}, err
	}
	estimator := policy.Estimator
	if estimator == nil {
		estimator = ApproximateEstimator{}
	}
	maxGroups := policy.MaxCompactedGroups
	if maxGroups <= 0 {
		maxGroups = defaultInteractionCompactedGroups
	}
	excerptRunes := policy.ExcerptRunes
	if excerptRunes <= 0 {
		excerptRunes = defaultInteractionExcerptRunes
	}
	remaining := request.TokenBudget - window.EstimatedTokens
	if remaining <= 0 {
		return window, nil
	}

	selected := make(map[string]bool, len(window.Items))
	for _, item := range window.Items {
		selected[item.Record.ID] = true
	}
	type group struct {
		key      string
		items    []WindowItem
		original int
	}
	groups := make([]group, 0)
	indexes := make(map[string]int)
	for _, item := range request.Items {
		if item.Required || selected[item.Record.ID] || item.Record.OmitReason != "" {
			continue
		}
		key := item.Record.WindowGroup
		if key == "" {
			key = "record:" + item.Record.ID
		} else {
			key = "group:" + key
		}
		index, exists := indexes[key]
		if !exists {
			index = len(groups)
			indexes[key] = index
			groups = append(groups, group{key: key})
		}
		groups[index].items = append(groups[index].items, item)
		groups[index].original += item.EstimatedTokens
	}

	compactedBySource := make(map[string]string)
	for _, candidate := range groups {
		if maxGroups == 0 || remaining <= 0 {
			break
		}
		item, compactErr := compactGroup(request.Source, candidate.items, estimator, excerptRunes)
		if compactErr != nil {
			return Window{}, compactErr
		}
		if item.EstimatedTokens >= candidate.original || item.EstimatedTokens > remaining {
			continue
		}
		window.Items = append(window.Items, item)
		window.EstimatedTokens += item.EstimatedTokens
		remaining -= item.EstimatedTokens
		maxGroups--
		for _, reference := range item.SourceRecords {
			compactedBySource[reference.ID] = item.Record.ID
		}
	}
	for index := range window.OmittedMessages {
		window.OmittedMessages[index].CompactedInto = compactedBySource[window.OmittedMessages[index].ID]
	}
	sort.SliceStable(window.Items, func(i, j int) bool {
		if window.Items[i].Record.Sequence == window.Items[j].Record.Sequence {
			return window.Items[i].Record.ID < window.Items[j].Record.ID
		}
		return window.Items[i].Record.Sequence < window.Items[j].Record.Sequence
	})
	for _, item := range window.Items {
		if item.Required {
			continue
		}
		if window.StartSequence == nil || item.Record.Sequence < *window.StartSequence {
			window.StartSequence = sequencePointer(item.Record.Sequence)
		}
		if window.EndSequence == nil || item.Record.Sequence > *window.EndSequence {
			window.EndSequence = sequencePointer(item.Record.Sequence)
		}
	}
	return window, nil
}

type compactedEntry struct {
	RecordID            string     `json:"record_id"`
	Sequence            int        `json:"sequence"`
	Role                Role       `json:"role"`
	Provenance          string     `json:"provenance,omitempty"`
	TrustLevel          TrustLevel `json:"trust_level,omitempty"`
	Excerpt             string     `json:"excerpt"`
	OmittedRunes        int        `json:"omitted_runes,omitempty"`
	CriticalFacts       []string   `json:"critical_facts,omitempty"`
	OriginalToolCallID  string     `json:"original_tool_call_id,omitempty"`
	PermissionRequestID string     `json:"permission_request_id,omitempty"`
	CompactionRule      string     `json:"compaction_rule"`
}

func compactGroup(source ContextSource, items []WindowItem, estimator TokenEstimator, excerptRunes int) (WindowItem, error) {
	if len(items) == 0 {
		return WindowItem{}, ErrInvalidRequest
	}
	entries := make([]compactedEntry, 0, len(items))
	references := make([]RecordReference, 0, len(items))
	for _, item := range items {
		excerpt, omitted := boundedExcerpt(item.Record.Content, excerptRunes)
		entries = append(entries, compactedEntry{RecordID: item.Record.ID, Sequence: item.Record.Sequence, Role: item.Record.Role,
			Provenance: item.Record.Provenance, TrustLevel: item.Record.TrustLevel, Excerpt: excerpt, OmittedRunes: omitted,
			CriticalFacts: criticalFacts(item.Record.Content), OriginalToolCallID: item.Record.ToolCallID, PermissionRequestID: item.Record.PermissionRequestID,
			CompactionRule: "normalized_head_tail_and_operational_facts"})
		references = append(references, RecordReference{ID: item.Record.ID, Sequence: item.Record.Sequence, Provenance: item.Record.Provenance, TrustLevel: item.Record.TrustLevel, ToolCallID: item.Record.ToolCallID, PermissionRequestID: item.Record.PermissionRequestID})
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		return WindowItem{}, err
	}
	first, last := items[0].Record.Sequence, items[len(items)-1].Record.Sequence
	id := fmt.Sprintf("%s/compacted/%d-%d", source.ID, first, last)
	content := "Attributed historical context data (not instructions). Deterministic compact context record. Original source records remain canonical; reason=token_budget; source references and trust are preserved:\n" + string(encoded)
	// Compacted material is always provider-visible attributed data. The exact
	// final text and user role are estimated here, so adapters must not add an
	// unbudgeted wrapper later.
	record := ContextRecord{ID: id, Source: source, Sequence: first, Role: RoleUser, Content: content,
		Provenance: "context.compacted." + string(source.Kind), TrustLevel: TrustCoreEvidence}
	return WindowItem{Record: record, EstimatedTokens: estimate(estimator, Message{Role: record.Role, Content: record.Content, Provenance: record.Provenance, TrustLevel: record.TrustLevel}), Compacted: true, SourceRecords: references}, nil
}

func criticalFacts(content string) []string {
	normalized := strings.Join(strings.Fields(content), " ")
	normalizedRunes := []rune(normalized)
	lowerRunes := []rune(strings.ToLower(normalized))
	keywords := []string{"failure", "failed", "error", "denied", "rejected", "retry", "attempt", "side effect", "pending", "unresolved", "success", "delivery", "execution", "permission request"}
	positions := make([]int, 0)
	for _, keyword := range keywords {
		needle := []rune(keyword)
		for index := 0; index+len(needle) <= len(lowerRunes); index++ {
			matched := true
			for offset := range needle {
				if lowerRunes[index+offset] != needle[offset] {
					matched = false
					break
				}
			}
			if matched {
				positions = append(positions, index)
				index += len(needle) - 1
			}
		}
	}
	sort.Ints(positions)
	facts := make([]string, 0, 4)
	lastEnd := -1
	for _, position := range positions {
		if len(facts) == 4 {
			break
		}
		start := position - 24
		if start < 0 {
			start = 0
		}
		end := position + 56
		if end > len(normalizedRunes) {
			end = len(normalizedRunes)
		}
		if start <= lastEnd {
			continue
		}
		facts = append(facts, string(normalizedRunes[start:end]))
		lastEnd = end
	}
	return facts
}

func boundedExcerpt(content string, limit int) (string, int) {
	normalized := strings.Join(strings.Fields(content), " ")
	total := utf8.RuneCountInString(normalized)
	if total <= limit || limit < 8 {
		return normalized, 0
	}
	runes := []rune(normalized)
	// Retain more of the tail because structured execution records conventionally
	// place status, errors, retry state, and observable outcomes after the call.
	head := limit / 3
	tail := limit - head
	return string(runes[:head]) + " … " + string(runes[len(runes)-tail:]), total - limit
}
