# Core 6 M10.4 full DollCard migration

`DollCard.EncodeFullV2` and `DollCard.RestoreFullV2` are the unified production
entry points. They compose the M10.1 Skill, M10.2 state/Memory, and M10.3
Peer/authority/Secrets owners; they do not define a second persistence model.
The writer buffers and validates the complete ZIP before exposing bytes. The
restore preflights every owned section before its first mutation, uses the
state/Memory restore checkpoint, and reports `complete` only after state,
Memory, Peer/authority, Skills, extensions, and opaque optional sections have
committed. An identical archive is resumable and idempotent. A different card
conflicts with a staged or existing Doll.

Full archives use `coverage.mode = "full"`. Partial v2 cards remain usable by
their explicit slice importer but are rejected by the full restore path. V1 is
still readable and is reported as unrepresented rather than being presented as
a full restore. Unknown optional indexed sections and their payload bytes are
retained as opaque, non-executable state and included in a later export.
Unknown required sections fail before restore.

Extension data is portable Doll state and is stored in the Doll row. It is not
installation configuration. Raw Interaction transcripts, Session history,
historical tool exchanges, compacted prompts, Gateway/Body configuration, and
host credentials are never included.

## Safety and recovery

Memory is imported through the configured provider and Intentions remain
`requires_review` until the provider's completed outcomes establish that
consequential evidence was retained without a lossy transformation. Skills are
restored byte-for-byte; desired activation is re-evaluated against destination
capabilities. Approval consumptions and the authority high-water mark are
carried by the M10.3 handler. Imported authentication and authority assertions
remain quarantined, so grants cannot become effective merely by serialization
and unresolved prohibitions continue to fail closed.

Primary allegiance is preserved as the same logical Peer and is never reset by
restore. The current M10.3 credential representation intentionally contains
metadata, not passphrase verifiers or TOTP seeds. Consequently a clean
destination reports `requires_destination_setup`; operational recovery requires
fresh destination authentication plus the source-authenticated,
operation-bound continuity proof described in the Peer portability contract.
Producing and consuming that offline recovery proof is the remaining release
limitation: it cannot be replaced by administrator access, archive possession,
or a unilateral allegiance reset.

## Standalone tooling follow-up

Once the recovery-proof envelope is finalized, standalone DollCard tooling
must call these same entry points, surface slice reports and limitations
verbatim, use restrictive file permissions, and avoid logging archive payloads.
It must not reimplement ZIP validation or treat a partial card as a complete
migration.
