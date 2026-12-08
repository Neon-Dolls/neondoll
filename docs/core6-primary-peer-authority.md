# Core 6 Primary Peer authority records

Core stores reusable interpersonal authority as an append-only, Doll-scoped
history. The current authenticated Primary Peer can issue an allowance, a
prohibition, or a revocation for an exact capability, operation, and optional
resource. Core supplies the issuer identity, Primary role, account assurance,
trusted timestamp, stable ordering, and ingress provenance; those fields are
not accepted from cognitive tool arguments.

Allowances are reusable and have no expiry unless the Primary supplies an
absolute expiry. Revocations refer to an existing immutable decision. Records
remain historical facts after release or transfer, while the former Primary
immediately loses the ability to append new records. Reconciliation selects
the latest applicable Primary decision after expiry and revocation processing.

The authority check runs at DollMind's existing pre-dispatch ActionPolicy
boundary. With no applicable prohibition, the Doll retains default autonomy.
Configured Core denial and explicit-approval gates still apply. Existing
one-time permission continuations remain separate and never become reusable
records. A reusable allowance does not bypass Body Guard, external service
authorization, capability discovery, or credential requirements.

## Persistence and ordering

SQLite assigns every committed record a monotonically increasing per-Doll
sequence tie-breaker in the same transaction that verifies the current
allegiance event, exact acting binding, and exact authenticated ingress
observation. Reads order by trusted timestamp, sequence tie-breaker, and stable
decision ID. This makes replay deterministic across restart.

This increment intentionally defers delegated ordinary-Peer issuance,
portable one-time consumption, and DollCard authority import/export.
