package subscription

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"golang.org/x/crypto/hkdf"

	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/secret"
)

const subscriptionTokenInfo = "netdock/subscription/token/v1"

const tokenColumns = `
	SELECT id, user_id, label, created_at_ms, expires_at_ms, revoked_at_ms, last_used_at_ms
	FROM subscription_tokens`

// TokenService owns the one-way subscription token fingerprint. The plaintext
// token exists only in the response of Create or Rotate.
type TokenService struct {
	db        *sql.DB
	macKey    []byte
	clientKey []byte
	cipher    *secret.Cipher
	now       func() time.Time
}

// NewTokenService derives purpose-isolated HMAC keys from the master key.
func NewTokenService(db *sql.DB, masterKey []byte, now func() time.Time) (*TokenService, error) {
	if db == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "subscription.NewTokenService", "database is required")
	}
	if len(masterKey) != 32 {
		return nil, core.NewError(core.ErrInvalidArgument, "subscription.NewTokenService", "master key must be 32 bytes")
	}
	if now == nil {
		now = time.Now
	}
	macKey, err := deriveKey(masterKey, subscriptionTokenInfo+"/hmac")
	if err != nil {
		return nil, err
	}
	clientKey, err := deriveKey(masterKey, subscriptionTokenInfo+"/client")
	if err != nil {
		return nil, err
	}
	encryptionKey, err := deriveKey(masterKey, subscriptionTokenInfo+"/encrypt")
	if err != nil {
		return nil, err
	}
	tokenCipher, err := secret.NewCipher(encryptionKey, 1)
	if err != nil {
		return nil, err
	}
	return &TokenService{db: db, macKey: macKey, clientKey: clientKey, cipher: tokenCipher, now: now}, nil
}

// Create issues a token for an existing user. The plaintext is returned once.
func (s *TokenService) Create(ctx context.Context, userID, label string, expiresAt *int64, adminID string) (*Token, string, error) {
	const op = "subscription.TokenService.Create"
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, "", core.NewError(core.ErrInvalidArgument, op, "user_id is required")
	}
	label = strings.TrimSpace(label)
	if len(label) > 128 || strings.ContainsAny(label, "\x00\r\n") {
		return nil, "", core.NewError(core.ErrInvalidArgument, op, "label is invalid")
	}
	now := s.now()
	if expiresAt != nil && *expiresAt <= now.UnixMilli() {
		return nil, "", core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrInvalidExpiry)
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE id = ?`, userID).Scan(&exists); err != nil {
		return nil, "", core.NewErrorf(core.ErrUnavailable, op, "read user: %v", err)
	}
	if exists == 0 {
		return nil, "", core.NewErrorf(core.ErrNotFound, op, "user %q does not exist", userID)
	}
	plaintext, err := randomToken()
	if err != nil {
		return nil, "", core.NewErrorf(core.ErrInternal, op, "generate token: %v", err)
	}
	token := &Token{ID: ulid.Make().String(), UserID: userID, Label: label}
	ciphertext, nonce, err := s.cipher.Seal([]byte(plaintext), tokenAAD(token.ID))
	if err != nil {
		return nil, "", core.NewErrorf(core.ErrInternal, op, "encrypt token: %v", err)
	}
	var admin any
	if strings.TrimSpace(adminID) != "" {
		admin = adminID
	}
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO subscription_tokens
				(id, user_id, token_hmac, token_ciphertext, token_nonce, token_key_version, label, created_by_admin_id, created_at_ms, expires_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			token.ID, token.UserID, s.fingerprint(plaintext), ciphertext, nonce, s.cipher.KeyVersion(), token.Label, admin, now.UnixMilli(), expiresAt); err != nil {
			return err
		}
		return scanToken(tx.QueryRowContext(ctx, tokenColumns+` WHERE id = ?`, token.ID), token)
	})
	if err != nil {
		return nil, "", core.NewErrorf(core.ErrUnavailable, op, "store token: %v", err)
	}
	return token, plaintext, nil
}

// Rotate revokes the old token and issues a new one in one transaction.
func (s *TokenService) Rotate(ctx context.Context, tokenID, adminID string) (*Token, string, error) {
	const op = "subscription.TokenService.Rotate"
	now := s.now()
	var old Token
	err := scanToken(s.db.QueryRowContext(ctx, tokenColumns+` WHERE id = ?`, tokenID), &old)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrTokenNotFound
	}
	if err != nil {
		return nil, "", core.NewErrorf(core.ErrUnavailable, op, "read token: %v", err)
	}
	if old.Revoked() || old.Expired(now) {
		return nil, "", ErrTokenNotFound
	}
	plaintext, err := randomToken()
	if err != nil {
		return nil, "", core.NewErrorf(core.ErrInternal, op, "generate token: %v", err)
	}
	created := &Token{ID: ulid.Make().String(), UserID: old.UserID, Label: old.Label}
	ciphertext, nonce, err := s.cipher.Seal([]byte(plaintext), tokenAAD(created.ID))
	if err != nil {
		return nil, "", core.NewErrorf(core.ErrInternal, op, "encrypt token: %v", err)
	}
	var admin any
	if strings.TrimSpace(adminID) != "" {
		admin = adminID
	}
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE subscription_tokens SET revoked_at_ms = ?
			WHERE id = ? AND revoked_at_ms IS NULL`, now.UnixMilli(), tokenID)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed != 1 {
			return ErrTokenNotFound
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO subscription_tokens
				(id, user_id, token_hmac, token_ciphertext, token_nonce, token_key_version, label, created_by_admin_id, created_at_ms, expires_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			created.ID, created.UserID, s.fingerprint(plaintext), ciphertext, nonce, s.cipher.KeyVersion(), created.Label, admin, now.UnixMilli(), old.ExpiresAtMs); err != nil {
			return err
		}
		return scanToken(tx.QueryRowContext(ctx, tokenColumns+` WHERE id = ?`, created.ID), created)
	})
	if err != nil {
		if errors.Is(err, ErrTokenNotFound) {
			return nil, "", ErrTokenNotFound
		}
		return nil, "", core.NewErrorf(core.ErrUnavailable, op, "rotate token: %v", err)
	}
	return created, plaintext, nil
}

// Current returns the newest active token and its owner-recoverable plaintext.
// A legacy active row without ciphertext is rotated once so future reads are recoverable.
func (s *TokenService) Current(ctx context.Context, userID, actorID string) (*Token, string, error) {
	const op = "subscription.TokenService.Current"
	for attempt := 0; attempt < 2; attempt++ {
		var token Token
		var ciphertext, nonce []byte
		var keyVersion sql.NullInt64
		var expires, revoked, used sql.NullInt64
		err := s.db.QueryRowContext(ctx, `SELECT id,user_id,label,created_at_ms,expires_at_ms,revoked_at_ms,last_used_at_ms,
			token_ciphertext,token_nonce,token_key_version FROM subscription_tokens
			WHERE user_id=? AND revoked_at_ms IS NULL AND (expires_at_ms IS NULL OR expires_at_ms>?)
			ORDER BY created_at_ms DESC LIMIT 1`, strings.TrimSpace(userID), s.now().UnixMilli()).Scan(
			&token.ID, &token.UserID, &token.Label, &token.CreatedAtMs,
			&expires, &revoked, &used, &ciphertext, &nonce, &keyVersion)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrTokenNotFound
		}
		if err != nil {
			return nil, "", core.NewErrorf(core.ErrUnavailable, op, "read current token: %v", err)
		}
		if expires.Valid {
			token.ExpiresAtMs = &expires.Int64
		}
		if used.Valid {
			token.LastUsedAtMs = &used.Int64
		}
		if len(ciphertext) == 0 || len(nonce) == 0 || !keyVersion.Valid {
			rotated, plaintext, rotateErr := s.Rotate(ctx, token.ID, actorID)
			if rotateErr == nil {
				return rotated, plaintext, nil
			}
			if errors.Is(rotateErr, ErrTokenNotFound) {
				continue
			}
			return nil, "", rotateErr
		}
		if int(keyVersion.Int64) != s.cipher.KeyVersion() {
			return nil, "", core.NewError(core.ErrUnavailable, op, "token encryption key version is unavailable")
		}
		plaintext, err := s.cipher.Open(ciphertext, nonce, tokenAAD(token.ID))
		if err != nil {
			return nil, "", core.NewError(core.ErrUnavailable, op, "decrypt current token")
		}
		return &token, string(plaintext), nil
	}
	return nil, "", core.NewError(core.ErrUnavailable, op, "current token changed concurrently")
}

// Recover returns the encrypted plaintext for one token so an authorized
// operator can copy its masked subscription URL. Legacy rows without
// recoverable ciphertext remain unavailable instead of being rotated.
func (s *TokenService) Recover(ctx context.Context, tokenID string) (string, error) {
	const op = "subscription.TokenService.Recover"
	var ciphertext, nonce []byte
	var keyVersion sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT token_ciphertext,token_nonce,token_key_version
		FROM subscription_tokens WHERE id=? AND revoked_at_ms IS NULL
		AND (expires_at_ms IS NULL OR expires_at_ms>?)`, strings.TrimSpace(tokenID), s.now().UnixMilli()).Scan(&ciphertext, &nonce, &keyVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrTokenNotFound
	}
	if err != nil {
		return "", core.NewErrorf(core.ErrUnavailable, op, "read token: %v", err)
	}
	if len(ciphertext) == 0 || len(nonce) == 0 || !keyVersion.Valid || int(keyVersion.Int64) != s.cipher.KeyVersion() {
		return "", core.NewError(core.ErrUnavailable, op, "token is not recoverable")
	}
	plaintext, err := s.cipher.Open(ciphertext, nonce, tokenAAD(strings.TrimSpace(tokenID)))
	if err != nil {
		return "", core.NewError(core.ErrUnavailable, op, "decrypt token")
	}
	return string(plaintext), nil
}

// Revoke invalidates a token. Revoking an already revoked token is a no-op.
func (s *TokenService) Revoke(ctx context.Context, tokenID string) error {
	const op = "subscription.TokenService.Revoke"
	if strings.TrimSpace(tokenID) == "" {
		return core.NewError(core.ErrInvalidArgument, op, "token id is required")
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE subscription_tokens SET revoked_at_ms = ?
		WHERE id = ? AND revoked_at_ms IS NULL`, s.now().UnixMilli(), tokenID)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "revoke token: %v", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "count revoked token: %v", err)
	}
	if changed == 0 {
		var exists int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM subscription_tokens WHERE id = ?`, tokenID).Scan(&exists); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "read token: %v", err)
		}
		if exists == 0 {
			return ErrTokenNotFound
		}
	}
	return nil
}

// List returns at most 100 tokens of a user, or of every user when userID is
// empty.
func (s *TokenService) List(ctx context.Context, userID string) ([]Token, error) {
	const op = "subscription.TokenService.List"
	query := tokenColumns
	args := []any{}
	if strings.TrimSpace(userID) != "" {
		query += ` WHERE user_id = ?`
		args = append(args, strings.TrimSpace(userID))
	}
	query += ` ORDER BY created_at_ms DESC LIMIT 100`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read tokens: %v", err)
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var token Token
		if err := scanToken(rows, &token); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan token: %v", err)
		}
		out = append(out, token)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read tokens: %v", err)
	}
	return out, nil
}

// Find returns the stored metadata of a token by ID without requiring the
// plaintext. It is used by administrator preview and listing.
func (s *TokenService) Find(ctx context.Context, tokenID string) (*Token, error) {
	const op = "subscription.TokenService.Find"
	var token Token
	err := scanToken(s.db.QueryRowContext(ctx, tokenColumns+` WHERE id = ?`, tokenID), &token)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTokenNotFound
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read token: %v", err)
	}
	return &token, nil
}

// Resolve maps a plaintext token to its stored row. Unknown, expired and
// revoked tokens return the same error.
func (s *TokenService) Resolve(ctx context.Context, plaintext string) (*Token, error) {
	const op = "subscription.TokenService.Resolve"
	if strings.TrimSpace(plaintext) == "" {
		return nil, ErrTokenNotFound
	}
	fingerprint := s.fingerprint(plaintext)
	var token Token
	var stored string
	var expires, revoked, used sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, label, created_at_ms, expires_at_ms, revoked_at_ms,
		       last_used_at_ms, token_hmac
		FROM subscription_tokens WHERE token_hmac = ?`, fingerprint).Scan(
		&token.ID, &token.UserID, &token.Label, &token.CreatedAtMs,
		&expires, &revoked, &used, &stored)
	if expires.Valid {
		token.ExpiresAtMs = &expires.Int64
	}
	if revoked.Valid {
		token.RevokedAtMs = &revoked.Int64
	}
	if used.Valid {
		token.LastUsedAtMs = &used.Int64
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTokenNotFound
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read token: %v", err)
	}
	if subtle.ConstantTimeCompare([]byte(stored), []byte(fingerprint)) != 1 ||
		token.Revoked() || token.Expired(s.now()) {
		return nil, ErrTokenNotFound
	}
	return &token, nil
}

// MarkUsed records usage metadata. It stores only a keyed digest of the
// client description, never the raw User-Agent or address.
func (s *TokenService) MarkUsed(ctx context.Context, tokenID, userAgent, clientIP string) {
	if tokenID == "" {
		return
	}
	digest := s.clientDigest(userAgent + "\n" + clientIP)
	_, _ = s.db.ExecContext(ctx, `
		UPDATE subscription_tokens SET last_used_at_ms = ?, last_client_hash = ?
		WHERE id = ?`, s.now().UnixMilli(), digest, tokenID)
}

func (s *TokenService) clientDigest(value string) string {
	mac := hmac.New(sha256.New, s.clientKey)
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *TokenService) fingerprint(plaintext string) string {
	mac := hmac.New(sha256.New, s.macKey)
	mac.Write([]byte(plaintext))
	return hex.EncodeToString(mac.Sum(nil))
}

func tokenAAD(tokenID string) []byte {
	return []byte("netdock/subscription/token-cipher/v1\x00" + tokenID)
}

func scanToken(row interface{ Scan(...any) error }, token *Token) error {
	var expires, revoked, used sql.NullInt64
	if err := row.Scan(&token.ID, &token.UserID, &token.Label, &token.CreatedAtMs,
		&expires, &revoked, &used); err != nil {
		return err
	}
	if expires.Valid {
		token.ExpiresAtMs = &expires.Int64
	}
	if revoked.Valid {
		token.RevokedAtMs = &revoked.Int64
	}
	if used.Valid {
		token.LastUsedAtMs = &used.Int64
	}
	return nil
}

func randomToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func deriveKey(masterKey []byte, purpose string) ([]byte, error) {
	reader := hkdf.New(sha256.New, masterKey, nil, []byte(purpose))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil, core.NewErrorf(core.ErrInternal, "subscription.deriveKey", "derive key: %v", err)
	}
	return key, nil
}
