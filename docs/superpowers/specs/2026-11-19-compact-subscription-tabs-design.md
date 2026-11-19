# Compact Subscription Tabs Design

## Intent

Replace the wide, stretched subscription client cards with a compact row of equal-width selectors matching the user's red-line annotation.

## Design

- Use a left-aligned wrapping flex row instead of a five-column grid.
- Every selector is exactly `150px` wide and `40px` high.
- Keep the existing order, labels, selection behavior, and blue selected outline.
- Do not stretch selectors to consume unused horizontal space.
- On narrow screens, wrap equal-width selectors onto additional rows.
- Do not change the configuration editor below the selectors.

## Approaches

- Chosen: fixed-width flex items. This directly provides equal widths, left alignment, and natural wrapping.
- Rejected: equal grid columns, because they stretch to fill the row.
- Rejected: content-width buttons, because the labels would produce unequal widths.
