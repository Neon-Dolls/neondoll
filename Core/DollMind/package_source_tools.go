package dollmind

import (
	"context"
	"errors"
	"strings"

	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	packagesource "github.com/Neon-Dolls/neondoll/Core/PackageSource"
)

const packageSourceCapability = "core.package_sources"

type packageSourceService interface {
	SourceIDs() []string
	Search(context.Context, string, packagesource.SearchRequest) (packagesource.SearchResult, error)
	Plan(context.Context, string, packagesource.PlanRequest) (packagesource.RetainedPlan, error)
	RequestWorkflow(context.Context, string, packagesource.WorkflowRequest) (packagesource.Workflow, error)
	WorkflowStatus(context.Context, string, string) (packagesource.Workflow, error)
	CancelWorkflow(context.Context, string, string) (packagesource.Workflow, error)
	ExecutePlan(context.Context, string, string) (packagesource.ExecutionReport, error)
	ExecuteWorkflow(context.Context, string, string) (packagesource.ExecutionReport, error)
	Proposals() []packagesource.StoredProposal
	Accept(context.Context, string, string) (packagesource.ExecutionReport, error)
	Reject(context.Context, string, string, string) error
}

func packageSourceTools() []inference.Tool {
	tool := func(operation, description string, properties map[string]any, required ...string) inference.Tool {
		if properties == nil {
			properties = map[string]any{}
		}
		schema := map[string]any{"type": "object", "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		return inference.Tool{Name: packageSourceCapability + inference.ToolNameDelimiter + operation, Description: description, CapabilityID: packageSourceCapability, OperationID: operation, InputSchema: schema}
	}
	ref := map[string]any{
		"source_id": map[string]any{"type": "string"}, "package_id": map[string]any{"type": "string"},
		"version": map[string]any{"type": "string"}, "operation": map[string]any{"type": "string", "enum": []string{"install", "update"}},
	}
	return []inference.Tool{
		tool("list", "List configured Package Sources. Sources distribute packages but do not grant execution authority.", nil),
		tool("search", "Search one Package Source for packages without installing them.", map[string]any{"source_id": map[string]any{"type": "string"}, "query": map[string]any{"type": "string"}, "kind": map[string]any{"type": "string", "enum": []string{"skill", "extension"}}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 50}}, "source_id"),
		tool("plan", "Inspect the source-resolved installation or update plan for an exact package.", ref, "source_id", "package_id", "version", "operation"),
		tool("request_workflow", "Ask a Package Source to begin its source-owned acquisition workflow.", ref, "source_id", "package_id", "version", "operation"),
		tool("workflow_status", "Inspect a pending or ready source-owned acquisition workflow.", map[string]any{"source_id": map[string]any{"type": "string"}, "workflow_id": map[string]any{"type": "string"}}, "source_id", "workflow_id"),
		tool("cancel_workflow", "Cancel a pending source-owned acquisition workflow.", map[string]any{"source_id": map[string]any{"type": "string"}, "workflow_id": map[string]any{"type": "string"}}, "source_id", "workflow_id"),
		tool("execute_plan", "Execute one exact previously inspected source-authored plan through Core's authorized lifecycle. Installation does not grant the installed package execution authority.", map[string]any{"source_id": map[string]any{"type": "string"}, "plan_reference": map[string]any{"type": "string"}}, "source_id", "plan_reference"),
		tool("execute_workflow", "Execute the ready plan returned by a source-owned workflow through Core's authorized lifecycle.", map[string]any{"source_id": map[string]any{"type": "string"}, "workflow_id": map[string]any{"type": "string"}}, "source_id", "workflow_id"),
		tool("proposals", "List durable Package Source installation or update proposals. A proposal is not authorization to install.", map[string]any{"source_id": map[string]any{"type": "string"}}),
		tool("accept_proposal", "Accept and execute one durable pending proposal through Core's authorized installation lifecycle.", map[string]any{"source_id": map[string]any{"type": "string"}, "proposal_id": map[string]any{"type": "string"}}, "source_id", "proposal_id"),
		tool("reject_proposal", "Reject one durable pending Package Source proposal.", map[string]any{"source_id": map[string]any{"type": "string"}, "proposal_id": map[string]any{"type": "string"}, "reason": map[string]any{"type": "string"}}, "source_id", "proposal_id", "reason"),
	}
}

func (executor *ToolExecutor) executePackageSourceTool(ctx context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, operation string) inference.ToolResult {
	service := executor.packageSources
	if service == nil {
		return failureResult(call.ID, "package_sources_unavailable", "Package Source service is unavailable")
	}
	sourceID, _ := call.Arguments["source_id"].(string)
	var value any
	var err error
	var executionReport *packagesource.ExecutionReport
	switch operation {
	case "list":
		ids := service.SourceIDs()
		value = map[string]any{"sources": ids, "source_count": len(ids)}
	case "search":
		var request packagesource.SearchRequest
		request.Query, _ = call.Arguments["query"].(string)
		request.Limit = 20
		if raw, ok := numericArgument(call.Arguments["limit"]); ok && raw > 0 && raw <= 50 {
			request.Limit = uint32(raw)
		} else if _, supplied := call.Arguments["limit"]; supplied {
			return failureResult(call.ID, "invalid_arguments", "limit must be an integer between 1 and 50")
		}
		if kind, _ := call.Arguments["kind"].(string); kind != "" {
			if kind != string(packagesource.KindSkill) && kind != string(packagesource.KindExtension) {
				return failureResult(call.ID, "invalid_arguments", "kind must be skill or extension")
			}
			request.Kinds = []packagesource.Kind{packagesource.Kind(kind)}
		}
		value, err = service.Search(ctx, sourceID, request)
	case "plan":
		var request packagesource.PlanRequest
		request, err = packagePlanRequest(call.Arguments)
		if err == nil {
			value, err = service.Plan(ctx, sourceID, request)
		}
	case "request_workflow":
		var request packagesource.PlanRequest
		request, err = packagePlanRequest(call.Arguments)
		if err == nil {
			value, err = service.RequestWorkflow(ctx, sourceID, packagesource.WorkflowRequest{Package: request.Package, Operation: request.Operation, Correlation: correlation.CognitiveRunID + ":" + call.ID})
		}
	case "workflow_status":
		value, err = service.WorkflowStatus(ctx, sourceID, packageStringArgument(call.Arguments, "workflow_id"))
	case "cancel_workflow":
		value, err = service.CancelWorkflow(ctx, sourceID, packageStringArgument(call.Arguments, "workflow_id"))
	case "execute_plan":
		report, executeErr := service.ExecutePlan(ctx, sourceID, packageStringArgument(call.Arguments, "plan_reference"))
		executionReport, value, err = &report, packageExecutionValue(report), executeErr
	case "execute_workflow":
		report, executeErr := service.ExecuteWorkflow(ctx, sourceID, packageStringArgument(call.Arguments, "workflow_id"))
		executionReport, value, err = &report, packageExecutionValue(report), executeErr
	case "proposals":
		proposals := service.Proposals()
		if sourceID != "" {
			filtered := proposals[:0]
			for _, proposal := range proposals {
				if proposal.Proposal.Plan.SourceID == sourceID {
					filtered = append(filtered, proposal)
				}
			}
			proposals = filtered
		}
		value = map[string]any{"proposals": proposals, "proposal_count": len(proposals)}
	case "accept_proposal":
		report, executeErr := service.Accept(ctx, sourceID, packageStringArgument(call.Arguments, "proposal_id"))
		executionReport, value, err = &report, packageExecutionValue(report), executeErr
	case "reject_proposal":
		err = service.Reject(ctx, sourceID, packageStringArgument(call.Arguments, "proposal_id"), packageStringArgument(call.Arguments, "reason"))
		value = map[string]any{"rejected": err == nil}
	default:
		return failureResult(call.ID, "unknown_operation", "unknown Package Source operation")
	}
	if err != nil {
		result := packageSourceFailure(call.ID, err)
		if executionReport != nil {
			result.Result = map[string]any{"package_source": value, "authority": "installation_does_not_grant_execution_authority"}
		}
		return result
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"package_source": value, "authority": "installation_does_not_grant_execution_authority"}}
}

func packageExecutionValue(report packagesource.ExecutionReport) map[string]any {
	return map[string]any{"execution_report": report, "completed": report.Completed, "partial": report.Partial, "items": report.Items}
}

func packagePlanRequest(arguments map[string]any) (packagesource.PlanRequest, error) {
	reference := packagesource.Reference{SourceID: packageStringArgument(arguments, "source_id"), ID: packageStringArgument(arguments, "package_id"), Version: packageStringArgument(arguments, "version")}
	operation := packageStringArgument(arguments, "operation")
	if !reference.Valid() || operation != "install" && operation != "update" {
		return packagesource.PlanRequest{}, packagesource.ErrInvalid
	}
	return packagesource.PlanRequest{Package: reference, Operation: operation}, nil
}

func packageStringArgument(arguments map[string]any, key string) string {
	value, _ := arguments[key].(string)
	return strings.TrimSpace(value)
}

func packageSourceFailure(callID string, err error) inference.ToolResult {
	code := "package_source_failed"
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = "package_source_cancelled"
	case errors.Is(err, packagesource.ErrNotFound):
		code = "package_not_found"
	case errors.Is(err, packagesource.ErrConflict):
		code = "package_conflict"
	case errors.Is(err, packagesource.ErrBounds):
		code = "package_bounds_exceeded"
	case errors.Is(err, packagesource.ErrNotReady):
		code = "package_workflow_not_ready"
	case errors.Is(err, packagesource.ErrInvalid):
		code = "invalid_arguments"
	}
	return failureResult(callID, code, err.Error())
}
