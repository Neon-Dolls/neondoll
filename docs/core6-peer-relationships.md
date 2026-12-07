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
call); descriptions are loaded selectively.

Relationship prose is a complete current Markdown-like document authored only
through Doll cognition. Its default budget is 1,000 estimated tokens and is
configured with `peers.relationship_max_tokens`. The estimate is one token per
four Unicode code points, so provider tokenization may differ. Revisions use an
expected numeric revision and atomic compare-and-swap; invalid, stale,
cancelled, oversized, or failed writes preserve the prior value. Core retains
only the active description, not an unbounded revision history.

Ending a relationship preserves the stable identity, verified bindings,
memories, and authority records. Re-recognition of the same active account
reuses that identity. Protected transitional authority identities cannot be
ended or claimed through these ordinary operations. M7.3 will replace that
temporary protection with operational Primary allegiance.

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
