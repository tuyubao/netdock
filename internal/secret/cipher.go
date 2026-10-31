// Package secret provides credential encryption, password hashing, and the
// centralized redactor used before anything sensitive is logged, diffed, or
// persisted.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	// MasterKeySize is the required length of the master key in bytes
	// (AES-256).
	MasterKeySize = 32

	// NonceSize is the length of the AES-GCM nonce in bytes.
	NonceSize = 12

	// KeyFileMode is the permission mode a master key file must have and the
	// mode used when one is created.
	KeyFileMode os.FileMode = 0o600
)

var (
	// ErrDecryption reports a failed AEAD open: wrong key, wrong key
	// version, tampered ciphertext or nonce, or mismatched associated data.
	ErrDecryption = errors.New("secret: decryption failed")

	// ErrKeyFile reports a master key file that is not safe to use.
	ErrKeyFile = errors.New("secret: insecure master key file")
)

// Cipher encrypts and decrypts credential material with AES-256-GCM.
//
// The key version is bound into the AEAD associated data, so a ciphertext
// sealed under one version can never be opened under another version, even if
// both versions happen to use identical key bytes.
type Cipher struct {
	keyVersion int
	aead       cipher.AEAD
}

// NewCipher builds a Cipher from raw key material.
func NewCipher(key []byte, keyVersion int) (*Cipher, error) {
	if len(key) != MasterKeySize {
		return nil, fmt.Errorf("secret: master key must be %d bytes, got %d", MasterKeySize, len(key))
	}
	if keyVersion < 0 {
		return nil, fmt.Errorf("secret: key version must not be negative, got %d", keyVersion)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secret: init aes: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secret: init gcm: %w", err)
	}
	return &Cipher{keyVersion: keyVersion, aead: aead}, nil
}

// KeyVersion returns the key version this cipher uses.
func (c *Cipher) KeyVersion() int { return c.keyVersion }

// Seal encrypts plaintext and returns the ciphertext and the nonce. The nonce
// is generated from the cryptographic random source and must be stored
// separately from the ciphertext.
func (c *Cipher) Seal(plaintext, associatedData []byte) ([]byte, []byte, error) {
	nonce := make([]byte, NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, fmt.Errorf("secret: generate nonce: %w", err)
	}
	ciphertext := c.aead.Seal(nil, nonce, plaintext, c.associatedData(associatedData))
	return ciphertext, nonce, nil
}

// Open decrypts a ciphertext produced by Seal. It fails when the key, the key
// version, the nonce or the associated data do not match, or when the
// ciphertext was modified.
func (c *Cipher) Open(ciphertext, nonce, associatedData []byte) ([]byte, error) {
	if len(nonce) != NonceSize {
		return nil, fmt.Errorf("%w: nonce must be %d bytes, got %d", ErrDecryption, NonceSize, len(nonce))
	}
	plaintext, err := c.aead.Open(nil, nonce, ciphertext, c.associatedData(associatedData))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecryption, err)
	}
	return plaintext, nil
}

// associatedData binds the key version and the caller's context to the
// ciphertext.
func (c *Cipher) associatedData(associatedData []byte) []byte {
	out := make([]byte, 4+len(associatedData))
	binary.BigEndian.PutUint32(out[:4], uint32(c.keyVersion))
	copy(out[4:], associatedData)
	return out
}

// GenerateMasterKey creates a master key file with secure permissions. It
// refuses to overwrite an existing file.
func GenerateMasterKey(path string) error {
	key := make([]byte, MasterKeySize)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("secret: generate master key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, KeyFileMode)
	if err != nil {
		return fmt.Errorf("secret: create master key file %s: %w", path, err)
	}
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("secret: write master key file %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("secret: close master key file %s: %w", path, err)
	}
	// O_EXCL honours the process umask, so set the mode explicitly.
	if err := os.Chmod(path, KeyFileMode); err != nil {
		return fmt.Errorf("secret: set master key file mode %s: %w", path, err)
	}
	return nil
}

// LoadMasterKey reads and validates a master key file.
//
// The file must be a regular file, must not be a symbolic link, must not be
// writable by its group or by any other user, must not be accessible by other
// users at all, must have exactly MasterKeySize bytes, and must be owned by
// the running user or by root.
func LoadMasterKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("secret: stat master key %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s is a symbolic link", ErrKeyFile, path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrKeyFile, path)
	}
	if err := checkKeyFileMode(path, info); err != nil {
		return nil, err
	}
	if err := checkKeyFileOwner(path, info); err != nil {
		return nil, err
	}
	if info.Size() != int64(MasterKeySize) {
		return nil, fmt.Errorf("%w: %s must be exactly %d bytes, got %d", ErrKeyFile, path, MasterKeySize, info.Size())
	}

	// O_NOFOLLOW closes the window between the lstat and the open.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("secret: open master key %s: %w", path, err)
	}
	defer f.Close()

	openedInfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("secret: stat opened master key %s: %w", path, err)
	}
	if !openedInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrKeyFile, path)
	}
	if openedInfo.Size() != int64(MasterKeySize) {
		return nil, fmt.Errorf("%w: %s must be exactly %d bytes, got %d", ErrKeyFile, path, MasterKeySize, openedInfo.Size())
	}

	key := make([]byte, MasterKeySize)
	if _, err := readFull(f, key); err != nil {
		return nil, fmt.Errorf("secret: read master key %s: %w", path, err)
	}
	return key, nil
}

// readFull fills the buffer, tolerating short reads.
func readFull(f *os.File, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := f.Read(buf[total:])
		total += n
		if err != nil {
			if total == len(buf) {
				return total, nil
			}
			return total, err
		}
		if n == 0 {
			return total, io.ErrUnexpectedEOF
		}
	}
	return total, nil
}

// checkKeyFileMode enforces the permission policy for key material.
func checkKeyFileMode(path string, info os.FileInfo) error {
	perm := info.Mode().Perm()
	if perm&0o007 != 0 {
		return fmt.Errorf("%w: %s is accessible by other users (mode %o)", ErrKeyFile, path, perm)
	}
	if perm&0o020 != 0 {
		return fmt.Errorf("%w: %s is group writable (mode %o)", ErrKeyFile, path, perm)
	}
	return nil
}

// checkKeyFileOwner enforces the ownership policy for key material.
func checkKeyFileOwner(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%w: cannot determine the owner of %s", ErrKeyFile, path)
	}
	euid := uint32(os.Geteuid())
	if stat.Uid == euid {
		return nil
	}
	// A root-owned key file may be read by a non-root service through a
	// shared group.
	if euid != 0 && stat.Uid == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s is owned by uid %d, want %d", ErrKeyFile, path, stat.Uid, euid)
}

// Keyring holds the master keys of every version still in use. New material
// is sealed with the active version; existing material keeps opening with the
// version recorded in the database.
type Keyring struct {
	active int
	keys   map[int]*Cipher
}

// NewKeyring builds a keyring. The active version must be present.
func NewKeyring(active int, ciphers ...*Cipher) (*Keyring, error) {
	keys := make(map[int]*Cipher, len(ciphers))
	for _, c := range ciphers {
		if c == nil {
			continue
		}
		if _, exists := keys[c.KeyVersion()]; exists {
			return nil, fmt.Errorf("secret: duplicate key version %d", c.KeyVersion())
		}
		keys[c.KeyVersion()] = c
	}
	if len(keys) == 0 {
		return nil, errors.New("secret: keyring requires at least one key")
	}
	if _, ok := keys[active]; !ok {
		return nil, fmt.Errorf("secret: active key version %d is not loaded", active)
	}
	return &Keyring{active: active, keys: keys}, nil
}

// ActiveVersion returns the version of the active key.
func (k *Keyring) ActiveVersion() int { return k.active }

// Active returns the cipher used to seal new material.
func (k *Keyring) Active() (*Cipher, error) {
	c, ok := k.keys[k.active]
	if !ok {
		return nil, fmt.Errorf("secret: active key version %d is not loaded", k.active)
	}
	return c, nil
}

// For returns the cipher of a specific key version.
func (k *Keyring) For(version int) (*Cipher, error) {
	c, ok := k.keys[version]
	if !ok {
		return nil, fmt.Errorf("secret: key version %d is not loaded", version)
	}
	return c, nil
}

// KeyFileName returns the file name a key version uses inside a keyring
// directory.
func KeyFileName(version int) string {
	return "master." + strconv.Itoa(version) + ".key"
}

// LoadKeyring loads every key file in dir. Files are named
// <version>.key by convention (see KeyFileName). The highest version found
// is the active one. Each file must satisfy the same permission policy as a
// single master key file.
func LoadKeyring(dir string) (*Keyring, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("secret: read keyring directory %s: %w", dir, err)
	}

	versions := make([]int, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".key") {
			continue
		}
		base := strings.TrimSuffix(name, ".key")
		prefix, versionText, found := strings.Cut(base, ".")
		if !found || prefix != "master" {
			continue
		}
		version, err := strconv.Atoi(versionText)
		if err != nil || version < 0 {
			return nil, fmt.Errorf("secret: invalid key file name %s", name)
		}
		versions = append(versions, version)
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("secret: no key files found in %s", dir)
	}

	active := versions[0]
	for _, v := range versions {
		if v > active {
			active = v
		}
	}

	ciphers := make([]*Cipher, 0, len(versions))
	for _, version := range versions {
		path := filepath.Join(dir, KeyFileName(version))
		key, err := LoadMasterKey(path)
		if err != nil {
			return nil, err
		}
		c, err := NewCipher(key, version)
		if err != nil {
			return nil, err
		}
		ciphers = append(ciphers, c)
	}
	return NewKeyring(active, ciphers...)
}
