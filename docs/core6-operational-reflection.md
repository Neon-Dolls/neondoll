# Core 6 operational L3 Reflection

L3 Reflection is experiential cognition executed by the existing DollMind
Scheduler and bounded CognitiveExecution engine. It uses the configured
reflection inference profile, fresh ContextBuilder state, the ordinary
authorized ToolExecutor, Memory tools, and selectively loaded Skills. It is
not a daemon, transcript summarizer, maintenance job, or second agent loop.

## Pulse lifecycle

Core records bounded operational facts from correlated tool outcomes and
explicit Skill selection/outcome records. Each fact has a stable ID, kind,
short summary, timestamp, revision, bounded occurrence count, and deterministic
pressure weight. Pulse retains at most 32 unprocessed entries and limits each
summary to 512 bytes. Exact repetitive tool outcomes are coalesced. At
capacity, a deterministic significance/recency rule admits stronger new
evidence and retains displaced or lower-significance contributions in one
bounded overflow entry. Counts saturate rather than grow without limit. All
entries and their combined pressure are persisted in the existing per-Doll
Pulse checkpoint.

Admission also records a bounded FIFO window of 256 evidence identities and
content fingerprints in that checkpoint. Within this window, replaying an
admitted experience is a no-op even after its visible record was coalesced,
absorbed into overflow, displaced, or settled. Conflicting reuse of an
identity is rejected. The receipt contains no experience text beyond the
digest, and the window does not grow indefinitely; after a receipt ages out,
replaying that old identity may contribute again. Evidence admission and its
receipt are one checkpoint update, so a failed write commits neither.

Every created or updated evidence snapshot receives a revision from one
durable, monotonically increasing per-Doll sequence. The overflow entry has a
reserved ID, but each generation and update receives a new revision. Ordinary
evidence recreated after removal does too. Consequently an exact `(ID,
revision)` settlement reference never identifies a later snapshot, including
after restart.

Several low-grade outcomes can therefore contribute to an autonomous wake.
The normal cooldown, occupancy guard, stochastic admission, and Cognitive
Budget inhibition remain authoritative. The wake presents facts—not an
interpretation—to L1 Orient. Orient chooses `reflect`, `plan`, or `none`; a
nonzero reflective pressure never forces L3.

Inference completion does not settle evidence. A structured Reflection result
must explicitly name the exact presented ID and revision and mark it
`processed` or deliberately `dismissed`. Natural-language results and omitted
entries settle nothing. Unknown, duplicate, stale-in-the-response, or
unpresented references are rejected. Declined, failed, cancelled, and
incomplete cognition leaves evidence durable. Recording, correlated updates,
and settlement update the checkpoint transactionally; failed persistence
restores the prior in-memory snapshot. If evidence is coalesced or updated
while Reflection is running, settlement of the older presented revision does
not remove the newer contribution.

There is one settlement owner for each Reflection. Pulse commits explicit
decisions from a Pulse-originated Reflection after DollMind returns them.
Direct, Orient-, Plan-, and Intention-associated Reflection commits through
the existing Pulse evidence recorder before returning. DollMind reports that
commit in its outcome so Pulse cannot apply it again. In every path the
decision is validated against the exact presented snapshot and is persisted
once; a persistence failure is surfaced and leaves the evidence unchanged.

```text
observable outcomes / explicit Skill selection records
                         |
                         v
            bounded reflective evidence
                         |
                         v
      Pulse pressure + cooldown + budget + occupancy
                         |
                         v
                 spontaneous wake
                         |
                         v
              L1 chooses none/plan/L3
                         |
                         v
       L3 explicitly settles selected ID/revisions
```

## Reflection behavior

Reflection receives current Soul, active Self, Goals, Intentions, recent Core
memory references, and the bounded wake evidence through the shared Context
Builder. It may use provider-neutral Recall and Remember, discover and load
Skills, author/revise/retire Skills, or take other actions through existing
ActionPolicy, PermissionRequest, Body Guard, and host constraints. Reflection
tools have the same limits and authority as every other cognitive surface.

Ordinary Interaction may explicitly invoke `core.cognition__reflect` through
the same ToolExecutor. The operation is available only at the Interaction
response boundary; Orient and Plan use their existing structured cognition
selection, preventing recursive L3 calls or a second execution pipeline.
Orient may choose Reflection for internal or external events; event origin does
not require an unnecessary L2 Planning step. An unresolved Intention that asks
for future cognition during Reflection is rescheduled through its existing
identity rather than being completed or duplicated.

Natural-language reflection is not automatically stored. Reflection may
explicitly return the documented structured future-cognition envelope; Core
then materializes a normal durable Intention using the existing validation,
persistence, wake, and Planning lifecycle. This is not a Reflection queue.

## Skill selection records

When multiple Skills are viable, `core.skills__record_selection` can retain a
validated `Skill.SelectionRecord` containing the task reference, cognitive
surface, selected identity/revision, considered alternatives, a short explicit
summary, and an observable outcome. Creation returns a stable selection
reference. A later cognitive run can attach an observable outcome to that exact
reference without replacing the selected Skill, alternatives, or decision
summary. The revision-checked update survives restart; unknown, displaced, or
already-settled references fail explicitly. The record remains bounded
reflective evidence, never hidden reasoning or execution authority, and is
removed only by explicit Reflection settlement.

## Boundaries and remaining limitations

- Operational evidence currently comes from correlated cognitive tool results
  and explicit Skill selection/outcome records. Core does not classify prose,
  infer correction significance from keywords, or maintain an experience
  archive.
- Memory processing uses the portable Recall/Remember contract. Provider-native
  consolidation remains provider-owned and is not fabricated by Core.
- Production relationship mutation is not introduced. Existing identity,
  Primary Peer, and authority state remain outside forgettable Memory.
- L4 Dream, automatic Self rewriting, mandatory post-action Reflection, and a
  Reflection-specific schedule or cooldown are intentionally absent.
