# Core 6 M9.1 context strategies

Core builds inference context from an authorized source on every provider
iteration. Construction is read-only: pruning and compaction never update the
Interaction Session history, Cognition Run working records, Doll state, or
Memory Provider.

The selected inference profile remains the budget authority. `ContextTokens`
minus `OutputTokens` and `RequiredOverheadTokens` is passed to ContextBuilder;
the strategies do not reclaim either reserve.

## Interaction Session

The default `interaction_recent_turns` strategy keeps the newest complete
turn groups verbatim. Required current input and unresolved tool exchanges
remain exact. When older records do not fit, Core may add bounded deterministic
compact records in chronological order. Each compact record:

- names every original record ID and sequence;
- retains its provenance and trust classification;
- records `token_budget` as the compaction/omission reason;
- uses a normalized head-and-tail excerpt, retaining the tail where structured
  execution status, errors, retries, denials, and outcomes normally occur;
- deterministically retains bounded snippets around operational facts such as
  failures, denials, retries, side effects, and unresolved work;
- explicitly records omitted rune counts; and
- uses a different provenance from live tool exchanges, so provider tool calls
  and results remain paired only from their exact unmodified exchange.

Completed Interaction tool exchanges are stored with their turn as redacted,
correlated execution records. They retain the Core call/result identifiers,
observable outcome and execution attempts, provenance, and trust classification.
Approval-required results also retain a structured correlation between the
original tool-call ID and the durable PermissionRequest ID. These identifiers
are typed Session-history fields and become explicit compact-record fields;
they do not depend on excerpt length or keyword extraction.
This lets a later build compact actual tool history after restart without
reconstructing outcomes from dialogue. Dialogue and compacted execution history
remain provider-visible attributed data, never promoted to a `system`
instruction. Durable historical exchanges render as `user` context with their
source-record ID; the native `tool` role is reserved for an active paired
call/result exchange. Provider request adapters carry provenance and trust
alongside the role; compact records also retain the trust of every referenced
source record.

If even the compact form does not fit, the source record is pruned from that
constructed context and remains listed in omission metadata. Canonical history
is never shortened or rewritten.

Defaults are at most 12 compacted groups per build and 96 excerpt runes per
source record. Tests and alternate compositions can supply an explicit
`DeterministicCompactionPolicy` through
`interaction.WithContextWindowPolicy` or ContextBuilder's `NewWithPolicy`.

## Cognition Run

The default `cognition_fresh_bounded` strategy starts from the current Doll
identity, Soul/Self and other selected current state, active intentions,
objective, wake evidence, and run-local working/tool records. It never resolves
an Interaction Session source and therefore does not inherit a growing session
transcript. Memory remains selectively model-directed through the existing
Recall tool; this strategy does not inject a new automatic retrieval step.

The same deterministic representation may compact optional older working or
state records. Objective and essential identity remain required, unresolved
tool exchanges remain exact, and the shared CognitiveExecution loop retains
its existing bounds. Defaults are at most 8 compacted groups and 72 excerpt
runes per source record. `dollmind.WithContextWindowPolicy` provides the
composition override.

Cognition coalesces only adjacent instruction messages that have no source
provenance or trust classification. Canonical state, evidence, working records,
and compacted data remain separately attributed in the provider request.
Compacted Cognition groups are rendered as fully attributed `user` data inside
ContextBuilder. That final text is what token estimation selects and what the
OpenAI adapter sends; adapters do not add an unbudgeted attribution wrapper.

## Current boundary

M9.1 covers Interaction Session and Cognition Run sources only. It does not add
model-assisted semantic summarization, delegated-task context, long-running
workflow ledgers, automatic Memory retrieval, or canonical-history mutation.
