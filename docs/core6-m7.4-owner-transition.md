# Core 6 M7.4: Owner transition

Core now has one interpersonal authority source: the current canonical Primary
Peer allegiance recorded by the Peer service. Ordinary Peer recognition,
relationship prose, local administration, Gateway operation, Session routing
ownership, and possession of configuration files do not establish that
authority.

Permission requests retain the canonical Peer ID of the Primary who was the
recipient when the request was created. Presentation and decisions re-check
current allegiance. Release or transfer therefore removes the former
Primary's decision authority without rewriting outstanding requests or
silently attributing them to a successor.

The following deliberate breaking changes have no compatibility shim:

- `DollState.Owner` and the `dolls.owner_json` column are removed.
- Permission request JSON uses `recipient_peer_id` instead of `owner_id`.
- Cognitive approval composition no longer accepts a configured Owner ID; it
  requires the active Primary from the canonical Peer service.
- Transitional protected-Owner identity APIs and local Owner decision
  services are removed.

`Session.Owner` remains the transport-routing owner of a Session. Enrollment
and OwnerControl remain infrastructure-administration concepts. Neither is an
interpersonal authority grant.

When a supported v1 DollCard contains `owner/owner.md`, Core imports the text
as `legacy_owner` provenance only. It never creates a Peer, relationship,
binding, Primary event, credential, or authority record from that content.
Cards emitted from such state may preserve the provenance file for later
inspection.

M8 will add reusable grants and full authority reconciliation. Until then,
protected permission decisions are authorized only against current Primary
allegiance, while the existing one-time and continuation enforcement remains
in place.
