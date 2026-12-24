# Core 6 M10.3 Peer, authority, and Secrets portability

M10.3 adds an explicit partial DollCard v2 archive whose represented sections
are `peers`, `authority`, `secrets`, `legacy_owner`, and `legacy_auth`. Every
other section remains unrepresented; this archive is not eligible for a full
Core restore. The validated v2 ZIP index remains the source of section
ownership, byte limits, paths, sizes, and digests.

Portable state includes stable Peer IDs, current Doll-authored relationship
descriptions, and the complete append-only Primary allegiance lifecycle. A
fresh destination restores those records atomically. It neither offers nor
implements a migration-time allegiance reset.

External bindings and authentication evidence are deployment observations.
Authority issuer roles, assurance, and provenance are likewise assertions
that a destination cannot trust merely because they occur in an archive. The
import therefore retains bindings, evidence, reusable decisions, delegation
events, revocations, and one-time approval consumptions in a quarantined
`requires_verification` representation. They are not inserted into the live
resolver or authority history. A quarantined allowance never authorizes an
action. A still-current quarantined prohibition creates an exact-scope
`pending_verification` result at the live authority boundary: Core refuses that
action until destination verification resolves the imported evidence, while
unrelated actions retain normal default autonomy. Quarantined revocations do
not silently lift a quarantined prohibition because neither assertion has yet
been trusted. Consequently an expired, revoked, consumed, or unverified grant
cannot become effective after import, and an unresolved prohibition cannot be
misread as absence of policy. The authority clock high-water mark is restored
independently so wall-clock rollback cannot make old time-bounded material
valid again.

Quarantine is portable state rather than a terminal staging table. Re-export
includes its original bindings, evidence, credential metadata, decisions,
delegations, revocations, consumptions, and legacy Owner/Auth evidence. Thus an
A → B → C migration retains the unresolved material without activating it on B
or C.

Quarantine is serialized separately from live destination observations. When a
stable record identity collides—most notably the deterministic Gateway evidence
ID for the same account—export emits one quarantined record identity containing
the distinct historical representations. It does not duplicate that identity
in the canonical live array. This rule also covers binding, credential,
authority-decision, delegation-event, and approval-consumption IDs. A later
destination retains every representation as provenance, but none becomes
trusted merely because an intermediate Core observed a same-ID live record.

Doll-owned `Secrets` are portable knowledge and are restored as canonical Doll
state only when the destination Secrets section is empty. An explicitly empty
incoming section never erases existing destination Secrets. A non-empty
destination accepts only identical incoming content; otherwise restore fails
atomically with a conflict. Peer passphrase verifiers and protected TOTP seeds are installation
credentials, not Doll knowledge: only credential ownership/method metadata is
portable and each item is reported as `requires_setup`. No verifier or seed is
written to the card. Legacy Owner and Auth material is retained as provenance
only and never establishes Peer identity, Primary allegiance, or authority.

## Recovering Primary Peer operation on the destination

The imported Primary allegiance remains the canonical logical allegiance; it
is never reset merely because destination authentication is not yet usable.
Imported account bindings and credential metadata remain quarantined, so an
administrator, configuration holder, Gateway operator, or matching display
name cannot claim that allegiance.

M10.4 must complete a destination setup ceremony with these boundaries:

1. Core observes fresh authenticated Gateway/Body evidence for the claimant on
   the destination.
2. The claimant proves continuity with the original Primary through a
   source-authenticated, operation-bound transfer proof produced for this Doll
   and destination. Serialized binding claims or credential metadata alone are
   not proof.
3. Core binds the fresh destination account to the existing Primary Peer ID,
   never a replacement identity, then enrolls a new destination-local
   passphrase or TOTP credential through the normal protected credential path.
4. Only successfully verified quarantine records may be promoted. Failure
   leaves allegiance and quarantine unchanged and fails closed; there is no
   administrative override or unilateral allegiance reset.

M10.3 deliberately does not define or emit that transfer proof and therefore
reports credential metadata as `requires_setup`. Until M10.4 integrates the
ceremony, the original Primary remains logically Primary but cannot perform
authenticated protected operations on a fresh installation.

Import validates all five represented sections before beginning one SQLite
write transaction. The first import requires empty destination Peer/allegiance
state and non-conflicting Secrets. Repeating the identical archive is
idempotent; a different archive conflicts. Unknown indexed optional sections
remain opaque in the generic v2 reader/copy path.

M10.4 will compose this slice with state, Memory, and Skills into complete Core
export/restore entry points. M10.3 deliberately does not reverify accounts,
reenroll Peer credentials, or activate imported authority records.
