# Recoverable Subscription URL Design

## Intent

The personal portal must always show the user's current subscription record, keep the URL visually hidden, allow copying Clash and Surge URLs after reload or on another device, and show when the current token was created. Regeneration replaces the current token and invalidates the previous URL.

## Security model

- Public resolution continues to use the existing purpose-isolated HMAC; plaintext lookup is never introduced.
- The same random token is additionally encrypted with a separate HKDF-derived key and token-ID-bound AAD.
- Only the authenticated owner portal API returns complete URLs; administrator token lists remain redacted.
- Legacy active rows contain no recoverable plaintext. On the owner's first portal subscription read, rotate that row atomically to a recoverable token and revoke the legacy row.
- API responses and UI do not render the URL text; copy buttons write it directly to the clipboard.

## UI

Show one current subscription table with format, hidden address, creation time, and copy action. “重新生成” rotates the current token, reloads the row, and replaces both copy targets.

## Failure behavior

If encryption, decryption, rotation, or clipboard write fails, report an error and never claim the link was copied. Unknown/revoked tokens continue to return the indistinguishable public 404.
