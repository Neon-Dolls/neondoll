package dollmind

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	"github.com/Neon-Dolls/neondoll/Core/Body"
	"github.com/Neon-Dolls/neondoll/Core/BodyResolver"
	"github.com/Neon-Dolls/neondoll/Core/CognitiveExecution"
	"github.com/Neon-Dolls/neondoll/Core/Communication"
	"github.com/Neon-Dolls/neondoll/Core/Inference"
	"github.com/Neon-Dolls/neondoll/Core/Memory"
	"github.com/Neon-Dolls/neondoll/Core/PackageSource"
	"github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/Neon-Dolls/neondoll/Core/PermissionRequest"
	"github.com/Neon-Dolls/neondoll/Core/Pulse"
	selfstate "github.com/Neon-Dolls/neondoll/Core/Self"
	"github.com/Neon-Dolls/neondoll/Core/Session"
	"github.com/Neon-Dolls/neondoll/Core/SessionEvent"
	"github.com/Neon-Dolls/neondoll/Core/Skill"
)

// ToolExecutor is the single cognitive tool execution path. It performs the
// action-wide authority check, resolves trusted Registry Bodies, and delegates
// every concrete attempt to BodyResolver.Coordinator and therefore Body.Guard.
type ToolExecutor struct {
	registry            *body.Registry
	actionPolicy        actionpolicy.Policy
	coordinator         *bodyresolver.Coordinator
	dollID              string
	preferences         map[body.BodyID]int
	ownerPolicy         bodyresolver.OwnerPolicy
	requests            *permissionrequest.Manager
	approvalTTL         time.Duration
	notifier            PermissionResolutionNotifier
	communication       communication.Sender
	memory              memory.Provider
	self                *selfstate.Manager
	peers               *peer.Service
	skills              skill.Catalog
	packageSources      packageSourceService
	recoveryMu          sync.Mutex
	recoveryInitialized bool
	reflectionRecorder  interface {
		RecordReflectiveEvidence(pulse.ReflectiveEvidence) error
	}
	reflectionError     func(error)
	reflectionRequester interface {
		EnterReflection(context.Context, ReflectionSignal) (*ReflectionOutcome, error)
	}
}

type PermissionResolutionNotifier interface {
	NotifyPermissionResolution(context.Context, string, *permissionrequest.Request, permissionrequest.ContinuationOutcome) error
}

type ToolExecutorOption func(*ToolExecutor)

func WithBodyPreferences(preferences map[body.BodyID]int) ToolExecutorOption {
	return func(executor *ToolExecutor) {
		executor.preferences = make(map[body.BodyID]int, len(preferences))
		for bodyID, preference := range preferences {
			executor.preferences[bodyID] = preference
		}
	}
}

func WithBodyOwnerPolicy(policy bodyresolver.OwnerPolicy) ToolExecutorOption {
	return func(executor *ToolExecutor) { executor.ownerPolicy = policy }
}

func WithPermissionRequests(requests *permissionrequest.Manager, ttl time.Duration) ToolExecutorOption {
	return func(executor *ToolExecutor) {
		executor.requests = requests
		executor.approvalTTL = ttl
	}
}

// WithMemoryProvider exposes provider-neutral, model-directed Recall and
// Remember operations through the shared cognitive tool loop.
func WithMemoryProvider(provider memory.Provider) ToolExecutorOption {
	return func(executor *ToolExecutor) { executor.memory = provider }
}

// WithSelfManager exposes the Core-owned, revision-checked developing Self
// operation through the existing authorized cognitive tool path.
func WithSelfManager(manager *selfstate.Manager) ToolExecutorOption {
	return func(executor *ToolExecutor) { executor.self = manager }
}

// WithPeerRelationships exposes canonical Peer recognition and Doll-authored
// relationship operations through cognition. It confers no authority.
func WithPeerRelationships(service *peer.Service) ToolExecutorOption {
	return func(executor *ToolExecutor) { executor.peers = service }
}

// WithSkillCatalog exposes compact discovery and selective instruction loading
// through the shared authorized cognitive tool path.
func WithSkillCatalog(catalog skill.Catalog) ToolExecutorOption {
	return func(executor *ToolExecutor) { executor.skills = catalog }
}

// WithPackageSources exposes the configured source registry and installation
// lifecycle through the same authorized cognitive tool path as other actions.
func WithPackageSources(service *packagesource.Service) ToolExecutorOption {
	return func(executor *ToolExecutor) { executor.packageSources = service }
}

func (executor *ToolExecutor) SetPermissionResolutionNotifier(notifier PermissionResolutionNotifier) {
	executor.notifier = notifier
}

// SetCommunicationSender installs Core's durable, transport-neutral outbound
// Session event boundary. Production sets it after the Gateway runtime exists.
func (executor *ToolExecutor) SetCommunicationSender(sender communication.Sender) {
	executor.communication = sender
}

func (executor *ToolExecutor) SetReflectionRecorder(recorder interface {
	RecordReflectiveEvidence(pulse.ReflectiveEvidence) error
}, report func(error)) {
	executor.reflectionRecorder, executor.reflectionError = recorder, report
}

func (executor *ToolExecutor) SetReflectionRequester(requester interface {
	EnterReflection(context.Context, ReflectionSignal) (*ReflectionOutcome, error)
}) {
	executor.reflectionRequester = requester
}

func (executor *ToolExecutor) settleReflectiveEvidence(settlements []pulse.EvidenceSettlement) error {
	if recorder, ok := executor.reflectionRecorder.(interface {
		SettleReflectiveEvidence([]pulse.EvidenceSettlement) error
	}); ok {
		return recorder.SettleReflectiveEvidence(settlements)
	}
	return nil
}

func (executor *ToolExecutor) reflectiveEvidence() []pulse.ReflectiveEvidence {
	if recorder, ok := executor.reflectionRecorder.(interface {
		ReflectiveEvidence() []pulse.ReflectiveEvidence
	}); ok {
		return recorder.ReflectiveEvidence()
	}
	return nil
}

func (executor *ToolExecutor) intentionAwaitingPermission(ctx context.Context, intentionID string, exclude permissionrequest.ID) (bool, error) {
	if executor == nil || executor.requests == nil {
		return false, nil
	}
	return executor.requests.HasUnresolvedIntention(ctx, intentionID, exclude)
}

// NewToolExecutor composes existing Core authority, Registry, resolver, and
// Guard boundaries. actionPolicy evaluates the Body-independent action;
// Guard independently authorizes every selected Body execution.
func NewToolExecutor(registry *body.Registry, guard *body.Guard, actionPolicy actionpolicy.Policy, dollID string, options ...ToolExecutorOption) *ToolExecutor {
	coordinator, _ := bodyresolver.NewCoordinator(guard)
	executor := &ToolExecutor{registry: registry, actionPolicy: actionPolicy, coordinator: coordinator, dollID: dollID}
	for _, option := range options {
		option(executor)
	}
	return executor
}

// Tools projects each currently available semantic capability/operation once.
// Body selection stays internal; provider-visible names never encode identity.
func (executor *ToolExecutor) Tools() []inference.Tool {
	if executor.registry == nil && executor.communication == nil && executor.memory == nil && executor.self == nil && executor.peers == nil && executor.skills == nil && executor.packageSources == nil && executor.reflectionRequester == nil {
		return nil
	}
	var bodies []body.Body
	if executor.registry != nil {
		bodies = executor.registry.All()
	}
	sort.Slice(bodies, func(i, j int) bool { return bodies[i].ID() < bodies[j].ID() })
	byName := make(map[string]inference.Tool)
	for _, candidate := range bodies {
		for _, tool := range inference.ProjectToolsFromCapabilities(candidate, candidate.ID()) {
			tool.TargetBodyID = ""
			if _, exists := byName[tool.Name]; !exists {
				byName[tool.Name] = tool
			}
		}
	}
	tools := make([]inference.Tool, 0, len(byName))
	for _, tool := range byName {
		tools = append(tools, tool)
	}
	if executor.communication != nil {
		tools = append(tools, communicationTool(), communicationPeersTool())
	}
	if executor.memory != nil {
		tools = append(tools, memoryRecallTool(), memoryRememberTool())
	}
	if executor.self != nil {
		tools = append(tools, selfReadTool(), selfRevisionTool())
	}
	if executor.peers != nil {
		tools = append(tools, peerListTool(), peerReadTool(), peerRecognizeTool(), peerReviseTool(), peerEndTool(), peerPrimaryTool(), peerRequestPrimaryReleaseTool(), peerEnrollCredentialTool(), peerRevokeCredentialTool(), peerPrimaryDecisionTool(), peerAffirmPrimaryTool(), peerAuthorityDecisionTool(), peerDelegateAuthorityTool(), peerRevokeDelegationTool(), peerPendingAuthorityTool(), peerResolveAuthorityTool())
	}
	if executor.skills != nil {
		tools = append(tools, skillListTool(), skillReadTool())
		if executor.reflectionRecorder != nil {
			tools = append(tools, skillSelectionTool())
		}
		if _, mutable := executor.skills.(skill.Manager); mutable {
			tools = append(tools, skillAuthorTool(), skillReviseTool(), skillRetireTool())
		}
	}
	if executor.packageSources != nil {
		tools = append(tools, packageSourceTools()...)
	}
	if executor.reflectionRequester != nil {
		tools = append(tools, reflectionRequestTool())
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}

// ExecuteCall authorizes an action before discovery, resolves candidates from
// trusted Registry state, then executes resolver ordering through Guard.
func (executor *ToolExecutor) ExecuteCall(ctx context.Context, call inference.ToolCall, tool *inference.Tool) inference.ToolResult {
	result := executor.executeCall(ctx, cognitiveexecution.ToolCorrelation{}, call, tool, nil)
	executor.recordReflectiveOutcome(cognitiveexecution.ToolCorrelation{}, call, tool, result)
	return result
}

func (executor *ToolExecutor) ExecuteCorrelatedCall(ctx context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, tool *inference.Tool) inference.ToolResult {
	result := executor.executeCall(ctx, correlation, call, tool, nil)
	executor.recordReflectiveOutcome(correlation, call, tool, result)
	return result
}

func (executor *ToolExecutor) recordReflectiveOutcome(correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, tool *inference.Tool, result inference.ToolResult) {
	if executor == nil || executor.reflectionRecorder == nil || tool == nil {
		return
	}
	if correlation.Purpose == inference.PurposeReflect {
		return
	}
	if result.Status == inference.ToolResultSuccess && ((tool.CapabilityID == skillCapability && (tool.OperationID == skillOperationList || tool.OperationID == skillOperationRead || tool.OperationID == skillOperationRecordSelection)) || (tool.CapabilityID == memoryCapability && tool.OperationID == memoryOperationRecall) || (tool.CapabilityID == peerCapability && (tool.OperationID == peerOperationList || tool.OperationID == peerOperationRead)) || tool.CapabilityID == cognitionCapability) {
		return
	}
	identity := correlation.CognitiveRunID
	if identity == "" {
		identity = string(correlation.TurnID)
	}
	if identity == "" || call.ID == "" {
		return
	}
	weight, kind := 0.08, "tool_success"
	if result.Status == inference.ToolResultFailure {
		weight, kind = 0.35, "tool_failure"
	}
	summary := fmt.Sprintf("%s %s", call.Name, result.Status)
	if result.Error != nil {
		summary += ": " + result.Error.Code + " — " + result.Error.Message
	}
	if len(summary) > pulse.MaxReflectiveEvidenceSummary {
		summary = summary[:pulse.MaxReflectiveEvidenceSummary]
	}
	evidence := pulse.ReflectiveEvidence{ID: identity + ":" + call.ID, Kind: kind, Summary: summary, OccurredAt: correlation.OperationStartedAt, Weight: weight}
	if evidence.OccurredAt.IsZero() {
		evidence.OccurredAt = time.Now().UTC()
	}
	if err := executor.reflectionRecorder.RecordReflectiveEvidence(evidence); err != nil && executor.reflectionError != nil {
		executor.reflectionError(err)
	}
}

type continuationApproval struct {
	requests    *permissionrequest.Manager
	requestID   permissionrequest.ID
	consumption *peer.ApprovalConsumption
	reusable    bool
	committed   bool
	err         error
}

func (approval *continuationApproval) commit(ctx context.Context) error {
	if approval == nil || approval.committed {
		return nil
	}
	if approval.reusable {
		approval.err = approval.requests.CommitReusableContinuationDispatch(ctx, approval.requestID)
	} else {
		approval.consumption, approval.err = approval.requests.CommitContinuationDispatch(ctx, approval.requestID)
	}
	approval.committed = approval.err == nil
	return approval.err
}

func (executor *ToolExecutor) executeCall(ctx context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, tool *inference.Tool, approval *continuationApproval) inference.ToolResult {
	if tool == nil {
		return failureResult(call.ID, "unknown_tool", "tool definition not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return failureResult(call.ID, "cancelled", err.Error())
	}
	if executor.actionPolicy == nil || executor.dollID == "" {
		return failureResult(call.ID, "invalid_configuration", "tool execution boundaries are unavailable")
	}

	decision := executor.actionPolicy.Evaluate(actionpolicy.Request{
		Doll: executor.dollID, Capability: tool.CapabilityID, Operation: tool.OperationID, Arguments: call.Arguments,
	})
	if decision.Decision == actionpolicy.DecisionDeny {
		return failureResult(call.ID, "action_denied", decision.Message)
	}
	scope, scopeErr := authorityScope(tool, call.Arguments)
	if scopeErr != nil {
		return failureResult(call.ID, "invalid_arguments", scopeErr.Error())
	}
	authority := peer.AuthorityResult{Effect: peer.EffectiveAllow, DefaultAutonomy: true}
	// Canonical interpersonal authority is reconciled at the existing
	// pre-dispatch policy boundary. It cannot bypass configured Core policy,
	// approval gates, Body Guard, or external authorization.
	if executor.peers != nil && !peer.IsReservedAuthorityManagementScope(scope) {
		var authorityErr error
		bypassOnce := approval != nil && !approval.reusable
		authority, authorityErr = executor.peers.ReconcileCurrent(ctx, peer.AuthorityQuery{Subject: peer.AuthoritySubject{DollID: executor.dollID}, Action: scope, RequireExplicitApproval: decision.Decision == actionpolicy.DecisionRequireApproval && !bypassOnce})
		if authorityErr != nil {
			return failureResult(call.ID, "authority_unavailable", authorityErr.Error())
		}
		if authority.Effect == peer.EffectiveProhibit {
			return failureResult(call.ID, "action_denied", "prohibited by Primary Peer authority decision "+authority.BasisDecisionID)
		}
		if authority.Effect == peer.EffectivePendingVerification {
			return failureResult(call.ID, "authority_pending_verification", "an imported prohibition for this exact action requires destination verification")
		}
	}
	switch decision.Decision {
	case actionpolicy.DecisionAllow:
	case actionpolicy.DecisionDeny:
		return failureResult(call.ID, "action_denied", decision.Message)
	case actionpolicy.DecisionRequireApproval:
		bypassOnce := approval != nil && !approval.reusable
		if !bypassOnce && (authority.Effect != peer.EffectiveAllow || authority.DefaultAutonomy) {
			if approval != nil {
				return failureResult(call.ID, "reusable_approval_unavailable", "the reusable approval is expired, revoked, or no longer applicable")
			}
			if len(cognitiveexecution.SensitiveToolValues(call, tool)) > 0 {
				return failureResult(call.ID, "approval_unavailable_for_secret", "credential-bearing operations cannot be serialized into approval requests")
			}
			return executor.requestApproval(ctx, correlation, call, tool, decision)
		}
	default:
		return failureResult(call.ID, "invalid_configuration", "action policy returned an invalid decision")
	}
	if approval != nil && executor.isBuiltinTool(tool) {
		if err := approval.commit(ctx); err != nil {
			return failureResult(call.ID, "approval_commit_failed", err.Error())
		}
	}
	if tool.CapabilityID == communication.Capability {
		switch tool.OperationID {
		case communication.OperationSendText:
			return executor.sendCommunication(ctx, correlation, call)
		case communication.OperationListPeers:
			return executor.listCommunicationPeers(ctx, call)
		}
	}
	if tool.CapabilityID == memoryCapability {
		switch tool.OperationID {
		case memoryOperationRecall:
			return executor.recallMemory(ctx, call)
		case memoryOperationRemember:
			return executor.rememberMemory(ctx, correlation, call)
		}
	}
	if tool.CapabilityID == selfCapability {
		switch tool.OperationID {
		case selfOperationRead:
			return executor.readSelf(ctx, call)
		case selfOperationRevise:
			return executor.reviseSelf(ctx, call)
		}
	}
	if tool.CapabilityID == peerCapability {
		return executor.executePeerTool(ctx, correlation, call, tool.OperationID)
	}
	if tool.CapabilityID == skillCapability {
		switch tool.OperationID {
		case skillOperationList:
			return executor.listSkills(ctx, call)
		case skillOperationRead:
			return executor.readSkill(ctx, call)
		case skillOperationAuthor:
			return executor.authorSkill(ctx, call)
		case skillOperationRevise:
			return executor.reviseSkill(ctx, call)
		case skillOperationRetire:
			return executor.retireSkill(ctx, call)
		case skillOperationRecordSelection:
			return executor.recordSkillSelection(correlation, call)
		}
	}
	if tool.CapabilityID == packageSourceCapability {
		return executor.executePackageSourceTool(ctx, correlation, call, tool.OperationID)
	}
	if tool.CapabilityID == cognitionCapability && tool.OperationID == cognitionOperationReflect {
		return executor.requestReflection(ctx, correlation, call)
	}
	if executor.registry == nil || executor.coordinator == nil {
		return failureResult(call.ID, "invalid_configuration", "Body execution boundaries are unavailable")
	}

	constraints := bodyresolver.TaskConstraints{}
	if tool.TargetBodyID != "" {
		constraints.AllowedBodyIDs = []body.BodyID{body.BodyID(tool.TargetBodyID)}
	}
	resolved, resolveErr := bodyresolver.Resolve(bodyresolver.ActionRequirement{
		Capability: tool.CapabilityID,
		Operation:  tool.OperationID,
	}, constraints, executor.ownerPolicy, executor.registryCandidates())
	rejections := toolCandidateRejections(resolved.Rejected)
	if resolveErr != nil {
		result := failureResult(call.ID, "no_eligible_body", resolveErr.Error())
		result.CandidateRejections = rejections
		return result
	}

	outcome, executionErr := executor.coordinator.Execute(ctx, resolved, bodyresolver.ExecutionRequest{
		ExecutionID: "tool_" + call.ID,
		Doll:        executor.dollID,
		Arguments:   call.Arguments,
		BeforeFirstInvoke: func() error {
			if approval == nil {
				return nil
			}
			return approval.commit(ctx)
		},
	})
	return toolOutcome(call.ID, outcome, rejections, executionErr)
}

func authorityScope(tool *inference.Tool, arguments map[string]any) (peer.ActionScope, error) {
	return peer.CanonicalActionScope(tool.CapabilityID, tool.OperationID, arguments)
}

func (executor *ToolExecutor) isBuiltinTool(tool *inference.Tool) bool {
	if tool == nil {
		return false
	}
	switch tool.CapabilityID {
	case communication.Capability, memoryCapability, selfCapability, peerCapability, skillCapability, packageSourceCapability, cognitionCapability:
		return true
	default:
		return false
	}
}

func communicationPeersTool() inference.Tool {
	return inference.Tool{Name: communication.Capability + inference.ToolNameDelimiter + communication.OperationListPeers,
		Description:  "List trusted Core principals known to the Doll, their authority classification, identity platforms, and whether an eligible active Gateway Session can carry a message.",
		CapabilityID: communication.Capability, OperationID: communication.OperationListPeers,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}
}

func (executor *ToolExecutor) listCommunicationPeers(ctx context.Context, call inference.ToolCall) inference.ToolResult {
	if executor.communication == nil {
		return failureResult(call.ID, "communication_unavailable", "communication service is unavailable")
	}
	peers, err := executor.communication.ListPeers(ctx)
	if err != nil {
		return failureResult(call.ID, "peer_discovery_failed", err.Error())
	}
	return inference.ToolResult{ToolCallID: call.ID, Status: inference.ToolResultSuccess, Result: map[string]any{"peers": peers, "peer_count": len(peers)}}
}

func communicationTool() inference.Tool {
	return inference.Tool{Name: communication.Capability + inference.ToolNameDelimiter + communication.OperationSendText,
		Description:  "Send a text message to a known Core principal through their existing active Gateway conversation.",
		CapabilityID: communication.Capability, OperationID: communication.OperationSendText,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"recipient_principal_id": map[string]any{"type": "string"}, "text": map[string]any{"type": "string"},
		}, "required": []string{"recipient_principal_id", "text"}},
	}
}

func (executor *ToolExecutor) sendCommunication(ctx context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall) inference.ToolResult {
	if executor.communication == nil {
		return failureResult(call.ID, "communication_unavailable", "communication service is unavailable")
	}
	recipient, text, parseErr := parseSendTextArguments(call.Arguments)
	if parseErr != nil {
		return failureResult(call.ID, "invalid_arguments", parseErr.Error())
	}
	result, err := executor.communication.SendText(ctx, communication.SendTextRequest{RecipientPrincipalID: recipient, Text: text, Correlation: communication.Correlation{
		SessionID: string(correlation.SessionID), TurnID: string(correlation.TurnID), ToolCallID: call.ID,
		CognitiveRunID: correlation.CognitiveRunID, IntentionID: correlation.IntentionID,
	}})
	toolResult := inference.ToolResult{ToolCallID: call.ID, ExecutionID: result.DeliveryID}
	if err == nil && result.Status == sessionevent.DeliveryAccepted {
		toolResult.Status = inference.ToolResultSuccess
		toolResult.Result = map[string]any{"delivery_id": result.DeliveryID, "session_id": string(result.SessionID), "delivery_status": string(result.Status)}
		return toolResult
	}
	code, message := "delivery_failed", "message delivery failed"
	if result.Status == sessionevent.DeliveryPending {
		code, message = "delivery_pending", "message is durably queued and awaiting Gateway delivery"
		toolResult.Result = map[string]any{"delivery_id": result.DeliveryID, "delivery_status": string(sessionevent.DeliveryPending),
			"durably_queued": true, "retry_owner": "core_session_event_replay", "resend_required": false}
	} else if errors.Is(err, communication.ErrUnknownRecipient) {
		code, message = "unknown_recipient", "recipient is not known to Core"
	} else if errors.Is(err, communication.ErrRecipientUnavailable) || errors.Is(err, sessionevent.ErrRecipientUnavailable) {
		code, message = "recipient_unavailable", "recipient has no active Gateway conversation"
	} else if err != nil {
		message = err.Error()
	}
	toolResult.Status = inference.ToolResultFailure
	toolResult.Error = &inference.ToolError{Code: code, Message: message}
	return toolResult
}

func parseSendTextArguments(arguments map[string]any) (string, string, error) {
	recipient, recipientOK := arguments["recipient_principal_id"].(string)
	text, textOK := arguments["text"].(string)
	recipient = strings.TrimSpace(recipient)
	if !recipientOK || !textOK || recipient == "" || strings.TrimSpace(text) == "" {
		return "", "", errors.New("recipient_principal_id and text are required")
	}
	return recipient, text, nil
}

func (executor *ToolExecutor) requestApproval(ctx context.Context, correlation cognitiveexecution.ToolCorrelation, call inference.ToolCall, tool *inference.Tool, decision actionpolicy.Result) inference.ToolResult {
	authorityID := ""
	if executor.peers != nil {
		if primary, err := executor.peers.Primary(ctx); err == nil {
			authorityID = string(primary.PeerID)
		}
	}
	if executor.requests == nil || authorityID == "" {
		return failureResult(call.ID, "approval_required", decision.Message)
	}
	arguments, err := json.Marshal(call.Arguments)
	if err != nil {
		return failureResult(call.ID, "invalid_arguments", "tool arguments cannot be recorded for approval")
	}
	ttl := executor.approvalTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	question := strings.TrimSpace(decision.Message)
	if question == "" {
		question = "May I execute " + tool.CapabilityID + "/" + tool.OperationID + "?"
	}
	request, err := executor.requests.Create(ctx, permissionrequest.CreateRequest{
		DollID: executor.dollID, RecipientPeerID: authorityID, Origin: permissionrequest.OriginPolicyRequired,
		Action: tool.Name, Question: question, Capability: tool.CapabilityID, Operation: tool.OperationID,
		Arguments: arguments, ExpiresAt: time.Now().Add(ttl),
		Correlation: permissionrequest.Correlation{CognitiveRunID: correlation.CognitiveRunID, SessionID: string(correlation.SessionID), TurnID: string(correlation.TurnID), ToolCallID: call.ID, IntentionID: correlation.IntentionID},
	})
	if err != nil {
		return failureResult(call.ID, "approval_request_failed", err.Error())
	}
	result := failureResult(call.ID, "approval_required", question)
	result.Error.PermissionRequestID = string(request.ID)
	return result
}

// HandlePermissionResolution is the durable continuation boundary invoked by
// authenticated Primary Peer decisions. The claim is persisted before dispatch, so
// replayed decisions and restarts cannot execute the action twice.
func (executor *ToolExecutor) HandlePermissionResolution(ctx context.Context, request *permissionrequest.Request) error {
	if request == nil || executor.requests == nil {
		return permissionrequest.ErrInvalidRequest
	}
	if request.Status != permissionrequest.StatusApproved && request.Status != permissionrequest.StatusDenied {
		return permissionrequest.ErrInvalidTransition
	}
	claimed, err := executor.requests.ClaimContinuation(ctx, request.ID)
	if errors.Is(err, permissionrequest.ErrContinuationClaimed) {
		if claimed != nil && (claimed.ContinuationStatus == permissionrequest.ContinuationSucceeded || claimed.ContinuationStatus == permissionrequest.ContinuationFailed) {
			return executor.notifyCompletedOutcome(ctx, claimed)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if claimed.Status == permissionrequest.StatusDenied {
		outcome := permissionrequest.ContinuationOutcome{Success: false, ErrorCode: "primary_denied", Error: "Primary Peer denied the requested action"}
		completed, completeErr := executor.requests.CompleteContinuation(ctx, claimed.ID, outcome)
		if completeErr != nil {
			return completeErr
		}
		return executor.notifyCompletedOutcome(ctx, completed)
	}
	arguments := make(map[string]any)
	if len(claimed.Arguments) > 0 && json.Unmarshal(claimed.Arguments, &arguments) != nil {
		arguments = nil
	}
	callID := permissionrequest.ExecutionAttemptID(claimed.ID)
	tool := &inference.Tool{Name: claimed.Action, CapabilityID: claimed.Capability, OperationID: claimed.Operation}
	policyDecision := executor.actionPolicy.Evaluate(actionpolicy.Request{Doll: executor.dollID, Capability: tool.CapabilityID, Operation: tool.OperationID, Arguments: arguments})
	if policyDecision.Decision == actionpolicy.DecisionDeny {
		completed, completeErr := executor.requests.CompleteContinuation(ctx, claimed.ID, permissionrequest.ContinuationOutcome{Success: false, ErrorCode: "action_denied", Error: policyDecision.Message})
		if completeErr != nil {
			return completeErr
		}
		return executor.notifyCompletedOutcome(ctx, completed)
	}
	// Resolve Body availability before spending the one-time approval. This is
	// the only retryable claimed state; after the atomic commit below, recovery
	// is deliberately ambiguous and never redispatches.
	if !executor.isBuiltinTool(tool) {
		if executor.registry == nil || executor.coordinator == nil {
			_, releaseErr := executor.requests.ReleaseContinuation(ctx, claimed.ID)
			return releaseErr
		}
		constraints := bodyresolver.TaskConstraints{}
		if tool.TargetBodyID != "" {
			constraints.AllowedBodyIDs = []body.BodyID{body.BodyID(tool.TargetBodyID)}
		}
		_, resolveErr := bodyresolver.Resolve(bodyresolver.ActionRequirement{Capability: tool.CapabilityID, Operation: tool.OperationID}, constraints, executor.ownerPolicy, executor.registryCandidates())
		if resolveErr != nil {
			_, releaseErr := executor.requests.ReleaseContinuation(ctx, claimed.ID)
			return releaseErr
		}
	}
	approval := &continuationApproval{requests: executor.requests, requestID: claimed.ID, reusable: claimed.ApprovalUse == peer.GrantReusable}
	result := executor.executeCall(ctx, cognitiveexecution.ToolCorrelation{
		SessionID: session.ID(claimed.Correlation.SessionID), TurnID: session.TurnID(claimed.Correlation.TurnID), CognitiveRunID: claimed.Correlation.CognitiveRunID, IntentionID: claimed.Correlation.IntentionID,
		OperationStartedAt: claimed.CreatedAt,
	}, inference.ToolCall{ID: callID, Name: tool.Name, Arguments: arguments}, tool, approval)
	if approval.err != nil {
		return executor.handleDispatchCommitFailure(ctx, claimed, approval.err)
	}
	if !approval.committed && result.Error != nil && (result.Error.Code == "no_eligible_body" || result.Error.Code == "unavailable") {
		_, releaseErr := executor.requests.ReleaseContinuation(ctx, claimed.ID)
		return releaseErr
	}
	outcome := permissionrequest.ContinuationOutcome{Success: result.Status == inference.ToolResultSuccess, ExecutionID: result.ExecutionID}
	if result.Result != nil {
		outcome.Output, _ = json.Marshal(result.Result)
	}
	if result.Error != nil {
		outcome.ErrorCode, outcome.Error = result.Error.Code, result.Error.Message
	}
	completed, err := executor.requests.CompleteContinuation(ctx, claimed.ID, outcome)
	if err != nil {
		return err
	}
	return executor.notifyCompletedOutcome(ctx, completed)
}

func (executor *ToolExecutor) handleDispatchCommitFailure(ctx context.Context, claimed *permissionrequest.Request, commitErr error) error {
	if errors.Is(commitErr, peer.ErrStalePrimary) {
		completed, err := executor.requests.CompleteContinuation(ctx, claimed.ID, permissionrequest.ContinuationOutcome{Success: false, ErrorCode: "stale_primary", Error: "the approving Primary Peer is no longer current"})
		if err != nil {
			return err
		}
		// The durable notification remains queued if immediate delivery fails;
		// a stale request must not block later startup replay.
		return executor.notifyCompletedOutcome(ctx, completed)
	}
	current, loadErr := executor.requests.Get(ctx, claimed.ID)
	if loadErr != nil {
		return errors.Join(commitErr, loadErr)
	}
	switch current.ContinuationStatus {
	case permissionrequest.ContinuationClaimed:
		_, releaseErr := executor.requests.ReleaseContinuation(ctx, claimed.ID)
		if releaseErr != nil {
			return errors.Join(commitErr, releaseErr)
		}
		return nil
	case permissionrequest.ContinuationRunning:
		completed, err := executor.requests.CompleteContinuation(ctx, claimed.ID, permissionrequest.ContinuationOutcome{Success: false, ErrorCode: "dispatch_commit_ambiguous", Error: "approval dispatch commit status was uncertain; the action was not retried"})
		if err != nil {
			return errors.Join(commitErr, err)
		}
		return executor.notifyCompletedOutcome(ctx, completed)
	case permissionrequest.ContinuationSucceeded, permissionrequest.ContinuationFailed:
		return executor.notifyCompletedOutcome(ctx, current)
	default:
		return commitErr
	}
}

const permissionNotificationLease = 5 * time.Minute

var errPermissionNotificationRequeued = errors.New("permission outcome notification delivery failed and was durably requeued")

func (executor *ToolExecutor) notifyCompletedOutcome(ctx context.Context, request *permissionrequest.Request) error {
	if executor.notifier == nil {
		return nil
	}
	var outcome permissionrequest.ContinuationOutcome
	if err := json.Unmarshal(request.ContinuationResult, &outcome); err != nil {
		return err
	}
	claimed, err := executor.requests.ClaimOutcomeNotification(ctx, request.ID, permissionNotificationLease)
	if errors.Is(err, permissionrequest.ErrNotificationClaimed) {
		return nil
	}
	if err != nil {
		return err
	}
	err = executor.notifier.NotifyPermissionResolution(ctx, permissionrequest.OutcomeNotificationID(request.ID), claimed, outcome)
	if err != nil {
		if _, releaseErr := executor.requests.ReleaseOutcomeNotification(ctx, request.ID, err.Error()); releaseErr != nil {
			return errors.Join(err, releaseErr)
		}
		return fmt.Errorf("%w: %v", errPermissionNotificationRequeued, err)
	}
	_, err = executor.requests.CompleteOutcomeNotification(ctx, request.ID)
	return err
}

func (executor *ToolExecutor) ResumeReadyPermissions(ctx context.Context) error {
	return executor.ReplayPermissionResolutions(ctx)
}

func (executor *ToolExecutor) ReplayPermissionResolutions(ctx context.Context) error {
	if executor.requests == nil {
		return permissionrequest.ErrInvalidRequest
	}
	if err := executor.initializePermissionRecovery(ctx); err != nil {
		return err
	}
	ready, err := executor.requests.ListReadyContinuations(ctx)
	if err != nil {
		return err
	}
	for _, request := range ready {
		if err := executor.HandlePermissionResolution(ctx, request); err != nil {
			if errors.Is(err, errPermissionNotificationRequeued) {
				continue
			}
			return err
		}
	}
	pending, err := executor.requests.ListOutcomeNotifications(ctx)
	if err != nil {
		return err
	}
	for _, request := range pending {
		if err := executor.notifyCompletedOutcome(ctx, request); err != nil {
			if errors.Is(err, errPermissionNotificationRequeued) {
				continue
			}
			return err
		}
	}
	return nil
}

func (executor *ToolExecutor) initializePermissionRecovery(ctx context.Context) error {
	executor.recoveryMu.Lock()
	defer executor.recoveryMu.Unlock()
	if executor.recoveryInitialized {
		return nil
	}
	if _, err := executor.requests.RecoverInterruptedContinuations(ctx); err != nil {
		return err
	}
	executor.recoveryInitialized = true
	return nil
}

func (executor *ToolExecutor) registryCandidates() []bodyresolver.Candidate {
	bodies := executor.registry.All()
	candidates := make([]bodyresolver.Candidate, 0, len(bodies))
	for _, candidate := range bodies {
		candidates = append(candidates, bodyresolver.Candidate{Body: candidate, Preference: executor.preferences[candidate.ID()]})
	}
	return candidates
}

func toolOutcome(callID string, outcome bodyresolver.ExecutionOutcome, rejections []inference.ToolCandidateRejection, err error) inference.ToolResult {
	attempts := make([]inference.ToolExecutionAttempt, len(outcome.Attempts))
	for index, attempt := range outcome.Attempts {
		attempts[index] = inference.ToolExecutionAttempt{
			BodyID: string(attempt.BodyID), ExecutionID: attempt.ExecutionID,
			Status: string(attempt.Result.Status), ErrorCode: attempt.Result.ErrorCode,
		}
	}
	if err == nil && outcome.Result != nil && outcome.Result.Status == body.StatusSuccess {
		result := successResult(callID, *outcome.Result)
		result.Attempts, result.CandidateRejections = attempts, rejections
		return result
	}
	code := "execution_failed"
	message := "Body execution failed"
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code, message = "cancelled", err.Error()
	case errors.Is(err, bodyresolver.ErrGlobalProhibition):
		code, message = "action_denied", "global authority prohibition"
	case errors.Is(err, bodyresolver.ErrCandidatesExhausted):
		code, message = exhaustedToolError(outcome)
	case err != nil:
		message = err.Error()
	}
	result := failureResult(callID, code, message)
	if outcome.Result != nil {
		result.ExecutionID = outcome.Result.ExecutionID
	}
	result.Attempts, result.CandidateRejections = attempts, rejections
	return result
}

func exhaustedToolError(outcome bodyresolver.ExecutionOutcome) (string, string) {
	if outcome.Result == nil {
		return "candidates_exhausted", bodyresolver.ErrCandidatesExhausted.Error()
	}
	switch outcome.Result.Status {
	case body.StatusDenied:
		return "denied", "authority denied: " + outcome.Result.Error
	case body.StatusUnavailable:
		return "unavailable", "capability unavailable: " + outcome.Result.Error
	case body.StatusFailed:
		return "execution_failed", "Body execution failed: " + outcome.Result.Error
	default:
		return "candidates_exhausted", bodyresolver.ErrCandidatesExhausted.Error()
	}
}

func toolCandidateRejections(rejected []bodyresolver.RejectedCandidate) []inference.ToolCandidateRejection {
	result := make([]inference.ToolCandidateRejection, len(rejected))
	for index, candidate := range rejected {
		reasons := make([]string, len(candidate.Reasons))
		for reasonIndex, reason := range candidate.Reasons {
			reasons[reasonIndex] = string(reason.Code) + ": " + reason.Detail
		}
		result[index] = inference.ToolCandidateRejection{BodyID: string(candidate.BodyID), Reasons: reasons}
	}
	return result
}

func (executor *ToolExecutor) ExecuteSequentially(ctx context.Context, calls []inference.ToolCall, toolMap map[string]*inference.Tool) []inference.ToolResult {
	results := make([]inference.ToolResult, 0, len(calls))
	for _, call := range calls {
		results = append(results, executor.ExecuteCall(ctx, call, toolMap[call.Name]))
	}
	return results
}

func successResult(callID string, result body.ExecutionResult) inference.ToolResult {
	toolResult := inference.ToolResult{ToolCallID: callID, ExecutionID: result.ExecutionID, Status: inference.ToolResultSuccess}
	if result.Output != "" {
		toolResult.Result = map[string]any{"output": result.Output}
	}
	return toolResult
}

func failureResult(callID, code, message string) inference.ToolResult {
	return inference.ToolResult{ToolCallID: callID, Status: inference.ToolResultFailure, Error: &inference.ToolError{Code: code, Message: message}}
}
