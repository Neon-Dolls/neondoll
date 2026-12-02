# Core 6 autonomous Skill authoring (M4.3)

Core uses one local Agent Skills catalog for externally acquired and
Doll-authored Skills. There is no learning database, authoring agent, or second
catalog. The native catalog implements the mutable `skill.Manager` extension
to the existing discovery/loading contract.

## Cognitive lifecycle

When the configured catalog is mutable, the shared ToolExecutor exposes:

- `core.skills__author` — create a complete Skill revision;
- `core.skills__revise` — atomically replace an expected active revision; and
- `core.skills__retire` — create a new dormant revision without deleting its
  portable contents.

These tools are available through the same bounded multi-step cognition used
by Interaction and Plan. No Reflection run or Peer instruction is required.
The Doll may solve a task, decide that the method is reusable, author it, and
immediately discover and load it in the same cognitive episode.

Author accepts a Markdown instruction body plus complete supporting resources.
Revision replaces the instruction body, preserves omitted resources, upserts
resources named in `resources`, and removes only paths named in
`remove_resources`. A path cannot be both updated and removed. Core constructs
a standard directory rooted at `SKILL.md`; scripts,
references, assets, and binary files remain ordinary portable resources.
Paths, counts, individual sizes, aggregate size, metadata, and instruction
content pass the existing local catalog validation. Traversal enforces the
resource count, per-file size, and aggregate load budget before accumulating
the complete package; `SKILL.md` counts toward the aggregate. Script storage
never executes a script.

## Revisions and provenance

Skill identity is stable and revisions increase monotonically. Revision and
retirement calls include the expected active revision. The final filesystem
swap rechecks that revision while holding the catalog lock, so concurrent or
stale changes fail without replacing the active Skill. Installation stages and
validates the complete directory before the atomic swap; a failed refresh
restores the previous directory and catalog state.

Agent Skills frontmatter remains canonical. Namespaced `metadata` entries
record Doll authorship, concise provenance, revision, revision author, and
active/retired state. Revising an acquired Skill preserves its existing
standard frontmatter and metadata, including source provenance when the
package supplied it. No hidden reasoning trace is recorded.

Only the latest revision is active in the catalog. Retirement retains the
complete directory as a dormant latest revision, survives restart, appears as
dormant during discovery, and cannot be loaded as active guidance.

## Authority and Memory

Skill content is knowledge, never authority. All lifecycle operations cross
the existing ActionPolicy. Loading or authoring instructions cannot grant a
Body capability, host operation, script permission, or permission approval;
later actions still cross ActionPolicy, PermissionRequest, Body resolution,
and Guard.

A successful lifecycle result includes a concise `memory_candidate` and says
that memory was not automatically recorded. Cognition may separately use the
existing provider-neutral Remember tool. Memory unavailability never rolls
back a committed Skill revision.

## Current limits

- Revision requests provide a complete replacement instruction body and a
  simple resource upsert/removal set. Untouched resources are preserved
  byte-for-byte; Core does not maintain revision history.
- Retired Skills are retained locally; an explicit complete revision against
  their latest revision can reactivate them.
- No publishing, marketplace upload, dependency resolver, automatic learning
  trigger, DollCard archive pipeline, or L3 Reflection behavior is added.
