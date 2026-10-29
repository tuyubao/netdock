package secret_test

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"netdock/internal/secret"
)

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, secret.MasterKeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand: %v", err)
	}
	return key
}

func TestNewCipher_RejectsWrongKeySize(t *testing.T) {
	for _, size := range []int{0, 1, 16, 31, 33, 64} {
		if _, err := secret.NewCipher(make([]byte, size), 1); err == nil {
			t.Errorf("expected error for %d-byte key", size)
		}
	}
}

func TestNewCipher_RejectsNegativeKeyVersion(t *testing.T) {
	if _, err := secret.NewCipher(testKey(t), -1); err == nil {
		t.Fatal("expected error for negative key version")
	}
}

func TestCipher_SealOpenRoundTrip(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	plaintext := []byte("trojan-secret-value")
	aad := []byte("credential-id-1")

	ciphertext, nonce, err := c.Seal(plaintext, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if len(nonce) != secret.NonceSize {
		t.Errorf("nonce length = %d, want %d", len(nonce), secret.NonceSize)
	}
	if bytes.Contains(ciphertext, plaintext) {
		t.Error("ciphertext contains the plaintext")
	}
	if bytes.Contains(ciphertext, aad) {
		t.Error("ciphertext leaks the associated data")
	}

	opened, err := c.Open(ciphertext, nonce, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(opened, plaintext) {
		t.Errorf("opened = %q, want %q", opened, plaintext)
	}
}

func TestCipher_SealUsesFreshRandomNonce(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	plaintext := []byte("same-plaintext")
	aad := []byte("aad")

	first, nonce1, err := c.Seal(plaintext, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	second, nonce2, err := c.Seal(plaintext, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if bytes.Equal(nonce1, nonce2) {
		t.Error("nonce reused across seals")
	}
	if bytes.Equal(first, second) {
		t.Error("identical plaintext produced identical ciphertext; nonce is not random")
	}
}

func TestCipher_SealEmptyPlaintext(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ciphertext, nonce, err := c.Seal(nil, []byte("aad"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	opened, err := c.Open(ciphertext, nonce, []byte("aad"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(opened) != 0 {
		t.Errorf("opened = %q, want empty", opened)
	}
}

func TestCipher_OpenRejectsWrongKey(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ciphertext, nonce, err := c.Seal([]byte("secret"), []byte("aad"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	other, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	if _, err := other.Open(ciphertext, nonce, []byte("aad")); err == nil {
		t.Fatal("expected error when opening with a different key")
	}
}

func TestCipher_OpenRejectsTamperedCiphertext(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ciphertext, nonce, err := c.Seal([]byte("secret"), []byte("aad"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	tampered := append([]byte(nil), ciphertext...)
	tampered[0] ^= 0x01
	if _, err := c.Open(tampered, nonce, []byte("aad")); err == nil {
		t.Fatal("expected error for tampered ciphertext")
	}
}

func TestCipher_OpenRejectsTamperedNonce(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ciphertext, nonce, err := c.Seal([]byte("secret"), []byte("aad"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	tamperedNonce := append([]byte(nil), nonce...)
	tamperedNonce[0] ^= 0x01
	if _, err := c.Open(ciphertext, tamperedNonce, []byte("aad")); err == nil {
		t.Fatal("expected error for tampered nonce")
	}
}

func TestCipher_OpenRejectsTruncatedOrMalformedInput(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ciphertext, nonce, err := c.Seal([]byte("secret"), []byte("aad"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	cases := []struct {
		name       string
		ciphertext []byte
		nonce      []byte
	}{
		{"empty ciphertext", nil, nonce},
		{"empty nonce", ciphertext, nil},
		{"short nonce", ciphertext, nonce[:secret.NonceSize-1]},
		{"long nonce", ciphertext, append(append([]byte(nil), nonce...), 0x00)},
		{"truncated ciphertext", ciphertext[:len(ciphertext)-1], nonce},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.Open(tc.ciphertext, tc.nonce, []byte("aad")); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestCipher_OpenRejectsDifferentAssociatedData(t *testing.T) {
	c, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ciphertext, nonce, err := c.Seal([]byte("secret"), []byte("credential-1"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := c.Open(ciphertext, nonce, []byte("credential-2")); err == nil {
		t.Fatal("expected error: ciphertext must not be usable under a different context")
	}
}

func TestCipher_KeyVersionIsBoundToTheCiphertext(t *testing.T) {
	key := testKey(t)
	v1, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	v2, err := secret.NewCipher(key, 2)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ciphertext, nonce, err := v1.Seal([]byte("secret"), []byte("aad"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := v2.Open(ciphertext, nonce, []byte("aad")); err == nil {
		t.Fatal("expected error: a ciphertext sealed under key version 1 must not open under version 2")
	}
	if _, err := v1.Open(ciphertext, nonce, []byte("aad")); err != nil {
		t.Fatalf("original version must still open its own ciphertext: %v", err)
	}
}

func TestGenerateMasterKey_CreatesSecureFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if err := secret.GenerateMasterKey(path); err != nil {
		t.Fatalf("GenerateMasterKey: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("key file permissions = %o, want 600", perm)
	}
	if !info.Mode().IsRegular() {
		t.Errorf("key file mode = %v, want a regular file", info.Mode())
	}
	if info.Size() != int64(secret.MasterKeySize) {
		t.Errorf("key file size = %d, want %d", info.Size(), secret.MasterKeySize)
	}

	key, err := secret.LoadMasterKey(path)
	if err != nil {
		t.Fatalf("LoadMasterKey: %v", err)
	}
	if len(key) != secret.MasterKeySize {
		t.Errorf("loaded key length = %d, want %d", len(key), secret.MasterKeySize)
	}
}

func TestGenerateMasterKey_RefusesToOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if err := secret.GenerateMasterKey(path); err != nil {
		t.Fatalf("GenerateMasterKey: %v", err)
	}
	if err := secret.GenerateMasterKey(path); err == nil {
		t.Fatal("expected error when the key file already exists")
	}
}

func TestLoadMasterKey_RejectsLoosePermissions(t *testing.T) {
	cases := []struct {
		name string
		mode os.FileMode
	}{
		{"world readable", 0o644},
		{"group and world readable", 0o646},
		{"group writable", 0o620},
		{"world writable", 0o602},
		{"everything", 0o666},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "master.key")
			if err := os.WriteFile(path, testKey(t), tc.mode); err != nil {
				t.Fatalf("write key: %v", err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatalf("chmod: %v", err)
			}
			if _, err := secret.LoadMasterKey(path); err == nil {
				t.Fatalf("expected error for mode %o", tc.mode)
			}
		})
	}
}

func TestLoadMasterKey_AcceptsGroupReadableRootOwnedKey(t *testing.T) {
	// A service user reads a root-owned key through a shared group; that mode
	// is allowed as long as the file is not group writable and never world
	// accessible.
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, testKey(t), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if _, err := secret.LoadMasterKey(path); err != nil {
		t.Fatalf("LoadMasterKey must accept 0640: %v", err)
	}
}

func TestLoadMasterKey_RejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "master.key")
	if err := os.WriteFile(real, testKey(t), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	link := filepath.Join(dir, "link.key")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := secret.LoadMasterKey(link); err == nil {
		t.Fatal("expected error for a symlinked key file")
	}
}

func TestLoadMasterKey_RejectsNonRegularFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "keydir"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, err := secret.LoadMasterKey(filepath.Join(dir, "keydir")); err == nil {
		t.Fatal("expected error for a directory")
	}
}

func TestLoadMasterKey_RejectsWrongSize(t *testing.T) {
	for _, size := range []int{0, 16, 31, 33} {
		path := filepath.Join(t.TempDir(), "master.key")
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatalf("write key: %v", err)
		}
		if _, err := secret.LoadMasterKey(path); err == nil {
			t.Errorf("expected error for %d-byte key file", size)
		}
	}
}

func TestLoadMasterKey_RejectsMissingFile(t *testing.T) {
	if _, err := secret.LoadMasterKey(filepath.Join(t.TempDir(), "absent.key")); err == nil {
		t.Fatal("expected error for a missing key file")
	}
}

func TestLoadMasterKey_RejectsForeignOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing file ownership requires root")
	}
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, testKey(t), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.Chown(path, 65534, 65534); err != nil {
		t.Fatalf("chown: %v", err)
	}
	if _, err := secret.LoadMasterKey(path); err == nil {
		t.Fatal("expected error for a key file owned by another user")
	}
}

func TestKeyring_SelectsActiveAndVersionedKeys(t *testing.T) {
	c1, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	c2, err := secret.NewCipher(testKey(t), 2)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ring, err := secret.NewKeyring(2, c1, c2)
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	active, err := ring.Active()
	if err != nil {
		t.Fatalf("Active: %v", err)
	}
	if active.KeyVersion() != 2 {
		t.Errorf("active key version = %d, want 2", active.KeyVersion())
	}
	byVersion, err := ring.For(1)
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	if byVersion.KeyVersion() != 1 {
		t.Errorf("key version = %d, want 1", byVersion.KeyVersion())
	}
	if _, err := ring.For(99); err == nil {
		t.Fatal("expected error for an unknown key version")
	}
}

func TestKeyring_RejectsMissingActiveVersion(t *testing.T) {
	c1, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	if _, err := secret.NewKeyring(7, c1); err == nil {
		t.Fatal("expected error when the active key version is not present")
	}
}

func TestKeyring_RejectsDuplicateVersions(t *testing.T) {
	c1, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	c1b, err := secret.NewCipher(testKey(t), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	if _, err := secret.NewKeyring(1, c1, c1b); err == nil {
		t.Fatal("expected error for duplicate key versions")
	}
}

func TestLoadKeyring_LoadsVersionedKeyFiles(t *testing.T) {
	dir := t.TempDir()
	for version := 1; version <= 2; version++ {
		path := filepath.Join(dir, versionKeyFileName(version))
		if err := os.WriteFile(path, testKey(t), 0o600); err != nil {
			t.Fatalf("write key: %v", err)
		}
	}
	ring, err := secret.LoadKeyring(dir)
	if err != nil {
		t.Fatalf("LoadKeyring: %v", err)
	}
	active, err := ring.Active()
	if err != nil {
		t.Fatalf("Active: %v", err)
	}
	if active.KeyVersion() != 2 {
		t.Errorf("active key version = %d, want 2 (highest version)", active.KeyVersion())
	}
	if _, err := ring.For(1); err != nil {
		t.Errorf("For(1): %v", err)
	}
}

func TestLoadKeyring_RejectsInsecureKeyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, versionKeyFileName(1))
	if err := os.WriteFile(path, testKey(t), 0o644); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if _, err := secret.LoadKeyring(dir); err == nil {
		t.Fatal("expected error for an insecure key file")
	}
}

func TestLoadKeyring_RejectsEmptyDirectory(t *testing.T) {
	if _, err := secret.LoadKeyring(t.TempDir()); err == nil {
		t.Fatal("expected error for a directory without key files")
	}
}

func versionKeyFileName(version int) string {
	return "master." + itoa(version) + ".key"
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	return digits
}

// Guard against the key file being read through an unexpected path type.
func TestLoadMasterKey_RejectsFifo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "master.key")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("cannot create fifo: %v", err)
	}
	if _, err := secret.LoadMasterKey(path); err == nil {
		t.Fatal("expected error for a non-regular file")
	}
}
