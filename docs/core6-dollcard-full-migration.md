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
restore. Before export, the current Primary authenticates with an enrolled
credential and supplies a separate, high-entropy recovery proof. Core consumes
that authentication at the export boundary and places only a salted Argon2id
verifier and the Primary's portable binding coordinates in the card. The proof
itself must be retained independently; possession of the card is insufficient.
On the clean destination, the proof authorizes creation of one destination
credential and one binding for the already-active logical Primary. Recovery is
single-use, does not alter allegiance, and offers no administrator override.

## Durable activation lifecycle

Full restore is a durable state machine: `restoring`, `awaiting_recovery`, then
`active`. Each independently committed section is checkpointed. Core daemon
startup, initial Primary bootstrap, normal Interaction, and autonomous cognition
remain unavailable until the migration is `active`. An interruption leaves the
destination blocked after restart; replaying the identical archive resumes its
remaining stages. A conflicting archive is rejected. Pending Intentions are
also marked `requires_review`, so activation does not recreate a source-local
permission continuation or automatically repeat a consequential action.

Reports deliberately separate three questions: archive `coverage` says whether
the card represents the full contract, `data` says which restore stages and
provider records completed, and `operational` says whether this installation is
ready to run. Memory rejection, unsupported content, incomplete streams, and
lossy transformation make data restoration incomplete and prevent activation.

## Production administration

`neondollcard export`, `restore`, `recover`, and `status` call the same unified
entry points and SQLite lifecycle used by the daemon. Credential and recovery
values are read from named environment variables, never command-line arguments
or result payloads. Export writes a mode-0600 temporary file, synchronizes it,
and publishes it atomically. V1 and partial v2 cards remain readable but are
reported as ineligible for this full restore path.
