// Package contextbuilder assembles disposable, bounded model context from an
// authorized context source. It does not own source records or continuity-
// bearing Doll state.
package contextbuilder

import (
	"context"
	"errors"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/Session"
)

type Role string
type TrustLevel string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"

	TrustObservedSession TrustLevel = "observed_session_content"
	TrustCanonicalState  TrustLevel = "canonical_core_state"
	TrustCoreEvidence    TrustLevel = "core_observed_evidence"
	TrustCognitiveWork   TrustLevel = "cognitive_working_record"
	TrustCoreExecution   TrustLevel = "core_execution_result"

	OmittedBudget         = "token_budget"
	OmittedIncompleteTurn = "incomplete_turn"
)

var (
	ErrInvalidRequest               = errors.New("context builder: invalid request")
	ErrRequiredContextExceedsBudget = errors.New("context builder: required context exceeds token budget")
	ErrInvalidSource                = errors.New("context builder: invalid source")
	ErrSourceNotFound               = errors.New("context builder: source not found")
	ErrSourceUnauthorized           = errors.New("context builder: source unauthorized")
	ErrSourceUnsupported            = errors.New("context builder: source unsupported")
	ErrSourceIsolation              = errors.New("context builder: source isolation violation")
)

type SourceKind string

const (
	SourceInteractionSession SourceKind = "interaction_session"
	SourceCognitionRun       SourceKind = "cognition_run"
)

// ContextSource identifies an authorized record scope. It is an identity
// reference, not authority by itself; SourceResolver performs access checks.
type ContextSource struct {
	Kind SourceKind `json:"kind"`
	ID   string     `json:"id"`
}

// ContextRecord is a source-neutral ordered input record. Source tagging lets
// Service reject resolver output that crosses source boundaries.
type ContextRecord struct {
	ID                  string        `json:"record_id"`
	Source              ContextSource `json:"source"`
	Sequence            int           `json:"sequence"`
	Role                Role          `json:"role"`
	Content             string        `json:"content"`
	Provenance          string        `json:"provenance,omitempty"`
	TrustLevel          TrustLevel    `json:"trust_level,omitempty"`
	ToolCallID          string        `json:"tool_call_id,omitempty"`
	PermissionRequestID string        `json:"permission_request_id,omitempty"`
	Required            bool          `json:"required,omitempty"`
	// WindowGroup makes records an atomic window-selection unit. Empty means
	// the record is independently selectable.
	WindowGroup string `json:"window_group,omitempty"`
	// OmitReason makes malformed or incomplete source records unavailable to
	// the model while retaining explicit omission metadata.
	OmitReason string    `json:"omit_reason,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type ResolvedSource struct {
	Source  ContextSource
	Records []ContextRecord
}

// SourceResolver validates source identity and caller access before returning
// isolated records. A source reference never grants authority on its own.
type SourceResolver interface {
	Resolve(context.Context, ContextSource) (ResolvedSource, error)
}

// Message is provider-neutral, model-ready text context.
type Message struct {
	Role       Role       `json:"role"`
	Content    string     `json:"content"`
	Provenance string     `json:"provenance,omitempty"`
	TrustLevel TrustLevel `json:"trust_level,omitempty"`
}

// HistoryMessage is one durable conversation record owned by an Interaction
// Session. Sequence, rather than timestamps or row order, defines ordering.
type HistoryMessage struct {
	ID                  string         `json:"message_id"`
	SessionID           session.ID     `json:"session_id"`
	TurnID              session.TurnID `json:"turn_id,omitempty"`
	Sequence            int            `json:"sequence"`
	Role                Role           `json:"role"`
	Content             string         `json:"content"`
	Provenance          string         `json:"provenance,omitempty"`
	TrustLevel          TrustLevel     `json:"trust_level,omitempty"`
	ToolCallID          string         `json:"tool_call_id,omitempty"`
	PermissionRequestID string         `json:"permission_request_id,omitempty"`
	CreatedAt           time.Time      `json:"created_at"`
}

type NewHistoryMessage struct {
	TurnID              session.TurnID
	Role                Role
	Content             string
	Provenance          string
	TrustLevel          TrustLevel
	ToolCallID          string
	PermissionRequestID string
}

// HistoryStore is implemented by Core's existing persistence store. Appends
// mutate durable history; Build only uses ListSessionMessages.
type HistoryStore interface {
	AppendSessionMessages(context.Context, session.ID, []NewHistoryMessage) ([]HistoryMessage, error)
	ListSessionMessages(context.Context, session.ID) ([]HistoryMessage, error)
}

type TokenEstimator interface {
	EstimateTokens(Message) int
}

// WindowPolicy selects a bounded working set from ordered resolved records.
// Implementations must preserve required items and return selected items in
// chronological order. Selection is derived for every Build and is not state.
type WindowPolicy interface {
	Select(WindowRequest) (Window, error)
}

type WindowItem struct {
	Record          ContextRecord
	EstimatedTokens int
	Required        bool
	Compacted       bool
	SourceRecords   []RecordReference
}

type WindowRequest struct {
	Source      ContextSource
	Items       []WindowItem
	TokenBudget int
}

type Window struct {
	Items           []WindowItem
	OmittedMessages []OmittedMessage
	EstimatedTokens int
	StartSequence   *int
	EndSequence     *int
}

type Builder interface {
	Build(context.Context, Request) (Result, error)
}

type SourceBuilder interface {
	Builder
	BuildSource(context.Context, SourceRequest) (Result, error)
}

type Request struct {
	SessionID          session.ID
	TokenBudget        int
	SystemInstructions []string
	RequiredMessages   []Message
	TransientMessages  []TransientMessage
}

type SourceRequest struct {
	Source             ContextSource
	TokenBudget        int
	SystemInstructions []string
	RequiredMessages   []Message
	TransientMessages  []TransientMessage
}

// TransientMessage participates in the existing sliding window without
// becoming part of the resolved durable source. It is emitted after required
// tail messages and is useful for execution-local correlated exchanges.
type TransientMessage struct {
	ID          string
	Message     Message
	Required    bool
	WindowGroup string
}

type OmittedMessage struct {
	ID              string `json:"message_id"`
	Sequence        int    `json:"sequence"`
	EstimatedTokens int    `json:"estimated_tokens"`
	Reason          string `json:"reason"`
	Provenance      string `json:"provenance,omitempty"`
	CompactedInto   string `json:"compacted_into,omitempty"`
}

type RecordReference struct {
	ID                  string     `json:"record_id"`
	Sequence            int        `json:"sequence"`
	Provenance          string     `json:"provenance,omitempty"`
	TrustLevel          TrustLevel `json:"trust_level,omitempty"`
	ToolCallID          string     `json:"tool_call_id,omitempty"`
	PermissionRequestID string     `json:"permission_request_id,omitempty"`
}

type CompactionRecord struct {
	ID            string            `json:"record_id"`
	Reason        string            `json:"reason"`
	SourceRecords []RecordReference `json:"source_records"`
}

type Metadata struct {
	TokenBudget             int                `json:"token_budget"`
	EstimatedTokens         int                `json:"estimated_tokens"`
	HistoryMessages         int                `json:"history_messages"`
	HistoryStartSequence    *int               `json:"history_start_sequence,omitempty"`
	HistoryEndSequence      *int               `json:"history_end_sequence,omitempty"`
	WindowStartSequence     *int               `json:"window_start_sequence,omitempty"`
	WindowEndSequence       *int               `json:"window_end_sequence,omitempty"`
	IncludedHistoryMessages int                `json:"included_history_messages"`
	OmittedHistoryMessages  int                `json:"omitted_history_messages"`
	IncludedMessageIDs      []string           `json:"included_message_ids,omitempty"`
	OmittedMessages         []OmittedMessage   `json:"omitted_messages,omitempty"`
	Compactions             []CompactionRecord `json:"compactions,omitempty"`
	Strategy                string             `json:"strategy,omitempty"`
}

type Result struct {
	SessionID session.ID `json:"session_id"`
	Messages  []Message  `json:"messages"`
	Metadata  Metadata   `json:"metadata"`
}
