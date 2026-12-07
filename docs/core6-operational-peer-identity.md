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
binding durably associates it with a stable Peer ID. Inbound actor resolution
requires both that active association and a separate, current Core-observed
authentication record for the exact account.

These lifetimes are independent:

- ordinary recognition is a durable account association until revocation;
- authentication observations have a bounded freshness window and establish
  who controls an inbound account now;
- stronger verification has its own scope and optional expiry. Ordinary
  account traffic cannot establish or renew it.

Directory lookup and outbound route validation use the durable association and
never manufacture an authentication observation. A recognized account remains
an outbound destination even if it has not recently sent a message.

Bindings are unique by Doll and exact Gateway/transport/account tuple. A
conflicting binding is rejected rather than silently reassigning the account.
Revocation is explicit and durable. A revoked tuple is not automatically
rebound to a different Peer.

Payload claims, display names, asserted Peer IDs, and asserted roles are never
consulted during resolution. Account authentication proves control of the
account boundary, not physical human authorship.

## Deliberate breaking identity transition

Production has one identity namespace and one resolution path: durable Peer
identities and their verified bindings. The Core 5 configured-principal map,
its authority-bearing principal roles, and fallback resolution were removed.
There are no legacy deployments to migrate, so unknown or invalid bindings
fail as unknown instead of resolving through a second source.

Session `Owner` remains routing terminology. OwnerControl authentication
remains infrastructure administration. Neither creates a Peer identity or
Primary allegiance. Until M7.3/M8 replace the legacy permission issuer, the
permission-decision bridge uses an explicitly protected identity association.
The legacy Owner ID is reserved when the Peer service is composed: ordinary
identity establishment and binding cannot claim or extend it. A trusted setup
path marks its allowed bindings, and an absent protected association leaves the
bridge disabled. M7.3 replaces this temporary reservation with allegiance;
M8 replaces its authorization decision.

Gateway protocol payloads are unchanged. Gateways must continue to provide an
authenticated instance, platform, and subject tuple. Deployments must establish
durable bindings through trusted Core evidence; the removed
`external_identity_mappings` configuration is no longer accepted. Bodies need
no protocol update.

Repeated authenticated observations update only the latest account-level
evidence timestamp. They cannot raise assurance, extend a binding's verification
expiry, or reactivate a revoked binding.

Permission decisions carry the exact binding attributed by trusted ingress.
Core revalidates that binding, its current canonical authentication evidence,
scope, assurance, revocation state, Gateway and Session immediately before the
decision is committed. A different valid binding for the same Peer cannot
rescue an invalid acting binding.

Communication stores the exact external route used by each queued delivery.
Discovery, initial dispatch, and retry all require that exact Gateway/platform/
subject tuple to remain actively bound to the intended Peer. Revocation can
therefore stop a future retry without redirecting it to a different recipient.
An explicit delivery route must also name the delivery event's exact Session;
a valid route from another Session under the same Gateway is rejected both on
initial emission and retry.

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
- Ordinary Gateway observations refresh current account authentication without
  changing the durable association. Explicit ceremonies remain necessary for
  stronger assurance.
- Transitional permission authority is limited to protected bindings known at
  daemon composition time. Adding another protected binding requires runtime
  reconstruction; M7.3/M8 remove this temporary boundary.
- The M7.1 binding operation is an internal service boundary; until M7.2 adds a
  cognitive recognition operation, deployments need trusted composition code
  to turn observed evidence into a binding.
- DollCard v2 archive import/export is deferred; imported verification data
  will require destination-side trust validation.
