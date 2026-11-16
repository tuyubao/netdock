# Traffic Summary Design

The traffic page has two sections only. The first is a compact node summary showing one-minute average uplink/downlink bandwidth and uploaded, downloaded, and total ledgered traffic for the selected range. The second is the existing searchable user ranking table. The bar chart is removed.

Bandwidth metrics refresh every 10 seconds from a separate one-minute query. Range totals and user ranking refresh only on initial entry, range changes, or manual refresh. Ledger integrity remains visible as a compact status inside the summary rather than a standalone banner.
