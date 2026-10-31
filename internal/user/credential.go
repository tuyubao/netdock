package user

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

// Fingerprinter computes the fingerprint of a credential secret. The
// fingerprint is what a later drift comparison can use without holding the
// plaintext.
type Fingerprinter interface {
	// Fingerprint returns the hex encoded fingerprint of the secret.
	Fingerprint(secret []byte) (string, error)
}

// fingerprintInfo names the HKDF purpose of the fingerprint key. The derived
// key is purpose-isolated from the encryption key: the master key material
// is never used directly for the HMAC, and a ciphertext compromise says
// nothing about the fingerprint and vice versa.
const fingerprintInfo = "netdock/user/credential-fingerprint/v1"

// HMACFingerprinter computes HMAC-SHA-256 fingerprints with a key derived
// from the master key through HKDF-SHA-256. MasterKey must be the same
// 32-byte material the credential cipher uses.
type HMACFingerprinter struct {
	MasterKey []byte
}

// Fingerprint implements Fingerprinter.
func (f HMACFingerprinter) Fingerprint(secret []byte) (string, error) {
	if len(f.MasterKey) != 32 {
		return "", fmt.Errorf("user: fingerprint master key must be 32 bytes, got %d", len(f.MasterKey))
	}
	return FingerprintWithMasterKey(f.MasterKey, secret)
}

// FingerprintWithMasterKey derives the purpose-isolated HMAC key from the
// master key and fingerprints the secret with HMAC-SHA-256.
func FingerprintWithMasterKey(masterKey, secret []byte) (string, error) {
	hkdfReader := hkdf.New(sha256.New, masterKey, nil, []byte(fingerprintInfo))
	hmacKey := make([]byte, 32)
	if _, err := io.ReadFull(hkdfReader, hmacKey); err != nil {
		return "", fmt.Errorf("user: derive fingerprint key: %w", err)
	}
	mac := hmac.New(sha256.New, hmacKey)
	mac.Write(secret)
	return hex.EncodeToString(mac.Sum(nil)), nil
}
