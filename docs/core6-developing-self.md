# Core 6 developing Self

> **Milestone status:** M6 provides the production bounded-Self vertical slice:
> durable revision-controlled storage, cognitive inspection/replacement,
> Interaction and L3 Reflection use, and current-revision context loading.

Core treats Soul, Self, and Memory as separate concerns:

- Soul is the Doll's given foundation and is not changed by Self revision.
- Self is the Doll's current, developing understanding of who it is.
- Memory is provider-owned, subjective retained experience and information.

## Contract and persistence

The active Self is one Markdown snapshot with a stable revision ID, a monotonic
revision number, and creation/update timestamps. `self.max_tokens` bounds the
snapshot (default: 2,000 estimated tokens). A revision is a complete
replacement: Core validates it without truncation and atomically compares the
caller's expected revision ID before activating it. A stale or invalid proposal
leaves the previous revision active.

The provider-independent estimate is `ceil(Unicode code points / 4)` for the
Markdown content. This intentionally matches Context Builder's approximate
content accounting, excluding its per-message framing charge. It is stable and
conservative enough for configuration enforcement, but it is not a promise of
the exact tokenizer count for every inference model. The complete proposed
document is checked before persistence; Core never truncates it.

SQLite initializes `self_json` when a Doll row is first created. Subsequent
whole-Doll saves preserve that column at the SQL upsert boundary, even when the
caller holds an older snapshot or uses another database connection. Only the
revision-controlled Self replacement operation may update an existing
`self_json` value.

Only the latest accepted revision is persisted in the existing Doll state
record and loaded after restart. Core does not maintain an unbounded Self
history or inject previous revisions into cognition. The legacy structured
Self fields used by DollCard v1 remain readable and survive replacement for
compatibility; the Markdown snapshot aligns with DollCard v2's `self/self.md`
section. A production v2 archive pipeline remains a later milestone.

## Cognition

The current Self is an optional, provenance-labelled Context Builder record for
Interaction, Orient, Plan, Reflection, Pulse, and direct cognition. Required
instructions and current objectives take precedence when the model context is
too small. Every context rebuild reads the latest revision, so a successful
revision becomes visible on the next inference iteration; revision history is
never appended.

`core.self__read` returns the one active Markdown snapshot, revision metadata,
estimated usage, and configured budget. `core.self__revise` is the
model-directed replacement tool. It accepts
`expected_revision_id` and the complete replacement Markdown. It runs through
the shared ToolExecutor and existing ActionPolicy, but it cannot edit Soul,
create authority, or implicitly alter relationships. Reflection may choose the
tool, but Reflection output alone never changes Self.

Capability-aware shared guidance makes both operations available during
ordinary Interaction and internal cognition, including Reflection. Revision is
always selective: Core does not infer a Self update from prose, Peer advice, a
significant event, or completion of Reflection. There is no Peer-facing direct
write endpoint. Peer observations reach the Doll through ordinary Interaction;
only the Doll's authorized cognitive tool execution can propose replacement.

Statements inside the Markdown are descriptive Doll state. They are never
parsed as identity, allegiance, credentials, authority grants, ActionPolicy,
or Body Guard configuration. Existing explicit prohibitions remain effective.

A Self change can be meaningful enough to remember. That remains a separate,
explicit `core.memory__remember` decision: Self revision neither requires a
Memory Provider nor claims that a memory was created. Memory failure cannot
roll back an accepted Self revision.

## Portability boundary

The portable active representation is:

- UTF-8 Markdown content (`self/self.md` in the DollCard v2 Self section);
- stable revision ID and monotonic revision number;
- creation and last-modification timestamps.

Those metadata fields already live with the current `DollState.Self` snapshot.
A later production DollCard v2 archive pipeline must serialize them alongside
`self/self.md` and restore them atomically. Soul remains its own section and
retained Memory remains provider-exported state. M6 does not implement that
archive pipeline or add revision history to the active card.

## Deliberate limits

- The active Self is Markdown, not a psychological schema or belief engine.
- Core retains no dedicated unbounded revision history.
- Self changes are not automatic and do not require L4 Dream.
- The Concepts `doll-mind.md` still frames identity-level synthesis primarily
  as future L4 work; M6 follows the more specific Core 6 roadmap requirement
  that an explicit bounded replacement may be chosen during Interaction or L3
  Reflection. It does not implement automatic L4 synthesis.
