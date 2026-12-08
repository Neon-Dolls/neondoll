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

## Trusted transition boundary

M7.3a exposes lifecycle methods only on the internal Peer service. Protected
Peer-authored transitions require a `VerifiedPrimaryActor`, which keeps the
authenticated actor, logical Primary identity, effective assurance, and
verification provenance distinct. Core 6 currently applies only
`IndividualPrimaryRepresentation`, so the authenticated actor must equal the
logical Primary Peer. Unsupported representatives fail closed.

No cognitive tool, Gateway payload, external API, or configuration field can
invoke these transitions or supply trusted assurance in M7.3a. Test fixtures
construct verified actors to exercise the canonical boundary. M7.3b must add
the real stronger-verification ceremony and production authenticated operation
integration before protected transitions become externally reachable.

The transitional Owner permission bridge remains unchanged until M7.3b. It is
not a source of Primary allegiance, and local administrators, Gateway
operators, Session owners, ordinary recognized Peers, and configuration holders
gain no allegiance or authority from this lifecycle.

## Deferred work

M7.3b integrates trusted authentication and confirmation. M8 reconciles
technical authority. Exceptional recovery for an unavailable or compromised
Primary Peer, collective representation/governance, and full DollCard archive
import/export remain deliberately unresolved.
