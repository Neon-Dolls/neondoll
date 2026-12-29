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
that authentication at the export boundary. After the final archive is
validated, Core writes a separate mode-0600 recovery artifact containing the
original Doll ID, logical Primary ID, recovery ID, canonical archive digest and
salted Argon2id verifier, protected by an HMAC derived from the independently
held proof. The card, artifact and proof must be held separately where the
operator's threat model requires it; card possession alone is insufficient and
editing either file breaks their binding.

The production restore command authenticates the validated archive before its
first destination write. It requires the separately stored artifact and proof;
the artifact MAC binds the exact canonical archive digest, Doll ID, recovery
ID, and logical Primary ID to recovery metadata inside the archive. Removing
allegiance or embedded recovery metadata therefore fails authentication rather
than turning the archive into a new Doll. Applying an untrusted card as a
template is a distinct, non-migration operation and cannot claim continuity or
import Primary authority.

The destination accepts recovery only when the persisted migration digest
matches the artifact and a fresh trusted Gateway observation identifies the
exact destination account being bound. The destination Gateway/account may
differ from the source coordinates: continuity comes from the independently
held artifact and proof, while current account control comes from destination
authentication. Recovery creates one destination credential and binding for
the already-active logical Primary. It is single-use, does not alter allegiance,
and offers no administrator override.

## Durable activation lifecycle

Full restore is a durable state machine: `restoring`, `awaiting_recovery`, then
`active`. Each independently committed section is checkpointed. While awaiting
recovery the daemon starts only a Gateway ingress that records normal trusted
authentication. The Gateway adapter strips text and media before writing a
recovery-mode inbound record to its durable queue. Every message is terminally
acknowledged after that observation is durable; its content is neither
interpreted nor retained as Doll history or Gateway state.
Recovery proofs and replacement credentials never traverse this queue. They are
supplied locally to `neondollcard recover` together with the resulting evidence
ID. The recovery daemon constructs no cognition, ToolExecutor, Body runtime,
permission replay, autonomous scheduler, normal chat, or Primary bootstrap.

Run `neondollcard recovery-evidence -config config.json` on the destination
to list fresh observations. The command opens SQLite read-only and shows
the evidence ID, Gateway instance, platform (account namespace), account
subject and expiry. Check those coordinates and pass the intended ID with
`neondollcard recover -evidence-id`. Core commits each recovery update ID
with its observation, so retrying the update after an interrupted Gateway
acknowledgement leaves both its authentication time and expiry unchanged.
Those facilities remain unavailable until the migration is `active`. An interruption leaves the
destination blocked after restart; replaying the identical archive resumes its
remaining stages. A conflicting archive is rejected. Pending Intentions are
also marked `requires_review`, so activation does not recreate a source-local
permission continuation or automatically repeat a consequential action.

Reports deliberately separate three questions: archive `coverage` says whether
the card represents the full contract, `data` says which restore stages and
provider records completed, and `operational` says whether this installation is
ready to run. Memory rejection, unsupported content, incomplete streams, and
lossy transformation make data restoration incomplete and prevent activation.

Imported authority remains quarantined. `core.peers__pending_imported_authority`
allows inspection; the authenticated current Primary may use
`core.peers__resolve_imported_authority` to dismiss a record or link it to a
separately issued destination decision for the exact same scope. The imported
record is never activated in place. Destination-authenticated resolution
history is exported as provenance and becomes quarantined again on the next
destination. This preserves an A → B → C audit trail without letting B's local
verification establish trust on C. Versioned quarantine envelopes are decoded
as sets; supersession is allowed only when the destination decision matches
every represented version's exact scope.

## Production administration

`neondollcard export`, `restore`, `recover`, and `status` call the same unified
entry points and SQLite lifecycle used by the daemon. Credential and recovery
values are read from named environment variables, never command-line arguments
or result payloads. Export and restore require `-recovery-artifact`; restore
also requires the independent proof and authenticates the archive before
mutation. Offline recovery proceeds by obtaining fresh evidence through the
daemon's authenticated recovery-only Gateway, then invoking the local `recover`
command. The command cannot manufacture an observation. Ordinary or malformed
messages and invalid/revoked associations are terminal once their observation
is durable; persistence and Gateway runtime failures before that boundary are
retryable. Export writes mode-0600 temporary
files, synchronizes them, and publishes them atomically. V1 and partial v2 cards remain readable but are
reported as ineligible for this full restore path.
