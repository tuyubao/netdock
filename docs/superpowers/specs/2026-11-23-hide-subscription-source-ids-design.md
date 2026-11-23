# Hide Subscription Source IDs Design

## Intent

Keep Clash and Surge source editors readable by removing NetDock's internal group and rule identifiers from rendered source without changing database identity, final subscriptions, or shared-rule ownership.

## Approach

Rendered Clash YAML omits `x-netdock-id`; rendered Surge text omits `# netdock-id=...`. During parsing, rules reuse the current rule ID at the same position because source editing cannot change shared rules. Policy groups reuse IDs by exact name first and then by the same position, so reordering preserves identity and renaming in place remains stable; genuinely new groups receive generated IDs.

Alternatives rejected: retaining visible metadata fails the UI requirement; position-only matching would exchange identities when groups are reordered.

## Constraints

- Clash and Surge source must contain no `netdock-id` or `x-netdock-id` metadata.
- Existing source documents containing legacy IDs remain parseable.
- Shared rules remain read-only in client source editors.
- No database migration or public subscription-format change.
