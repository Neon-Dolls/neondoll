# Autonomous permission escalation

Core evaluates action-wide policy before Body discovery. `allow` enters the
existing Body Resolver and Guard path, `deny` is terminal, and
`require_approval` creates a durable permission request without dispatching to
any Body. Body-local denial, unavailability, and failure remain eligible for
resolver fallback and never become an action-wide prohibition.

The request records the Doll and canonical recipient Peer IDs, capability, operation,
arguments, tool-call ID, and ephemeral Cognitive Run ID. The original
Cognitive Run is not persisted. Its tool loop receives a correlated
`approval_required` result containing the permission request ID and may finish
normally while the current Primary Peer decides.

An authenticated Primary Peer decision still enters through the existing
PermissionBridge and presented Session. Approval atomically makes the stored
action ready. A continuation claim is persisted before execution; the action
is then re-evaluated against current ActionPolicy and executed through the same
Body Resolver, Guard, and fallback coordinator used by ordinary cognitive tool
calls. Replayed decisions and daemon restart cannot claim the action again.
Denial is also claimed once and never dispatches a Body. The completed outcome
is stored on the permission request before notification. A durable notification
state and lease then hand that outcome to a fresh ephemeral cognition run
so the Doll can incorporate the authoritative decision/result into its next
plan. Failed handoff remains pending and is retried by daemon replay without
re-entering Body execution. The stable notification identity
`permission-outcome:<request-id>` and the original Session, Turn, Cognitive
Run, and tool-call correlations accompany every handoff.

Production uses the active canonical Primary Peer as the permission recipient.
Local administration, Session routing ownership, and configuration possession
do not supply interpersonal decision authority.
It must match the canonical Primary Peer resolved from trusted Gateway identity
so PermissionBridge can select an eligible active participant Session.

## Failure boundary

Core deliberately prefers duplicate prevention over unsafe automatic replay
after an indeterminate process crash. If the process dies after the durable
continuation claim but before its result is stored, the request remains
`running` and is not executed again automatically. Closing that narrow window
requires an execution target with a specified durable idempotency contract;
Core does not invent one or risk repeating a physical action. Ready but
unclaimed approvals are resumed after restart.

Outcome notification is an at-least-once handoff. A crash after the fresh
cognition run succeeds but before Core marks its notification delivered can
cause the same stable notification identity to be handed off again after its
lease expires. There is no persisted Cognitive Run or cross-process inference
transaction with which to promise exactly-once reconsideration. The completed
action itself is never repeated during this recovery.
