# Core 6 Skill and DollCard contracts

Core 6 M10.1 adds an explicit DollCard v2 archive path for validated copying
and native Skill transfer. The existing `DollCard.Encode` and
`DollCard.Decode` entry points remain the version 1 compatibility path; v2 is
selected explicitly through `ReadArchive`, `WriteArchiveV2`,
`EncodeSkillsV2`, and `ImportSkillsV2`.

## Portable Agent Skills

`Core/Skill` uses a standard Agent Skills directory rooted at `SKILL.md`.
NeonDoll does not replace Agent Skills frontmatter or directory semantics.
The Core catalog descriptor adds only portable orchestration metadata: stable
ID and revision, concise name and description, relative installation
directory, dependencies, compatibility requirements, and desired activation.

A portable Skill package contains every file below that root, with relative
path, exact bytes, and SHA-256 integrity. Scripts, references, assets, and
unknown future Agent Skills resources are retained without interpretation.
Paths must be canonical relative slash paths; absolute paths, traversal,
backslashes, duplicate files, duplicate Skill IDs/directories, malformed
metadata, and integrity failures are rejected. Transfer validation is bounded
by Skill, file, and byte counts.

Installation and activation are separate. An imported Skill remains installed
when dependencies are missing, but resolves to `dormant` with explicit missing
dependencies. It is never discarded merely because a runtime, Plugin,
capability, credential, or permission is unavailable. Import does not consult
the original Package Source.

Skills are knowledge, not execution grants. `SKILL.md` instructions, scripts,
and fields such as `allowed-tools` remain untrusted Skill content and cannot
modify ActionPolicy, Body Guard, host capabilities, or external consent.

## Selective loading

The `Catalog` contract separates concise `Discover` results from explicit
`Load` of one selected revision and requested resources. This prevents a Skill
catalog from becoming automatic context injection. The same contract supports
Interaction, Orient, Plan, and Reflection. `SelectionRecord` retains only the
task reference, selected revision, considered alternatives, a short explicit
summary, and observable outcome; it is not a hidden chain-of-thought journal.
Skill discovery, selective loading, acquisition, and authoring are implemented
by the native Skill Manager. DollCard transfer uses that same catalog rather
than a second Skill registry.

## DollCard version 2 index

`DollCard.IndexV2` is the proposed integer format revision for `card.json`.
Every portable section has an ID, kind, schema version, required flag,
an explicit empty marker, compatibility requirements, and complete file list
with relative path, declared size, and SHA-256. A present section with
`"empty": true` is intentionally empty only when that section is covered by
the archive. It is not equivalent to an omitted section; `"empty": false`
requires at least one entry. The optional top-level `coverage` marker is
`full`, or `partial` with an explicit list of represented section IDs. An
absent marker retains the original full-v2 meaning for existing cards. Empty
sections outside a partial archive's represented set are unrepresented, not
assertions that the Doll has no state in those areas. The index defines:

- identity;
- Soul and the latest active Self;
- Avatar and Preferences;
- existing Doll-owned Secrets;
- the Skill catalog and complete Skill directory payloads;
- MemoryRecord v1 JSONL segments exported by the selected Memory Provider;
- Peer identities, Primary Peer lifecycle, and Doll-authored relationship
  descriptions;
- authority decisions, delegations, revocations, and one-time consumption
  history;
- Drives, Goals, and durable Intentions;
- portable extension data; and
- legacy Owner and Auth data needed for explicit migration.

All known portable areas are required index sections, even when empty. This
prevents a syntactically valid v2 card from appearing compatible after silently
omitting an area. Legacy Owner data is migration evidence, not an automatic
Primary Peer designation. Legacy Auth data is migration evidence, not an
active credential or authority grant.

Representative paths include `skills/catalog.json`, `skills/<dir>/SKILL.md`,
`memories/*.jsonl`, `peers/identities.json`,
`peers/primary-events.json`, `peers/descriptions/*.json`, and separate
authority decision/delegation/consumption files. Paths are index data rather
than hard-coded production extraction behavior.

Version 2 validation rejects traversal, non-canonical or duplicate ZIP paths,
unindexed ZIP entries, duplicate known sections, malformed hashes,
unsupported schema versions, size mismatches, and bounded decompression
violations. `ReadArchive` validates the complete ZIP and every indexed byte
before returning state that an importer can apply. The default v2 bound is 64
sections, 4,096 entries, and 64 MiB of declared/decompressed payload. Callers
may supply a smaller bound. The same byte bound is applied to serialized
`card.json` before the writer emits ZIP bytes and when the reader opens it.
ZIP contents are never extracted to caller-chosen paths.

`CopyArchiveV2` is a validating copy operation. It retains unknown optional
sections, unknown JSON fields, and their exact indexed payload bytes. Unknown
required sections are retained by copying but reported as incompatible and
cause `ImportSkillsV2` to stop before modifying the Skill catalog.
Coverage metadata is retained as indexed card data, so a validating copy of a
partial card cannot become eligible for full restore.

## Compatibility and import reporting

- Version 1 remains a legacy input for the existing reader. Missing v2
  authority is reported as `unknown/unrepresented`, never allow or prohibit.
- A partial v2 card produces a degraded compatibility report with
  `full_restore_eligible: false` and an explicit `section_unrepresented` issue
  for every uncovered section. A section-specific importer may accept a
  partial card only when its own section is represented.
- `IndexV2`, `SectionIndex`, and `ArchiveEntry` retain unknown fields as opaque
  `json.RawMessage` values. Decode/encode preserves their JSON values,
  including nested objects and arrays, without assigning semantics. JSON
  whitespace and object-key ordering may change; the semantic value does not.
  Duplicate keys at any nesting level are rejected because choosing one value
  would make preservation ambiguous.
- Unknown optional sections remain compatible when their complete index and
  payload can be preserved. Unknown required sections are incompatible with
  activation or interpretation, but their metadata, entry references, and
  payloads remain preservable. Unknown data never becomes authority,
  execution permission, or trusted instructions.
- `PreserveIndexedPayloads` is the contract-level payload pass-through helper:
  it verifies every referenced size and digest and returns independent copies
  under identical archive paths. This proves path-and-byte preservation for
  in-memory fixtures and is also used by the production v2 ZIP writer.
- If an extension field contains invalid or duplicate-key JSON, collides with
  a known field, or an indexed payload is absent or fails integrity, encoding
  or pass-through fails explicitly rather than producing a lossy card.
- Missing dependencies yield an installed, dormant Skill.
- Skill path conflicts and integrity failures are explicit rejection results.
- Unverifiable authority records are retained as
  `requires_verification`; they are never silently activated or discarded.
- Memory import uses the M1.1 outcomes so transformations and rejections remain
  explicit.
- Missing or unusable credentials remain portable but report
  `requires_setup`; they are availability failures, not permission denials.
- Unavailable destination capabilities do not erase Skill contents.

The M10.1 Skill exporter writes every required section and persists partial
coverage with only `skills` represented. Reopening the ZIP therefore reports
identity, Soul, Self, Avatar, Preferences, Secrets, Memories, Peers,
authority, Drives, Goals, Intentions, extensions, and legacy sections as
`unrepresented`; the Go return report is only a convenience. Live Peer and
authority migration remains reserved for later slices; retained Memory is
covered by the separate M10.2 exporter below.

M10.2 adds a separate partial exporter for `identity`, `soul`, `self`,
`avatar`, `preferences`, `memories`, `drives`, `goals`, and `intentions`.
Its state, retained-Memory transport, and safe Intention continuation rules are
documented in `docs/core6-dollcard-state-memory.md`. It does not change the
M10.1 Skill archive or treat an unrepresented Skill section as an empty
catalog.

The index contains Doll-owned state only. Provider endpoints, local paths,
extension installations, host credentials, runtime caches, and other
installation configuration remain outside DollCard.

## Native Skill round-trip

`EncodeSkillsV2` snapshots the complete native catalog: descriptors, stable
revision, desired activation, dependencies and compatibility requirements,
`SKILL.md`, scripts, references, binary assets, and any other bounded regular
files. Relative paths and file bytes are preserved exactly. Import validates
all packages in staging and rejects path or ID conflicts before publishing any
directory. A failed multi-Skill import therefore leaves the destination
catalog unchanged.

Import is offline and does not consult the originating Package Source. The
destination catalog evaluates dependencies against its own environment. A
Skill whose desired activation cannot be met remains installed and dormant;
its files are not discarded. Importing knowledge does not grant capabilities
or change ActionPolicy, Body Guard, host authorization, or credentials.

Production startup evaluates `capability` dependencies against capabilities
that the destination Body registry currently marks available. A dependency
kind Core cannot verify, a missing capability, or a constraint for which Core
has no verifier is unavailable. Core does not optimistically activate such a
Skill. `Discover` and `Load` repeat this destination evaluation against the
live registry, so a Skill can become active when a remote Body connects and
dormant again when it disconnects without rebuilding the catalog. Reopening
the catalog preserves the Skill's requested activation and exact directory
bytes. Availability never grants execution authority: ActionPolicy and Body
Guard still evaluate every attempted operation.

Version 1 cards remain readable. Because v1 cannot represent a complete native
Skill directory, the v2 Skill importer reports Skills as `unrepresented` and
does not manufacture an empty catalog.

## Known compatibility limitations

The version 1 implementation uses a minimal `{ "version": 1 }` index,
structured `self/self.json`, legacy `owner/owner.md`, Core 1 memory items, and
does not encode complete Skill directories, Secrets, Peer state, or authority.
M10.1 does not reinterpret those omissions. V2 Peer verification, authority,
Memory Provider transfer, whole-container confidentiality/authenticity, and a
complete Core state export/apply coordinator remain follow-up work. Archive
validation is bounded but currently buffers each accepted payload in memory;
the 64 MiB default bounds that cost.
