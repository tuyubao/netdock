# Read-only Full Configuration Design

## Intent

The complete-configuration page displays one canonical Xray JSON document. It is an operational view, not an editing surface: inbound and user changes remain owned by their structured pages and automatically appear here after application.

## Behavior

- Render one editor-style panel containing the complete effective JSON.
- The JSON is always read-only; there is no edit, save, apply, or second managed-section panel.
- Keep refresh and loading/error feedback.
- Hide scrollbar chrome throughout the application while preserving wheel, trackpad, touch, keyboard, and programmatic scrolling.

## Approach

Use the existing effective-config GET endpoint and render `content` in one read-only `pre`. This avoids an unnecessary editor dependency and removes the obsolete editable-content workflow from the page. CSS uses standards and WebKit scrollbar rules to hide scrollbar visuals without disabling overflow.

## Non-goals

- Removing the backend apply endpoint or stored editable configuration.
- Changing inbound/user application behavior.
- Preventing content from scrolling.
