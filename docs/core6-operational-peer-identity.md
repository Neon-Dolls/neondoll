# Core 6 operational Peer identity

Core 6 M7.1 makes the existing Peer identity contracts operational. It does
not implement ordinary relationship authoring, Primary Peer lifecycle, or the
Core 6 authority reconciler.

## Canonical state and resolution

Peer identities, verified bindings, and Core-observed transport evidence are
stored in the existing Core SQLite database and scoped by Doll ID. This is the
canonical Peer identity state. It is independent of Memory Providers, Session
ownership, Gateway accounts, Body identities, and local administration.

Trusted Gateway ingress supplies an authenticated Gateway instance plus the
platform/account tuple established by that adapter. Core records that tuple as
transport evidence. Evidence alone remains unknown. An explicit verified
binding associates it with a stable Peer ID; only an exact, active, fresh, and
appropriately scoped binding resolves as a recognized Peer.

Bindings are unique by Doll and exact Gateway/transport/account tuple. A
conflicting binding is rejected rather than silently reassigning the account.
Revocation is explicit and durable. A revoked tuple is not automatically
rebound to a different Peer.

Payload claims, display names, asserted Peer IDs, and asserted roles are never
consulted during resolution. Account authentication proves control of the
account boundary, not physical human authorship.

## Core 5 compatibility boundary

Production resolution first consults durable Peer bindings, then the immutable
Core 5 external-identity configuration. The fallback keeps existing Gateway
routes, Session participants, communication discovery, Owner permission
decisions, and continuations working. A fallback principal remains a legacy
principal: it is not copied into Peer identity state and does not establish
Primary Peer allegiance.

Peer IDs may not alias configured legacy principal IDs during this transition;
such a collision fails closed instead of inheriting or downgrading the legacy
principal's authority. M7.4 will define explicit migration and provenance.

Likewise, Session `Owner` remains routing terminology. OwnerControl
authentication remains infrastructure administration. Neither creates a Peer
identity or Primary allegiance. M7.4 owns the explicit legacy migration.

## Authenticated actor and logical Primary Peer

The portable Primary event contract now makes actor-to-logical-identity
resolution an explicit validation boundary. Core 6 uses only the built-in
individual rule: the authenticated actor must equal the logical Primary Peer.
An unrelated representative is rejected. This avoids encoding actor equality
as a universal future invariant without adding collective governance, voting,
membership, or an extension ABI. Operational allegiance remains M7.3.

## Portability boundary

Stable Peer identities, binding records, revocation state, and provenance have
portable Core 6 representations compatible with DollCard v2's Peer section.
The production archive pipeline is not part of M7.1.

Gateway instance identifiers, observed authentication evidence, credentials,
and the local trust placed in a verification ceremony are deployment-local.
An imported binding is historical data until the destination verifies its
provenance and reconstructs or re-verifies the external account binding.
Serialized assertions never become trusted merely because they were imported.

## Reuse by later milestones

M7.2 can list Core-observed evidence, create a stable identity, and establish a
verified binding through the runtime Peer service. It must keep relationship
descriptions separate and Doll-authored. M7.3 can use the same stable Peer IDs,
assurance checks, and explicit actor-resolution boundary for allegiance. M8
will reconcile authority; ordinary recognition in this milestone grants no
technical authority.

## Current limitations

- Binding establishment is an internal production service boundary; M7.2 will
  expose the cognitive recognition operation.
- Core 6 supports individual Primary Peer representation only.
- Revoked external tuples are intentionally not reassigned in M7.1.
- Verification freshness is evaluated at resolution time. Refresh and
  re-verification ceremonies belong to later operational identity work.
- DollCard v2 archive import/export is deferred; imported verification data
  will require destination-side trust validation.
