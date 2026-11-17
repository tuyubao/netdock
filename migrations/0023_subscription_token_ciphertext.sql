ALTER TABLE subscription_tokens ADD COLUMN token_ciphertext BLOB;
ALTER TABLE subscription_tokens ADD COLUMN token_nonce BLOB;
ALTER TABLE subscription_tokens ADD COLUMN token_key_version INTEGER;
