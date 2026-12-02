# Core 6 operational L3 Reflection

L3 Reflection is experiential cognition executed by the existing DollMind
Scheduler and bounded CognitiveExecution engine. It uses the configured
reflection inference profile, fresh ContextBuilder state, the ordinary
authorized ToolExecutor, Memory tools, and selectively loaded Skills. It is
not a daemon, transcript summarizer, maintenance job, or second agent loop.

## Pulse lifecycle

Core records bounded operational facts from correlated tool outcomes and
explicit Skill selection/outcome records. Each fact has a stable ID, kind,
short summary, timestamp, and deterministic pressure weight. Pulse retains at
most 32 unprocessed facts, limits each summary to 512 bytes, combines their
weights using its existing saturating pressure calculation, and persists the
facts in the existing per-Doll Pulse checkpoint.

Several low-grade outcomes can therefore contribute to an autonomous wake.
The normal cooldown, occupancy guard, stochastic admission, and Cognitive
Budget inhibition remain authoritative. The wake presents facts—not an
interpretation—to L1 Orient. Orient chooses `reflect`, `plan`, or `none`; a
nonzero reflective pressure never forces L3.

Evidence is removed only after successful L3 processing. Declined, failed, or
cancelled cognition leaves it durable. Recording and settlement update the
checkpoint transactionally; failed persistence restores the prior in-memory
snapshot. Stable IDs make repeated recording idempotent. Capacity exhaustion
is explicit rather than silently dropping an experience.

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
       successful L3 settles presented evidence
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

Natural-language reflection is not automatically stored. Reflection may
explicitly return the documented structured future-cognition envelope; Core
then materializes a normal durable Intention using the existing validation,
persistence, wake, and Planning lifecycle. This is not a Reflection queue.

## Skill selection records

When multiple Skills are viable, `core.skills__record_selection` can retain a
validated `Skill.SelectionRecord` containing the task reference, cognitive
surface, selected identity/revision, considered alternatives, a short explicit
summary, and an observable outcome. The record is bounded reflective evidence,
never hidden reasoning or execution authority. It is discarded when processed
by successful Reflection and cannot grow into an unlimited journal.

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
