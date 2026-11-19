# Unified Subscription Policy Form Design

## Intent

Simplify the Clash/Surge form editor so it exposes only policy groups and routing rules. The complete subscription configuration remains available and editable in source mode.

## Chosen approach

- Remove the shared title, description, default policy, Clash mixed port, and Surge log-level controls from form mode only.
- Preserve those fields in the configuration model, API payloads, source rendering, source parsing, validation, and saving.
- Place policy groups and routing rules inside one shared panel, with separate internal headings and their existing actions.
- Keep generated client formats and source mode unchanged.

## Alternatives considered

- Deleting the fields from the configuration model was rejected because it would make source configuration incomplete and break compatibility.
- Keeping separate outer panels was rejected because the requested UI calls for one configuration container.

## Verification

- Form mode does not render the hidden basic controls.
- Source mode still renders the complete source returned by the API.
- Policy group and rule controls remain functional inside one outer panel.

