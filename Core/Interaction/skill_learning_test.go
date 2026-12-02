package interaction

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actionpolicy "github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	body "github.com/Neon-Dolls/neondoll/Core/Body"
	cognitiveexecution "github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	dollmind "github.com/Neon-Dolls/neondoll/Core/DollMind"
	inference "github.com/Neon-Dolls/neondoll/Core/Inference"
	skill "github.com/Neon-Dolls/neondoll/Core/Skill"
	skilllocal "github.com/Neon-Dolls/neondoll/Core/Skill/Local"
	"github.com/Neon-Dolls/neondoll/pkg/logger"
)

func TestOrdinaryInteractionCanAuthorAndLoadSkill(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	configuration := skill.DefaultConfiguration()
	configuration.Directory = "skills"
	catalog, err := skilllocal.Open(configuration, skilllocal.Options{DataRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	store := openStore(t)
	seedDoll(t, store, "learning-doll", "LearningDoll")
	sessions, _ := interactionSessionStores(t, store)
	created := createInteractionSession(t, sessions, "body-one")
	provider := &interactionToolProvider{responses: []*inference.Response{
		{ToolCalls: []inference.ToolCall{{ID: "author", Name: "core.skills__author", Arguments: map[string]any{
			"id": "interaction-learning", "description": "Reusable correction learned in conversation.",
			"instructions": "Apply the corrected procedure before answering.",
			"resources":    []any{map[string]any{"path": "references/correction.md", "content": "The corrected detail."}},
		}}}},
		{ToolCalls: []inference.ToolCall{{ID: "list", Name: "core.skills__list", Arguments: map[string]any{"query": "correction"}}}},
		{ToolCalls: []inference.ToolCall{{ID: "read", Name: "core.skills__read", Arguments: map[string]any{"id": "interaction-learning", "revision": float64(1), "resources": []any{"references/correction.md"}}}}},
		{Content: "I learned and applied the reusable correction."},
	}}
	registry := body.NewRegistry()
	executor := dollmind.NewToolExecutor(registry, body.NewGuard(registry, body.NewRuleEvaluator()), actionpolicy.Default(), "learning-doll", dollmind.WithSkillCatalog(catalog))
	service := New(store, provider, logger.New(logger.ErrorLevel, io.Discard), WithModelConfiguration(testModelConfiguration), WithToolExecutor(executor))
	event := newResponse("learning-doll", "This correction will be useful again; learn and apply it.")
	response, err := service.HandleInteraction(context.Background(), created, &event)
	if err != nil || response == nil || len(provider.requests) != 4 {
		t.Fatalf("response=%+v requests=%d err=%v", response, len(provider.requests), err)
	}
	first := strings.Join(messageContents(provider.requests[0].Messages), "\n")
	if !strings.Contains(first, cognitiveexecution.SkillAuthoringGuidance) || !strings.Contains(first, "core.skills__author") {
		t.Fatalf("Interaction lacked authoring capability or guidance: %s", first)
	}
	final := strings.Join(messageContents(provider.requests[3].Messages), "\n")
	if catalog.Count() != 1 || !strings.Contains(final, "Apply the corrected procedure") || !strings.Contains(final, "The corrected detail") {
		t.Fatalf("authored Skill was not immediately discoverable and loadable: count=%d context=%s", catalog.Count(), final)
	}
}
