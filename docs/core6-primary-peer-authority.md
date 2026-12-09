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

An applicable reusable allowance satisfies an interpersonal approval gate;
default autonomy does not. Without such an allowance, Core creates the same
one-time request and continuation as before. Configured hard denials remain
independent.

Resource scope is exact and never a wildcard. Core currently supports a
resource-qualified scope for `core.communication/send_text`, where the
resource is the validated `recipient_principal_id` used by dispatch. A generic
`resource` tool argument cannot alter this target. Resource-qualified records
for operations without a canonical mapping are rejected. New `send_text`
allowances and prohibitions require a nonblank recipient; empty is never
interpreted as all recipients. ID-only revocation derives the recipient from
its stored target. Empty-resource scope remains valid for operations that
actually dispatch without a resource.

Live dispatch uses a durable, Doll-scoped authority time high-water mark. Core
advances it from its trusted clock and never moves it backward; the latest
committed decision timestamp is also a lower bound. Consequently, wall-clock
rollback—including across restart—cannot make a committed prohibition appear
future-dated or revive an allowance already observed as expired. Failure to
load or persist this evaluation checkpoint fails authority evaluation
explicitly instead of falling back to default autonomy. Portable replay keeps
its caller-supplied evaluation time and future-record filtering unchanged.
Timed decisions are accepted only when their requested absolute expiry is
strictly after this same live time floor inside the append transaction. Core
rejects stale or equal expiries without appending a record; it never extends
the requested expiry.

## Persistence and ordering

SQLite assigns every committed record a monotonically increasing per-Doll
sequence tie-breaker in the same transaction that verifies the current
allegiance event, exact acting binding, and exact authenticated ingress
observation. Reads order by trusted timestamp, sequence tie-breaker, and stable
decision ID. This makes replay deterministic across restart. If the wall clock
moves backwards, Core compares decoded timestamps at full nanosecond precision
and clamps a new record to the latest committed instant so the sequence
remains its final replay order. Revocation target existence,
scope, and ordering are checked in that same transaction.

This increment intentionally defers delegated ordinary-Peer issuance,
portable one-time consumption, and DollCard authority import/export.
