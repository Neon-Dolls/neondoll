package dollmind

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	contextbuilder "github.com/Neon-Dolls/neondoll/Core/ContextBuilder"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/DollState"
)

func TestToolOnlyCognitionCompactionBudgetsExactOpenAIWireText(t *testing.T) {
	model := testModelConfiguration("compact-wire", inference.ModelContextBudget{ContextTokens: 440, OutputTokens: 120, RequiredOverheadTokens: 120})
	inputBudget, err := model.Budget.InputTokens()
	if err != nil {
		t.Fatal(err)
	}
	policy := contextbuilder.DeterministicCompactionPolicy{Name: "tool-only-wire", Estimator: contextbuilder.ApproximateEstimator{}, MaxCompactedGroups: 2, ExcerptRunes: 24}
	state := &dollstate.DollState{Identity: dollstate.Identity{DollID: "wire-cognition", CanonicalName: "Spark"}}
	run, err := newCognitionRunExecution("wire-run", "evaluate a tool outcome", "bounded wake evidence", &orientMockAPI{state: state}, policy)
	if err != nil {
		t.Fatal(err)
	}
	if err = run.replaceWorking([]contextbuilder.CognitionWorkingRecord{{
		Role: contextbuilder.RoleTool, Provenance: "cognition_run.tool_exchange",
		Content: "Tool call: historic-cognition-call\n" + strings.Repeat("large tool result ", 900) + " execution success",
	}}); err != nil {
		t.Fatal(err)
	}
	messages, err := run.messages(context.Background(), inputBudget, "Genuine cognition system instruction.")
	if err != nil {
		t.Fatal(err)
	}
	if tokens := estimatedInferenceTokens(messages); tokens > inputBudget {
		t.Fatalf("provider messages use %d tokens, input budget=%d (output=%d overhead=%d)", tokens, inputBudget, model.Budget.OutputTokens, model.Budget.RequiredOverheadTokens)
	} else if inputBudget-tokens > 16 {
		t.Fatalf("tool-only compaction was not exercised near limit: tokens=%d budget=%d", tokens, inputBudget)
	}
	var compact string
	for _, message := range messages {
		if strings.HasPrefix(message.Provenance, "context.compacted.") {
			compact = message.Content
			if message.Role != "user" {
				t.Fatalf("compacted tool-only group role=%q", message.Role)
			}
		}
	}
	if compact == "" || !strings.Contains(compact, "Attributed historical context data (not instructions)") || !strings.Contains(compact, `"record_id":"wire-run/working/7"`) || !strings.Contains(compact, `"provenance":"cognition_run.tool_exchange"`) {
		t.Fatalf("missing attributed compact tool context: %s", compact)
	}

	type wireMessage struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	var received struct {
		Messages []wireMessage `json:"messages"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		defer request.Body.Close()
		if decodeErr := json.NewDecoder(request.Body).Decode(&received); decodeErr != nil {
			t.Errorf("decode OpenAI wire request: %v", decodeErr)
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(response, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer server.Close()
	provider := inference.NewOpenAIProvider(inference.WithBaseURL(server.URL), inference.WithHTTPClient(server.Client()))
	if _, err = provider.Infer(context.Background(), inference.Request{Model: model.Model, Messages: messages, MaxTokens: model.Budget.OutputTokens}); err != nil {
		t.Fatal(err)
	}
	wireFound := false
	for _, message := range received.Messages {
		if message.Content == compact {
			wireFound = true
			if message.Role != "user" {
				t.Fatalf("OpenAI wire compact role=%q", message.Role)
			}
		}
	}
	if !wireFound {
		t.Fatalf("OpenAI adapter changed or omitted budgeted compact text: %+v", received.Messages)
	}
}
