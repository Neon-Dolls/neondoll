# Core 6 Doll state and Memory transfer

Core 6 M10.2 adds an explicit, partial DollCard v2 path for durable Doll
state and retained Memory. `DollCard.EncodeStateMemoryV2` writes a validated
ZIP and `DollCard.RestoreStateMemoryV2` restores it into fresh Core-owned
persistence and a configured destination Memory Provider. These entry points
are intentionally section-specific; the full Core export/restore coordinator
remains M10.4.

## Archive coverage

The archive's `card.json` records partial coverage for exactly these sections:

- `identity` (the Doll ID, name, template reference, and state version);
- `soul`;
- `self` (only the latest active Markdown plus revision identity and dates);
- `avatar` (a manifest and bounded Doll-owned presentation assets);
- `preferences`;
- `memories`;
- `drives`;
- `goals`; and
- `intentions`.

Every other required v2 section remains present as an empty index section but
is outside the represented coverage set. Consequently an empty represented
section means that the source explicitly had no state there, while an empty
unrepresented section makes no assertion about the source. This distinction
survives reopening and validating copies of the ZIP. Skills retain their M10.1
section-specific round trip; Peers, authority, and Doll-owned Secrets are
reserved for M10.3. Version 1 cards remain readable but cannot represent this
v2 state.

Raw chat, Session history, historical tool calls and results, compacted model
prompts, runtime configuration, provider endpoints, and host credentials are
not DollCard state.

## Validation and state restore

The implementation reuses the v2 archive reader/writer. Canonical unique
paths, declared sizes, SHA-256 digests, entry counts, decompressed bytes, and
section schemas are validated before restore. Section-specific validation then
checks the complete state, including the Self token bound, portable Avatar
paths and byte bounds, Preferences JSON values, Drive/Goal references, and
Intention lifecycle fields. Restore requires a fresh destination Doll ID and
publishes the state through the existing atomic whole-Doll persistence path.
Reopening the database therefore observes the same current Soul, Self,
presentation state, motivations, and commitments.

Self revisions are not exported as history. Only the current revision is
active and portable. Legacy presentation metadata (display name, pronouns, and
tagline) remains portable even when no active Self Markdown revision exists.
Avatar assets keep their relative paths, media types, and exact bytes.

## Retained Memory

The source's configured Memory Provider exports bounded `MemoryRecord` v1
transfers. Records are stored as JSONL and stream transports use separately
indexed payload entries. Attempted provider accounting is recorded separately
from records whose complete envelope and stream were successfully archived.
This permits a stream interrupted at a transfer bound to produce an honest,
restorable partial card without claiming that the partial record is present.
Every Memory payload must be indexed by the Memory section itself; similarly
named payloads owned by unknown optional sections remain opaque. Before the
first destination write, Core parses and validates every archived record,
reference, transport, payload, aggregate record count, and aggregate byte
count. The source export report is persisted in the Memory section, so an
incomplete source transfer remains visible after the Go return value is
discarded. An export or import containing exactly the configured record limit
still terminates normally when its indexed source is at EOF.

Restore calls the destination Memory Provider's normal import contract. Its
per-record retained, transformed, rejected, and failed outcomes are returned
unchanged. A provider may therefore apply its own supported transformations;
the card does not pretend that every source record was retained identically.
Completed import outcomes and compatibility limitations are stored with the
Core restore checkpoint. Reopening Core and reapplying the same card returns
that durable report without calling the provider again or pretending rejected
records were retained.
Memory import is not transactionally coupled to Core's SQLite Doll-state
commit because Memory Providers may be external systems. After complete
validation, Core atomically creates a fresh Doll and a durable restore
checkpoint, with all pending Intentions temporarily marked
`requires_review`. It then imports Memory through the provider's transaction
boundary. Only a completed import permits an atomic transition that publishes
the card's final Intention safety state. If the source export was incomplete,
or the destination rejects or fails retained records, pending Intentions remain
`requires_review` where consequential evidence cannot be established and the
restore report identifies the limitation. A failed or interrupted import leaves
the Doll staged and non-runnable. Reapplying the same card resumes import
without replacing Core-owned state; a different card cannot claim or overwrite
that Doll. Providers receive the same stable record identities on recovery and
are expected to apply their normal idempotency/conflict rules. A crash after an
external provider commit but before Core checkpoint completion may therefore
repeat import calls, but it never automatically repeats an Intention or
silently activates unfinished work.

## Intention continuation safety

Pending Intentions remain portable. Completed Intentions, including their
portable descriptions of consequential completed actions, remain completed.
Permission continuations and their one-time authority consumption are outside
M10.2. When export finds an unresolved source-side PermissionRequest correlated
with an Intention, it marks that Intention `requires_review`, records the
reason, and reports a restore limitation. DollMind excludes such an Intention
from automatic due-wake dispatch and rejects direct wake execution until a
future migration or deliberate review establishes that continuation is safe.
If the source persistence boundary cannot inspect permission continuations,
all pending Intentions are conservatively marked `requires_review`; absence of
inspection is never interpreted as proof of safety. The source permission is
never fabricated at the destination.

Soul coverage is explicit even for the valid empty Soul produced by initial
daemon state. Such a card uses an empty represented `soul` section and restores
the zero Soul unchanged; export never manufactures Markdown or a revision.
