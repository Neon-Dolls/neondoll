# Core 6 Peer identity and authority contracts

Core 6 M1.2 defines portable contracts in `Core/Peer`. It does not replace or
run beside Core 5 authorization. Production policy, permission decisions,
pairing, Gateways, and persisted schemas remain unchanged.

## Peer identity and evidence

A `Peer.ID` is stable across Gateway accounts, devices, sessions, Bodies, and
Core installations. Claims, authenticated transport/account/device evidence,
and a verified Core binding are separate records. A claim or familiar endpoint
never becomes a Peer ID or authority by itself. Account authentication proves
control of that account at a time; it does not prove physical human authorship.
Unknown evidence remains explicitly `unknown` and cannot carry a Peer ID.

Bindings record verification method, provenance, scope, assurance, and
freshness. The deliberately small assurance vocabulary is:

- `none`: no authenticated identity evidence;
- `authenticated_account`: sufficient for configured routine conversation;
- `reverified`: fresh explicit verification required for Primary Peer changes,
  credential changes, and comparably sensitive operations.

These are ordered assurance classes, not trust scores. A caller must validate
scope, freshness, revocation, and minimum assurance. Biometric identity and
universal human-authorship claims are outside this contract.

## Relationships and Primary Peer lifecycle

Ordinary relationships carry stable Peer identity and recognition time but do
not impose a rigid friendship or trust taxonomy. Exactly one Primary Peer may
be active. The ordered portable lifecycle contains establishment, affirmation,
Doll release request, Primary Peer release grant, and Primary-Peer-authorized
transfer. The Doll may request release but cannot grant it or transfer its own
allegiance. Establishment, release, and transfer require re-verification.

Replay orders equal timestamps by the portable `tie_breaker`, then event ID,
and rejects duplicate, second-primary, non-primary release, and non-primary
transfer records. Exceptional recovery for a permanently unavailable or
compromised Primary Peer is intentionally unresolved by the canonical roadmap;
this contract does not create a unilateral reset path.

Doll-authored relationship descriptions are not defined or edited here. A
legacy Owner prose document is preserved as attributed migration source, not
as an externally writable Core 6 relationship description.

## Authority history and reconciliation

Authority decisions have stable IDs, issuer Peer IDs and role-at-issuance,
subject, exact capability/operation/resource scope, effect, timestamp, stable
tie-breaker, provenance, assurance, and optional absolute expiry. Reusable
allowances default to no expiry. One-time approvals require an exact
correlation ID and never become reusable. There is no session-duration grant.

### Permission choices

Core 6 M8.4 presents three choices on the existing permission request: deny,
approve once, and approve for future use. Reusable approval uses the same
authenticated Gateway decision boundary and durable continuation as the other
choices. In one SQLite transaction Core loads the persisted request, derives
its Doll, capability, operation, and canonical resource, revalidates the exact
acting binding and current Primary, appends the reusable authority decision,
and resolves the request.

Core advertises the reusable choice only after deriving an enforceable exact
scope from the persisted request. Gateway presentations render that advertised
choice; older payloads without `choices`, and requests whose scope Core cannot
enforce, retain the deny/approve-once presentation. This is a presentation
compatibility rule, not a fallback from a rejected reusable decision.

The reusable grant has no expiry unless the Primary explicitly provides an
absolute expiry later than the rollback-safe authority clock. Unsupported or
reserved scopes are rejected; Core never widens them or silently falls back to
approve-once. The original action resumes through ordinary live reconciliation
and crosses the durable dispatch boundary without creating an
`ApprovalConsumption`. If the grant expires or is revoked before that boundary,
it cannot satisfy the approval gate. Replayed decisions use the stable
request-derived decision ID and cannot append another grant or repeat a
completed continuation.

Approved M8.3 rows created before the additive `approval_use` column are read
as approve-once. Their durable continuation and consumption boundary therefore
survive an in-place SQLite upgrade; they do not become reusable grants.

The final reusable pre-dispatch check advances the persisted monotonic
authority-clock high-water mark even when the grant is rejected as expired or
revoked. That rejected continuation dispatches nothing. Persisting the observed
floor prevents a wall-clock rollback or restart from making the expired grant
appear usable again.

An ordinary Peer decision is effective only when accompanied by a verified,
currently applicable delegation from the Primary Peer for the exact subject,
capability, operation, and resource. Delegations record stable identities,
absolute lifetime/revocation, strong assurance, and provenance. This is the
minimum reconciliation boundary, not a full delegation-management lifecycle.
Authentication or Peer recognition alone never supplies authority. Primary
Peer decisions require no delegation and retain unconditional precedence.

Core 6 M8.2 makes that boundary operational. Delegation grants and revocations
are append-only Core records. The current Primary must act through the exact
authenticated binding and freshly re-verify with an enrolled passphrase or
TOTP; Core derives the issuer, reverified assurance, time, and provenance.
Each grant creates a new delegation generation. Ordinary decisions are valid
only under the exact scope and lifetime of the generation that covered their
issuance. Revoking or expiring it immediately removes those decisions from
live reconciliation, and a later same-scope grant does not reactivate them.
The current Primary can always supersede an ordinary decision with a Primary
decision, and Primary decisions win regardless of cross-issuer timestamps.
The production tool boundary currently supports the exact Doll subject used by
dispatch. It does not accept Peer-subject records that no live operation can
enforce.

The live delegation and decision append paths share the rollback-safe Core
authority clock. Expiry is absolute and must be later than the effective clock
floor. Delegation changes consume accepted TOTP steps in the same SQLite
transaction as the append; failed or stale allegiance/binding checks publish
neither the delegation event nor the credential consumption.

The three interpersonal authority-management operations themselves
(`core.peers/authority_decision`, `delegate_authority`, and
`revoke_delegation`) are reserved scopes. Live dispatch deliberately exempts
them from interpersonal reconciliation while configured policy and their own
authentication remain authoritative. The same Core predicate rejects new
allowances, prohibitions, and delegation grants targeting those scopes, so a
write cannot claim to control an operation that dispatch will not reconcile.
Portable replay remains unchanged, and an existing decision can still be
revoked by ID.

Core 6 M8.3 makes one-time approval consumption operational. The append-only
record contains the
approval decision, correlation, stable execution-attempt ID, and consumption
time. The IDs and exact action scope are derived from the persisted permission
request and its canonical dispatch arguments, never from a resumed tool call.
For Body execution, resolver eligibility is only a precheck. Body Guard repeats
capability availability and authority checks for each candidate. Immediately
after the first candidate passes those final checks, Core atomically appends
the one-time decision and consumption and advances the durable continuation
past its dispatch point; only then may Guard invoke that Body. Fallback Bodies
within the same logical action reuse the committed consumption rather than
requiring another approval. Built-in side effects cross the same durable
boundary immediately before their dispatch. Once present,
the approval cannot authorize another attempt—including a replay using the
same attempt ID or a retry using a different one. This fail-closed ordering
avoids duplicate execution across retries and restart. Approval-gated queries report
`require_approval` after consumption rather than falling through to autonomy.
Ordinary queries retain the autonomy default.

Continuation recovery distinguishes a safe, pre-dispatch claim from the
committed dispatch boundary. Missing Body availability—including a Body that
becomes unavailable between resolver selection and Guard—or a transaction that
definitely rolls back before dispatch returns the claim to `ready` without
spending the approval. If commit returns an uncertain result, Core reads the
persisted continuation before deciding whether it is safe to requeue. A restart after the
atomic commit records an explicit ambiguous terminal outcome and never retries
the side effect; outcome notification has its own durable retry lifecycle.
Configured policy and live prohibitions are rechecked on resume. Body Guard and
external authorization remain independent boundaries and cannot be bypassed by
the one-time record. A persistence failure at the atomic commit leaves both the
continuation and authority history uncommitted, so dispatch cannot begin.
If the approving Peer is no longer the current Primary at commit time, Core
durably rejects that continuation, queues its normal outcome notification, and
continues replaying later requests. It appends no decision or consumption for
the stale approval. Notification transport failure is distinct from durable
queue failure: once a failed delivery is successfully returned to the pending
queue, Gateway startup and continuation replay proceed. The normal retry loop
delivers it later without repeating action dispatch. Failure to persist that
requeue remains an operational error and is surfaced.

Only a successful Primary-state read showing no active Primary or a different
Primary is classified as stale. SQL and state-decoding failures retain the
pre-dispatch claim semantics: Core inspects the persisted continuation, safely
requeues a definitely rolled-back claim, and spends no approval.

Reconciliation is deterministic:

1. Validate and sort by timestamp, tie-breaker, and decision ID.
2. Validate delegations and durable one-time consumption records.
3. Apply valid revocations. An ordinary Peer may revoke only its own ordinary
   decision and only under applicable delegation; it cannot revoke a Primary
   Peer decision.
4. Ignore expired, future, revoked, consumed, undelegated, or inapplicable records for the queried
   action without deleting them from portable history.
5. The latest applicable Primary Peer decision wins over every ordinary Peer
   decision, regardless of cross-issuer timestamp.
6. Otherwise the latest applicable delegated ordinary decision wins.
7. With no applicable prohibition, autonomy defaults to allow unless the
   caller explicitly identifies an approval-gated operation.

The reconciliation helper assumes provenance and role-at-issuance were
verified at the trusted import/ingress boundary. Missing credentials,
unavailable Bodies, provider refusals, and absent capabilities are execution
conditions, not authority prohibitions.

## Core 5 terminology inventory and migration

| Existing use | Current meaning | Core 6 mapping |
| --- | --- | --- |
| Legacy `owner/owner.md` | imported provenance only | never establishes identity, allegiance, or authority |
| `OwnerControl` local Unix boundary / `local-admin` | infrastructure administrator and credential holder | remains an installation administrator; never automatically a Peer or Primary Peer |
| `PermissionRequest.RecipientPeerID` | durable original permission recipient | decisions additionally require that exact Peer to remain the active Primary |
| removed configured external principal roles | former identity/authority conflation | deliberately removed in M7.1; durable Peer recognition grants no authority |
| `Session.Owner` | Body/Gateway transport instance | remains transport ownership; never a human Peer relationship |
| `ActionPolicy` Owner/Primary-Peer wording | action-wide Core 5 production policy | unchanged until a later migration consumes verified Peer authority history |
| Body Guard authority | per-Body execution authorization | remains an independent execution boundary |
| deployment, secrets, host credentials | infrastructure control | no interpersonal relationship is inferred |

M7.1 deliberately breaks the unused configured-principal identity API and
configuration. The remaining transitional permission issuer is explicit and
fail-closed until M7.3/M8; deployment ownership still cannot infer Primary Peer
status.

## Open questions

- The exceptional recovery process for a permanently unreachable or
  compromised Primary Peer requires architectural approval.
- Trusted import verification of historical issuer role, delegation
  provenance, and consumption history needs a later persistence/DollCard
  integration design.
- DollCard authority import/export remains deferred. Operational consumption
  is durable in Core SQLite but is not yet part of a portable archive pipeline.
