# Portal and Admin Layout Design

## Intent

Make the subscription URL section visually consistent with NetDock's standard tables and move creation forms out of the client-download and announcement pages so their default state is clean and list-focused.

## Goals

- Render subscription URLs with the standard table shell, header, row spacing, and action-button styling while preserving masked URLs, creation time, copying, and regeneration.
- Put client download creation behind an `添加` button and standard modal.
- Put announcement creation behind a `发布` button and standard modal.
- Close and refresh after a successful submission; preserve the open modal and entered values after a failure.

## Non-goals and constraints

- Do not change APIs, database models, deletion behavior, or existing list-card styling.
- Reuse the existing modal and form styles; do not add a new dialog dependency.
- Keep Chinese and English labels through `say()`.

## Approaches

1. **Reuse existing standard components and CSS (selected).** Use the existing modal markup and standard table classes. This is consistent and requires no new dependency.
2. Create page-specific dialog and table components. This adds abstractions for only two small forms and one fixed table, so it is unnecessary.
3. Keep inline forms but visually collapse them. This does not provide the requested click-to-open workflow.

## Behavior

The page header owns the primary action. Activating it opens a focused modal. Cancel or close discards the draft by unmounting the modal. Submission disables its controls while pending. Success closes the modal and reloads the list; failure reports the existing error and leaves the modal and draft intact.
