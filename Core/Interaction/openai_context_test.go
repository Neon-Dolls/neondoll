package interaction

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/Config"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Persistence"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

type openAIWireRequest struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

func TestOpenAIAdapterRendersHistoricalToolExchangeAsAttributedData(t *testing.T) {
	tests := []struct {
		name      string
		budget    int
		compacted bool
	}{
		{name: "verbatim", budget: 12000},
		{name: "compacted", budget: 1800, compacted: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "core.db")
			store, err := persistence.NewStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			seedDoll(t, store, "openai-history-doll", "HistoryDoll")
			sessions, history := interactionSessionStores(t, store)
			created := createInteractionSession(t, sessions, "openai-history")

			tools := sizedInteractionTools{output: strings.Repeat("historic-output ", 600) + " execution success"}
			toolProvider := &interactionToolProvider{responses: []*inference.Response{
				{ToolCalls: []inference.ToolCall{{ID: "wire-history-call", Name: "runtime.info__read"}}},
				{Content: "historic work complete"},
			}}
			toolService := New(store, toolProvider, logger.New(logger.ErrorLevel, io.Discard), WithModelConfiguration(testModelConfiguration), WithToolExecutor(tools))
			toolEvent := newResponse("openai-history-doll", "use a tool first")
			if _, err = toolService.HandleInteraction(context.Background(), created, &toolEvent); err != nil {
				t.Fatal(err)
			}
			stored, err := history.ListSessionMessages(context.Background(), created.ID)
			if err != nil || len(stored) != 3 {
				t.Fatalf("tool history=%+v err=%v", stored, err)
			}
			toolRecordID := stored[1].ID

			var mu sync.Mutex
			var wire openAIWireRequest
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				defer request.Body.Close()
				var received openAIWireRequest
				if decodeErr := json.NewDecoder(request.Body).Decode(&received); decodeErr != nil {
					t.Errorf("decode OpenAI request: %v", decodeErr)
				}
				mu.Lock()
				wire = received
				mu.Unlock()
				response.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(response, `{"choices":[{"message":{"role":"assistant","content":"later answer"}}]}`)
			}))
			defer server.Close()
			provider := inference.NewOpenAIProvider(inference.WithBaseURL(server.URL), inference.WithHTTPClient(server.Client()))
			model := config.ModelConfiguration{Name: "wire", Provider: "openai", Model: "wire-model", Endpoint: server.URL,
				Budget: inference.ModelContextBudget{ContextTokens: test.budget, OutputTokens: 100, RequiredOverheadTokens: 100}}
			service := New(store, provider, logger.New(logger.ErrorLevel, io.Discard), WithModelConfiguration(model))
			later := newResponse("openai-history-doll", "later question")
			if _, err = service.HandleInteraction(context.Background(), created, &later); err != nil {
				t.Fatal(err)
			}

			mu.Lock()
			messages := append([]struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			}(nil), wire.Messages...)
			mu.Unlock()
			found := false
			for _, message := range messages {
				if strings.Contains(message.Content, "wire-history-call") || strings.Contains(message.Content, toolRecordID) {
					found = true
					if message.Role == "system" || message.Role == "tool" {
						t.Fatalf("historical tool exchange used invalid/elevated role %q: %s", message.Role, message.Content)
					}
					if !strings.Contains(message.Content, toolRecordID) {
						t.Errorf("historical exchange missing source reference %q: %s", toolRecordID, message.Content)
					}
					if test.compacted != strings.Contains(message.Content, "Deterministic compact context record") {
						t.Errorf("compaction=%v content=%s", test.compacted, message.Content)
					}
				}
				if message.Role == "system" && (strings.Contains(message.Content, "wire-history-call") || strings.Contains(message.Content, toolRecordID)) {
					t.Fatalf("historical exchange entered system content: %s", message.Content)
				}
			}
			if !found {
				t.Fatalf("OpenAI JSON omitted historical exchange; messages=%+v", messages)
			}
		})
	}
}
