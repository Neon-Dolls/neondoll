# Core 6 M7.3a — durable Primary Peer allegiance

Primary allegiance is canonical Doll-scoped Core state. It is independent of
Memory, relationship prose, external accounts, infrastructure administration,
and technical authority decisions. A Doll may have no active Primary Peer, but
never more than one.

## Canonical lifecycle

Core persists append-only `PrimaryEvent` records and reconstructs
`PrimaryState` with `ReplayPrimary`. The supported individual lifecycle is:

- establishment confirmed by the target Peer with reverified assurance;
- affirmation by the active Primary Peer with current account assurance;
- a Doll-authored release request;
- a reverified release grant from the active Primary Peer while a request is
  outstanding; and
- a reverified transfer authorized by the active Primary Peer to another Peer
  with an active recognized relationship.

Affirmation cannot establish or replace allegiance and does not clear an
outstanding release request. The Doll cannot grant its own release or transfer
allegiance. Release and transfer preserve identities, bindings, relationship
descriptions, Memory, and historical authority records.

Each event receives a Core-generated UUID, trusted timestamp, and deterministic
tie breaker. SQLite normalizes a timestamp forward by one nanosecond if the
Core clock has not advanced, so committed event order and deterministic replay
agree. The caller supplies the expected previous event ID; stale operations
fail without publishing an event. Event IDs are unique and replayed records are
rejected. `PrimaryState.Revision` is the number of successfully replayed events.

## Atomic persistence boundary

`peer_primary_events` is the portable event history. `peer_primary_state` is a
transactional projection used to enforce concurrency invariants. Primary
transitions replay committed events before appending, validate active target
relationships where required, append the event, and update the projection in
one `BEGIN IMMEDIATE` SQLite transaction.

Ordinary relationship ending uses the same immediate-write boundary and
rejects the active Primary relationship. Consequently, relationship ending
cannot race establishment or transfer into a state where an active Primary has
an ended relationship. After release or transfer, the former Primary's ordinary
relationship may be ended normally.

Relationship discovery labels are capped at 128 Unicode code points. They
remain unverified selection aids, not identity, allegiance, or authority.

## Operational verification and bootstrap

Initial installation uses the local administrative Unix socket explicitly:

1. an authenticated Gateway interaction creates a trusted evidence reference;
2. `GET /v1/primary/bootstrap-candidates` lists those Core-observed references;
3. `POST /v1/primary/bootstrap` supplies one reference plus either a
   passphrase or TOTP seed.

For a new authenticated candidate, Core atomically creates the canonical Peer,
binding, active relationship, initial credential, and establishment event. For
an already recognized candidate, it reuses the canonical identity, binding and
active relationship and atomically adds only the credential and event. It never
creates a duplicate identity or binding. Any prior allegiance event permanently closes bootstrap,
including after release. Restart, reinstall over the same database, and
credential loss cannot reopen it. The local administrator selects an observed
candidate during this one-time exception; administrator status is not itself
Peer identity or allegiance.

Passphrases use salted Argon2id (`m=64 MiB`, `t=3`, `p=2`) verifiers. TOTP uses
RFC 6238's interoperable 30-second, six-digit HMAC-SHA-1 profile with a one-step
clock window. TOTP seeds are AES-256-GCM encrypted with an installation key in
the configured secrets directory. Verification is rate limited after five
failures, and an accepted TOTP time step cannot be reused.
Core stores a keyed fingerprint of each enrolled TOTP seed and rejects
reenrollment of the same seed, including after replacement or revocation, so
credential replacement cannot reset replay protection.

The first credential enrollment is explicit. Once any active credential
exists, adding or replacing a credential and revoking a credential requires
proof of an existing active credential. Proof consumption (including an
accepted TOTP step), the mutation, and the rule that at least one active
credential remains commit in one SQLite transaction. Passphrase and TOTP are
independent alternatives; either enrolled method is sufficient.

Conversational credential arguments are marked sensitive and removed from
Core-owned user history, tool exchanges, and assistant echoes before subsequent
inference context or Session history is built. Tool results never return
submitted credentials. A policy decision that would require durable approval
fails closed before an approval request containing a secret is created. The
transport and the inference provider may already have observed conversational
input; this remains the accepted Core 6 confidentiality limitation.
Before dispatching a model-produced tool batch, Core inspects decoded nested
arguments for every recognized credential in that batch. Copies outside the
declared credential fields are blocked before side effects and redacted from
the retained exchange, including object keys, numeric TOTP copies, and values
containing JSON quotes or backslashes. Blocked calls retain no arguments.

For establishment, release grant, and transfer, one ordinary authenticated
message may carry the explicit operation, target, expected current event, and
either credential method. Core derives the Doll, exact authenticated Peer,
binding, evidence and authentication timestamp from that interaction. SQLite
rechecks the operation, credential, evidence freshness, binding revocation,
current allegiance event and actual outstanding release request and consumes
the nonce and TOTP step in the same immediate transaction that appends the
allegiance event. Credential verification never upgrades durable binding
assurance. The release-request event is tracked separately from the latest
allegiance event, so affirmation does not invalidate the request it leaves
outstanding.

Affirmation requires the exact current authenticated account binding and at
least account assurance. Event validation and replay enforce the same floor.

## Trusted transition boundary

Production protected operations use `ExecutePrimaryDecisionAuthenticated`;
there is no production transition accepting a caller-built verified actor.
Cognition cannot supply trusted actor identity or assurance. Core 6 currently applies only `IndividualPrimaryRepresentation`, so
the authenticated actor must equal the logical Primary Peer. Unsupported
representatives fail closed.

The shared cognitive tools can submit credential input and intended operation,
but cannot invoke a transition without the trusted Interaction attribution and
the persistence checks above. No Gateway payload or configuration field can
assert reverified assurance directly.

Permission decisions now consult current canonical Primary allegiance on every
presentation and decision. There is no cached Owner-to-Peer authority mapping;
release and transfer take effect immediately. Session ownership and local
infrastructure administration remain separate concepts.

## Deferred work

Current-state reads replay the complete canonical event history. Snapshotting
or compaction is deferred until scale demonstrates a need. M8 completes
technical authority reconciliation, while M7.4 removes remaining obsolete
interpersonal Owner fields. Exceptional recovery, collective governance, and
full DollCard archive import/export remain deliberately unresolved.
