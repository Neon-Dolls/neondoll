package contextbuilder_test

import (
	"reflect"
	"strings"
	"testing"

	contextbuilder "github.com/Neon-Dolls/neondoll/Core/ContextBuilder"
)

func TestInteractionStrategyDeterministicallyCompactsOlderStructuredExchange(t *testing.T) {
	source := contextbuilder.ContextSource{Kind: contextbuilder.SourceInteractionSession, ID: "session-a"}
	oldContent := "Tool call retry_side_effect\n" + strings.Repeat("large output ", 80) + "authorization denied; retry failed; side effect unresolved"
	items := []contextbuilder.WindowItem{
		{Record: contextbuilder.ContextRecord{ID: "old-call", Source: source, Sequence: 1, Role: contextbuilder.RoleTool, Content: oldContent, Provenance: "interaction.tool_exchange", TrustLevel: contextbuilder.TrustCoreExecution, WindowGroup: "old-exchange"}, EstimatedTokens: 300},
		{Record: contextbuilder.ContextRecord{ID: "recent-user", Source: source, Sequence: 2, Role: contextbuilder.RoleUser, Content: "latest question", TrustLevel: contextbuilder.TrustObservedSession, WindowGroup: "recent-turn"}, EstimatedTokens: 8},
		{Record: contextbuilder.ContextRecord{ID: "recent-answer", Source: source, Sequence: 3, Role: contextbuilder.RoleAssistant, Content: "latest answer", TrustLevel: contextbuilder.TrustObservedSession, WindowGroup: "recent-turn"}, EstimatedTokens: 8},
		{Record: contextbuilder.ContextRecord{ID: "active-call", Source: source, Sequence: 4, Role: contextbuilder.RoleTool, Content: "active exact tool call and result", Provenance: "interaction.tool_exchange", TrustLevel: contextbuilder.TrustCoreExecution, WindowGroup: "active-call"}, EstimatedTokens: 10, Required: true},
	}
	original := append([]contextbuilder.WindowItem(nil), items...)
	request := contextbuilder.WindowRequest{Source: source, Items: items, TokenBudget: 260}
	policy := contextbuilder.InteractionWindowPolicy(nil)
	first, err := policy.Select(request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := policy.Select(request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("identical inputs produced different windows:\nfirst=%#v\nsecond=%#v", first, second)
	}
	if !reflect.DeepEqual(items, original) {
		t.Fatal("compaction mutated source items")
	}
	if len(first.Items) != 4 || first.Items[len(first.Items)-1].Record.ID != "active-call" || first.Items[len(first.Items)-1].Record.Content != "active exact tool call and result" {
		t.Fatalf("active exchange pairing was not preserved: %#v", first.Items)
	}
	compacted := first.Items[0]
	if !compacted.Compacted || len(compacted.SourceRecords) != 1 || compacted.SourceRecords[0].ID != "old-call" {
		t.Fatalf("older exchange was not compacted with a source reference: %#v", compacted)
	}
	for _, required := range []string{"old-call", "core_execution_result", "authorization denied", "retry failed", "side effect unresolved"} {
		if !strings.Contains(compacted.Record.Content, required) {
			t.Errorf("compact record missing %q: %s", required, compacted.Record.Content)
		}
	}
	if len(first.OmittedMessages) != 1 || first.OmittedMessages[0].CompactedInto != compacted.Record.ID || first.OmittedMessages[0].Reason != contextbuilder.OmittedBudget {
		t.Fatalf("compaction omission metadata=%#v", first.OmittedMessages)
	}
}
