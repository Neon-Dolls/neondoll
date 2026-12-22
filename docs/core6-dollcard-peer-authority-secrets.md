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
resolver or authority history. Consequently an expired, revoked, consumed, or
unverified grant cannot become effective after import. The authority clock
high-water mark is restored independently so wall-clock rollback cannot make
old time-bounded material valid again.

Doll-owned `Secrets` are portable knowledge and are restored as canonical Doll
state. Peer passphrase verifiers and protected TOTP seeds are installation
credentials, not Doll knowledge: only credential ownership/method metadata is
portable and each item is reported as `requires_setup`. No verifier or seed is
written to the card. Legacy Owner and Auth material is retained as provenance
only and never establishes Peer identity, Primary allegiance, or authority.

Import validates all five represented sections before beginning one SQLite
write transaction. The first import requires empty destination Peer/allegiance
state and non-conflicting Secrets. Repeating the identical archive is
idempotent; a different archive conflicts. Unknown indexed optional sections
remain opaque in the generic v2 reader/copy path.

M10.4 will compose this slice with state, Memory, and Skills into complete Core
export/restore entry points. M10.3 deliberately does not reverify accounts,
reenroll Peer credentials, or activate imported authority records.
