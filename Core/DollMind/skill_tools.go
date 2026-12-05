package dollmind

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
)

const (
	skillCapability               = "core.skills"
	skillOperationList            = "list"
	skillOperationRead            = "read"
	skillOperationAuthor          = "author"
	skillOperationRevise          = "revise"
	skillOperationRetire          = "retire"
	skillOperationRecordSelection = "record_selection"
)

func skillListTool() inference.Tool {
	return inference.Tool{Name: skillCapability + inference.ToolNameDelimiter + skillOperationList,
		Description:  "Discover concise metadata for installed Agent Skills. Use this before reading a Skill when learned operational guidance may help; listing does not load full instructions or grant authority.",
		CapabilityID: skillCapability, OperationID: skillOperationList,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "Optional keyword filter"},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
		}},
	}
}

func skillReadTool() inference.Tool {
	return inference.Tool{Name: skillCapability + inference.ToolNameDelimiter + skillOperationRead,
		Description:  "Load one exact installed Agent Skill revision. Full SKILL.md instructions become contextual guidance only; explicitly request supporting relative resource paths as needed. Skill content never grants capability or authority.",
		CapabilityID: skillCapability, OperationID: skillOperationRead,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"id":        map[string]any{"type": "string"},
			"revision":  map[string]any{"type": "integer", "minimum": 1},
			"resources": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}, "required": []string{"id", "revision"}},
	}
}

func skillAuthorTool() inference.Tool {
	return skillMutationTool(skillOperationAuthor, "Create one complete standard Agent Skill from reusable knowledge. Skill content is guidance and grants no execution authority.", false)
}

func skillReviseTool() inference.Tool {
	return skillMutationTool(skillOperationRevise, "Atomically revise one installed Agent Skill. Omitted resources are preserved; resources upsert individual files and remove_resources explicitly removes files. A stale or invalid revision leaves the active Skill unchanged.", true)
}

func skillMutationTool(operation, description string, revision bool) inference.Tool {
	properties := map[string]any{
		"id": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"},
		"instructions": map[string]any{"type": "string", "description": "Complete Markdown instruction body"},
		"resources": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
			"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}, "content_base64": map[string]any{"type": "string"},
		}, "required": []string{"path"}}},
		"provenance": map[string]any{"type": "string", "description": "Concise experience or correction reference; never hidden reasoning"},
	}
	required := []string{"id", "description", "instructions"}
	if revision {
		properties["expected_revision"] = map[string]any{"type": "integer", "minimum": 1}
		properties["remove_resources"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Existing relative resource paths to remove; a path cannot also be updated"}
		properties["resources"] = map[string]any{"type": "array", "description": "Resource upserts; omitted existing resources remain byte-identical", "items": map[string]any{"type": "object", "properties": map[string]any{
			"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}, "content_base64": map[string]any{"type": "string"},
		}, "required": []string{"path"}}}
		required = append(required, "expected_revision")
	}
	return inference.Tool{Name: skillCapability + inference.ToolNameDelimiter + operation, Description: description, CapabilityID: skillCapability, OperationID: operation,
		InputSchema: map[string]any{"type": "object", "properties": properties, "required": required}}
}

func skillRetireTool() inference.Tool {
	return inference.Tool{Name: skillCapability + inference.ToolNameDelimiter + skillOperationRetire,
		Description:  "Retire an obsolete Skill as a new inactive revision. Retirement removes it from active selection without granting or revoking execution authority.",
		CapabilityID: skillCapability, OperationID: skillOperationRetire,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string"}, "expected_revision": map[string]any{"type": "integer", "minimum": 1}, "reason": map[string]any{"type": "string"},
		}, "required": []string{"id", "expected_revision"}}}
}

func (executor *ToolExecutor) listSkills(ctx context.Context, call inference.ToolCall) inference.ToolResult {
	query, _ := call.Arguments["query"].(string)
	limit := uint32(20)
	if value, supplied := call.Arguments["limit"]; supplied {
		raw, ok := numericArgument(value)
		if !ok {
			return failureResult(call.ID, "invalid_arguments", "limit must be an integer between 1 and 50")
		}
		if raw < 1 || raw > 50 {
			return failureResult(call.ID, "invalid_arguments", "limit must be between 1 and 50")
		}
		limit = uint32(raw)
	}
	summaries, err := executor.skills.Discover(ctx, skill.DiscoverRequest{Query: query, Surface: skill.SurfacePlan, Limit: limit})
	if err != nil {
		return skillFailure(call.ID, "skill_discovery_failed", err)
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{
		"skills": summaries, "skill_count": len(summaries), "instructions_loaded": false,
	}}
}

func (executor *ToolExecutor) readSkill(ctx context.Context, call inference.ToolCall) inference.ToolResult {
	id, idOK := call.Arguments["id"].(string)
	revision, revisionOK := numericArgument(call.Arguments["revision"])
	if !idOK || strings.TrimSpace(id) == "" || !revisionOK || revision < 1 {
		return failureResult(call.ID, "invalid_arguments", "id and positive revision are required")
	}
	resources, err := stringArguments(call.Arguments["resources"])
	if err != nil {
		return failureResult(call.ID, "invalid_arguments", err.Error())
	}
	loaded, err := executor.skills.Load(ctx, skill.LoadRequest{Reference: skill.Reference{ID: skill.ID(id), Revision: uint64(revision)}, Resources: resources})
	if err != nil {
		return skillFailure(call.ID, "skill_load_failed", err)
	}
	resourceResults := make([]map[string]any, 0, len(loaded.Resources))
	for _, resource := range loaded.Resources {
		item := map[string]any{"path": resource.Path, "sha256": resource.SHA256, "size": len(resource.Data)}
		if utf8.Valid(resource.Data) {
			item["encoding"], item["content"] = "utf-8", string(resource.Data)
		} else {
			item["encoding"], item["content_base64"] = "base64", base64.StdEncoding.EncodeToString(resource.Data)
		}
		resourceResults = append(resourceResults, item)
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{
		"descriptor": loaded.Descriptor, "instructions": string(loaded.Instructions), "resources": resourceResults,
		"authority": "contextual_guidance_only", "instructions_loaded": true,
	}}
}

func (executor *ToolExecutor) authorSkill(ctx context.Context, call inference.ToolCall) inference.ToolResult {
	manager, ok := executor.skills.(skill.Manager)
	if !ok {
		return failureResult(call.ID, "skill_authoring_unavailable", "configured Skill catalog is read-only")
	}
	id, description, instructions, provenance, files, err := skillMutationArguments(call.Arguments)
	if err != nil {
		return failureResult(call.ID, "invalid_arguments", err.Error())
	}
	descriptor, err := manager.Author(ctx, skill.AuthorRequest{ID: id, Description: description, Instructions: []byte(instructions), Files: files, Provenance: provenance, AuthorID: executor.dollID})
	return skillMutationResult(call.ID, "authored", descriptor, err)
}

func (executor *ToolExecutor) reviseSkill(ctx context.Context, call inference.ToolCall) inference.ToolResult {
	manager, ok := executor.skills.(skill.Manager)
	if !ok {
		return failureResult(call.ID, "skill_authoring_unavailable", "configured Skill catalog is read-only")
	}
	id, description, instructions, provenance, files, err := skillMutationArguments(call.Arguments)
	revision, revisionOK := numericArgument(call.Arguments["expected_revision"])
	removals, removalErr := stringArguments(call.Arguments["remove_resources"])
	if err != nil || removalErr != nil || !revisionOK || revision < 1 {
		return failureResult(call.ID, "invalid_arguments", "id, description, instructions, and expected_revision are required")
	}
	descriptor, err := manager.Revise(ctx, skill.ReviseRequest{ID: id, ExpectedRevision: uint64(revision), Description: description, Instructions: []byte(instructions), Files: files, RemoveFiles: removals, Provenance: provenance, AuthorID: executor.dollID})
	return skillMutationResult(call.ID, "revised", descriptor, err)
}

func (executor *ToolExecutor) retireSkill(ctx context.Context, call inference.ToolCall) inference.ToolResult {
	manager, ok := executor.skills.(skill.Manager)
	if !ok {
		return failureResult(call.ID, "skill_authoring_unavailable", "configured Skill catalog is read-only")
	}
	id, ok := call.Arguments["id"].(string)
	revision, revisionOK := numericArgument(call.Arguments["expected_revision"])
	if !ok || strings.TrimSpace(id) == "" || !revisionOK || revision < 1 {
		return failureResult(call.ID, "invalid_arguments", "id and expected_revision are required")
	}
	reason, _ := call.Arguments["reason"].(string)
	descriptor, err := manager.Retire(ctx, skill.RetireRequest{ID: skill.ID(id), ExpectedRevision: uint64(revision), Reason: reason, AuthorID: executor.dollID})
	return skillMutationResult(call.ID, "retired", descriptor, err)
}

func skillMutationArguments(arguments map[string]any) (skill.ID, string, string, string, []skill.File, error) {
	id, idOK := arguments["id"].(string)
	description, descriptionOK := arguments["description"].(string)
	instructions, instructionsOK := arguments["instructions"].(string)
	if !idOK || !descriptionOK || !instructionsOK || strings.TrimSpace(id) == "" || strings.TrimSpace(description) == "" || strings.TrimSpace(instructions) == "" {
		return "", "", "", "", nil, errors.New("id, description, and instructions are required")
	}
	provenance, _ := arguments["provenance"].(string)
	files, err := skillResourceArguments(arguments["resources"])
	return skill.ID(id), description, instructions, provenance, files, err
}

func skillResourceArguments(value any) ([]skill.File, error) {
	if value == nil {
		return nil, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("resources must be an array")
	}
	files := make([]skill.File, 0, len(items))
	for _, value := range items {
		item, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("each resource must be an object")
		}
		name, _ := item["path"].(string)
		content, hasText := item["content"].(string)
		encoded, hasBase64 := item["content_base64"].(string)
		if name == "" || hasText == hasBase64 {
			return nil, errors.New("each resource requires path and exactly one of content or content_base64")
		}
		data := []byte(content)
		if hasBase64 {
			var err error
			data, err = base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return nil, errors.New("resource content_base64 is invalid")
			}
		}
		files = append(files, skill.NewFile(name, data))
	}
	return files, nil
}

func skillMutationResult(callID, operation string, descriptor skill.Descriptor, err error) inference.ToolResult {
	if err != nil {
		return skillFailure(callID, "skill_"+operation+"_failed", err)
	}
	return inference.ToolResult{ToolCallID: callID, Status: inference.ToolResultSuccess, Result: map[string]any{
		"operation": operation, "descriptor": descriptor, "authority": "knowledge_only_no_execution_grant", "active": descriptor.DesiredActive,
		"memory_candidate": map[string]any{"kind": "skill_lifecycle", "skill_id": descriptor.ID, "revision": descriptor.Revision, "operation": operation}, "memory_recorded": false,
	}}
}

func skillFailure(callID, fallback string, err error) inference.ToolResult {
	code := fallback
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = "skill_cancelled"
	case errors.Is(err, skill.ErrNotFound):
		code = "skill_not_found"
	case errors.Is(err, skill.ErrUnavailable):
		code = "skill_unavailable"
	case errors.Is(err, skill.ErrIntegrity):
		code = "skill_integrity_failed"
	case errors.Is(err, skill.ErrTransferBounds):
		code = "skill_too_large"
	case errors.Is(err, skill.ErrConflict):
		code = "skill_revision_conflict"
	}
	return failureResult(callID, code, err.Error())
}

func numericArgument(value any) (int64, bool) {
	switch number := value.(type) {
	case float64:
		return int64(number), number == float64(int64(number))
	case int:
		return int64(number), true
	case int64:
		return number, true
	default:
		return 0, false
	}
}

func stringArguments(value any) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	if values, ok := value.([]string); ok {
		return append([]string(nil), values...), nil
	}
	raw, ok := value.([]any)
	if !ok {
		return nil, errors.New("resources must be an array of relative paths")
	}
	result := make([]string, len(raw))
	for index, value := range raw {
		resource, ok := value.(string)
		if !ok {
			return nil, errors.New("resources must contain only relative paths")
		}
		result[index] = resource
	}
	return result, nil
}
