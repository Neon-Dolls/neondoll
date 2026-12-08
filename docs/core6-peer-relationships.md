# Core 6 M7.2 — Peer recognition and relationships

Core owns one canonical, Doll-scoped Peer identity namespace. Authenticated
Gateway observations are short-lived evidence of account control; a durable
binding associates that account with a stable Peer identity. The Doll decides
whether to recognize an ordinary relationship, while Core validates the exact
observed evidence and allocates identity and binding IDs. Recognition grants no
authority and establishes no Primary allegiance.

## Cognitive operations

The shared cognitive executor exposes `core.peers__list`, `read`, `recognize`,
`revise_relationship`, and `end_relationship` during Interaction, Planning,
and Reflection. Unknown authenticated Interaction context contains a bounded
opaque evidence reference, never caller-asserted assurance or identity fields.
Recognized participants contribute only their stable Peer reference and current
Doll-authored relationship description. The catalog is paged (at most 100 per
call); descriptions are loaded selectively. Listing supports bounded text
filtering by stable Peer ID or binding display label and can explicitly include
ended relationships. When several labels exist, Core returns the
lexicographically smallest non-empty label. Labels are unverified discovery
aids, never identity equivalence or authority, and are bounded to 128 Unicode
code points in discovery results.

`recognize` has two mutually exclusive paths. `evidence_id` recognizes the
current authenticated external identity through the canonical M7.1 resolution
boundary. `peer_id` establishes or reestablishes a relationship with an
existing Doll-scoped canonical identity without changing bindings,
authentication freshness, assurance, authority, or allegiance. The latter
requires the current relationship `state_revision`; it remains available when
all communication routes are revoked or offline.

Relationship prose is a complete current Markdown-like document authored only
through Doll cognition. Its default budget is 1,000 estimated tokens and is
configured with `peers.relationship_max_tokens`. The estimate is one token per
four Unicode code points, so provider tokenization may differ. A monotonic
relationship `state_revision` advances on initial establishment, prose
replacement, ending, and reestablishment. Description revision is separate.
Every lifecycle mutation uses the expected state revision in an atomic
compare-and-swap, preventing an old operation from crossing an end/reestablish
ABA cycle. Idempotently recognizing an already active relationship does not
advance state. Invalid, stale,
cancelled, oversized, or failed writes preserve the prior value. Core retains
only the active description, not an unbounded revision history.

Ending a relationship preserves the stable identity, verified bindings,
memories, and authority records. Re-recognition of the same active account
reuses that identity. Protected transitional authority identities cannot be
ended or claimed through these ordinary operations. M7.3 will replace that
temporary protection with operational Primary allegiance. Once allegiance is
active, its relationship cannot be ended through the ordinary lifecycle until
release or transfer has committed.

Gateway ingress installs a context-scoped trusted attribution object for the
authorized Interaction. When recognition uses that exact evidence reference,
Core canonically resolves the new binding, registers the Peer through the
existing trusted Session participant service, and refreshes subsequent
inference context in the same tool loop. Recognizing any other evidence cannot
replace the current participant attribution. No new observation or global
mutable participant context is created.

## Boundaries and limitations

Relationships use Core persistence and remain available without a Memory
Provider. Memory may independently retain meaningful relationship experiences,
but it cannot mutate canonical relationship state. The active relationship and
latest description are the future DollCard v2 portable representation;
authentication freshness and deployment-local verification must be observed or
reverified after migration.

Account authentication alone does not prove that two accounts belong to the
same person, so M7.2 does not expose a cognitive account-merge operation. The
existing trusted binding service remains available to future verification
ceremonies. Concurrent Gateway observations retain only the latest timestamp;
an older overlapping evidence snapshot can therefore fail safely and should be
retried from a fresh authenticated interaction. Historical stronger assurance
is not reported as the strength of a current ordinary Gateway authentication.
