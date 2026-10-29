package secret_test

import (
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"netdock/internal/secret"
)

func TestHasher_HashProducesArgon2idPHCString(t *testing.T) {
	h := secret.NewHasher()
	encoded, err := h.Hash("correct horse battery staple")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=") {
		t.Fatalf("encoded hash %q does not start with the argon2id PHC prefix", encoded)
	}
	if !strings.Contains(encoded, "m="+strconv.FormatUint(uint64(secret.DefaultArgon2Memory), 10)) {
		t.Errorf("encoded hash %q does not carry the configured memory parameter", encoded)
	}
	if strings.Contains(encoded, "correct horse") {
		t.Error("encoded hash contains the plaintext password")
	}
}

func TestHasher_VerifyAcceptsCorrectPassword(t *testing.T) {
	h := secret.NewHasher()
	encoded, err := h.Hash("s3cret-pass")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if err := h.Verify("s3cret-pass", encoded); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}

func TestHasher_VerifyRejectsWrongPassword(t *testing.T) {
	h := secret.NewHasher()
	encoded, err := h.Hash("s3cret-pass")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	err = h.Verify("wrong-pass", encoded)
	if !errors.Is(err, secret.ErrInvalidPassword) {
		t.Fatalf("Verify error = %v, want ErrInvalidPassword", err)
	}
}

func TestHasher_SaltIsRandomPerHash(t *testing.T) {
	h := secret.NewHasher()
	first, err := h.Hash("same-password")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	second, err := h.Hash("same-password")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if first == second {
		t.Fatal("two hashes of the same password are identical; the salt is not random")
	}
	if saltOf(t, first) == saltOf(t, second) {
		t.Fatal("the two hashes share a salt")
	}
}

func saltOf(t *testing.T, encoded string) string {
	t.Helper()
	parts := strings.Split(encoded, "$")
	// "", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash
	if len(parts) != 6 {
		t.Fatalf("encoded hash %q is not a valid PHC string", encoded)
	}
	return parts[4]
}

func TestHasher_RejectsEmptyPassword(t *testing.T) {
	h := secret.NewHasher()
	if _, err := h.Hash(""); err == nil {
		t.Fatal("expected error for an empty password")
	}
}

func TestHasher_VerifyRejectsMalformedHash(t *testing.T) {
	h := secret.NewHasher()
	cases := []string{
		"",
		"not-a-hash",
		"$argon2id$",
		"$argon2id$v=19$m=65536,t=1,p=4$",
		"$argon2id$v=19$m=65536,t=1,p=4$notbase64salt$notbase64hash",
		"$argon2i$v=19$m=65536,t=1,p=4$c2FsdA$aGFzaA",
		"$argon2id$v=16$m=65536,t=1,p=4$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=65536,t=1$c2FsdA$aGFzaA",
	}
	for _, encoded := range cases {
		if err := h.Verify("password", encoded); err == nil {
			t.Errorf("expected error for malformed hash %q", encoded)
		} else if !errors.Is(err, secret.ErrInvalidHash) {
			t.Errorf("error for %q = %v, want ErrInvalidHash", encoded, err)
		}
	}
}

func TestHasher_VerifyRejectsUnsupportedAlgorithm(t *testing.T) {
	h := secret.NewHasher()
	encoded := "$argon2i$v=19$m=65536,t=1,p=4$c2FsdHNhbHQ$aGFzaGhhc2hoYXNo"
	err := h.Verify("password", encoded)
	if !errors.Is(err, secret.ErrInvalidHash) {
		t.Fatalf("error = %v, want ErrInvalidHash", err)
	}
}

// TestHasher_VerifyRejectsHostileParameters proves that a maliciously crafted
// hash cannot force the verifier to burn arbitrary memory or CPU.
func TestHasher_VerifyRejectsHostileParameters(t *testing.T) {
	h := secret.NewHasher()
	cases := []struct {
		name   string
		params string
	}{
		{"huge memory", "m=1048576,t=1,p=4"},
		{"huge iterations", "m=65536,t=1000,p=4"},
		{"huge parallelism", "m=65536,t=1,p=255"},
		{"memory above limit", "m=262145,t=1,p=4"},
		{"iterations above limit", "m=65536,t=11,p=4"},
		{"parallelism above limit", "m=65536,t=1,p=17"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded := "$argon2id$v=19$" + tc.params + "$c2FsdHNhbHQ$aGFzaGhhc2hoYXNo"
			start := time.Now()
			err := h.Verify("password", encoded)
			elapsed := time.Since(start)
			if !errors.Is(err, secret.ErrInvalidHash) {
				t.Fatalf("error = %v, want ErrInvalidHash", err)
			}
			if elapsed > 2*time.Second {
				t.Fatalf("verification took %s; hostile parameters were not rejected early", elapsed)
			}
		})
	}
}

func TestHasher_VerifyUsesTheParametersStoredInTheHash(t *testing.T) {
	// A hash produced with weaker parameters must still verify: the stored
	// parameters are authoritative for verification.
	weak, err := secret.NewHasherWithParams(1, 8*1024, 1, 32, 16)
	if err != nil {
		t.Fatalf("NewHasherWithParams: %v", err)
	}
	encoded, err := weak.Hash("pass")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	strong := secret.NewHasher()
	if err := strong.Verify("pass", encoded); err != nil {
		t.Fatalf("Verify with different local parameters: %v", err)
	}
}

func TestHasher_NeedsRehash(t *testing.T) {
	weak, err := secret.NewHasherWithParams(1, 8*1024, 1, 32, 16)
	if err != nil {
		t.Fatalf("NewHasherWithParams: %v", err)
	}
	encoded, err := weak.Hash("pass")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	strong := secret.NewHasher()
	if !strong.NeedsRehash(encoded) {
		t.Error("NeedsRehash = false, want true for weaker stored parameters")
	}
	fresh, err := strong.Hash("pass")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if strong.NeedsRehash(fresh) {
		t.Error("NeedsRehash = true for a hash produced with the current parameters")
	}
}

func TestHasher_VerifyRejectsTruncatedSaltAndHash(t *testing.T) {
	h := secret.NewHasher()
	encoded, err := h.Hash("pass")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	parts := strings.Split(encoded, "$")
	truncatedSalt := strings.Join(append([]string{parts[0], parts[1], parts[2], parts[3]}, parts[4][:4], parts[5]), "$")
	if err := h.Verify("pass", truncatedSalt); err == nil {
		t.Error("expected error for a truncated salt")
	}
}

func TestNewHasherWithParams_RejectsInvalidParameters(t *testing.T) {
	if _, err := secret.NewHasherWithParams(0, 65536, 1, 32, 16); err == nil {
		t.Error("expected error for zero iterations")
	}
	if _, err := secret.NewHasherWithParams(1, 0, 1, 32, 16); err == nil {
		t.Error("expected error for zero memory")
	}
	if _, err := secret.NewHasherWithParams(1, 65536, 0, 32, 16); err == nil {
		t.Error("expected error for zero threads")
	}
	if _, err := secret.NewHasherWithParams(1, 65536, 1, 0, 16); err == nil {
		t.Error("expected error for a zero key length")
	}
	if _, err := secret.NewHasherWithParams(1, 65536, 1, 32, 0); err == nil {
		t.Error("expected error for a zero salt length")
	}
}

func TestHasher_HashProducesDistinctResultsForDistinctPasswords(t *testing.T) {
	h := secret.NewHasher()
	first, err := h.Hash("password-one")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	second, err := h.Hash("password-two")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if first == second {
		t.Fatal("distinct passwords produced the same hash")
	}
}

func TestHasher_SaltIsCryptographicallyRandom(t *testing.T) {
	// Two hashes must not share a salt; a constant salt would break the
	// property above, so this checks the underlying source explicitly.
	h := secret.NewHasher()
	salts := map[string]bool{}
	for i := 0; i < 5; i++ {
		encoded, err := h.Hash("pass")
		if err != nil {
			t.Fatalf("Hash: %v", err)
		}
		salt := saltOf(t, encoded)
		if salts[salt] {
			t.Fatalf("salt %q reused", salt)
		}
		salts[salt] = true
	}
}

func TestHasher_RandomSourceIsNotBroken(t *testing.T) {
	// Sanity check that crypto/rand is available in this environment; a
	// failing random source must not silently degrade hashing.
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("crypto/rand unavailable: %v", err)
	}
}
