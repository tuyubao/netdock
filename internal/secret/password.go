package secret

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	// DefaultArgon2Time is the number of Argon2id passes.
	DefaultArgon2Time uint32 = 1
	// DefaultArgon2Memory is the Argon2id memory cost in KiB (64 MiB).
	DefaultArgon2Memory uint32 = 64 * 1024
	// DefaultArgon2Threads is the Argon2id degree of parallelism.
	DefaultArgon2Threads uint8 = 4
	// DefaultArgon2KeyLen is the derived key length in bytes.
	DefaultArgon2KeyLen uint32 = 32
	// DefaultArgon2SaltLen is the salt length in bytes.
	DefaultArgon2SaltLen = 16
)

// Verification bounds. A stored hash is untrusted input: a hostile hash must
// not be able to make the verifier allocate unbounded memory or run for an
// unbounded time.
const (
	// MaxArgon2Memory is the largest accepted memory cost in KiB (256 MiB).
	MaxArgon2Memory uint32 = 256 * 1024
	// MaxArgon2Time is the largest accepted number of passes.
	MaxArgon2Time uint32 = 10
	// MaxArgon2Threads is the largest accepted degree of parallelism.
	MaxArgon2Threads uint8 = 16
	// MinArgon2KeyLen is the smallest accepted derived key length.
	MinArgon2KeyLen uint32 = 16
	// MaxArgon2KeyLen is the largest accepted derived key length.
	MaxArgon2KeyLen uint32 = 64
	// MinArgon2SaltLen is the smallest accepted salt length.
	MinArgon2SaltLen = 8
	// MaxArgon2SaltLen is the largest accepted salt length.
	MaxArgon2SaltLen = 64
)

// Errors returned by the password hasher.
var (
	// ErrInvalidPassword reports a password that does not match the hash.
	ErrInvalidPassword = errors.New("secret: invalid password")
	// ErrInvalidHash reports a malformed or unsupported password hash.
	ErrInvalidHash = errors.New("secret: invalid password hash")
)

// Hasher hashes and verifies administrator passwords with Argon2id. The
// parameters are explicit and are stored with every hash in PHC format.
type Hasher struct {
	time    uint32
	memory  uint32
	threads uint8
	keyLen  uint32
	saltLen int
}

// NewHasher returns a hasher using the reviewed default parameters.
func NewHasher() *Hasher {
	return &Hasher{
		time:    DefaultArgon2Time,
		memory:  DefaultArgon2Memory,
		threads: DefaultArgon2Threads,
		keyLen:  DefaultArgon2KeyLen,
		saltLen: DefaultArgon2SaltLen,
	}
}

// NewHasherWithParams returns a hasher with explicit parameters. The
// parameters must be usable and are still subject to the verification bounds.
func NewHasherWithParams(time uint32, memory uint32, threads uint8, keyLen uint32, saltLen int) (*Hasher, error) {
	if time == 0 {
		return nil, errors.New("secret: argon2 time must be positive")
	}
	if memory == 0 {
		return nil, errors.New("secret: argon2 memory must be positive")
	}
	if threads == 0 {
		return nil, errors.New("secret: argon2 threads must be positive")
	}
	if keyLen == 0 {
		return nil, errors.New("secret: argon2 key length must be positive")
	}
	if saltLen == 0 {
		return nil, errors.New("secret: argon2 salt length must be positive")
	}
	return &Hasher{time: time, memory: memory, threads: threads, keyLen: keyLen, saltLen: saltLen}, nil
}

// Hash derives an Argon2id hash of password using a fresh random salt and
// returns it in PHC string format.
func (h *Hasher) Hash(password string) (string, error) {
	if password == "" {
		return "", errors.New("secret: password must not be empty")
	}
	salt := make([]byte, h.saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("secret: generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, h.time, h.memory, h.threads, h.keyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		h.memory, h.time, h.threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// Verify checks password against an encoded Argon2id hash. It returns
// ErrInvalidPassword when the password does not match and ErrInvalidHash when
// the encoded hash is malformed, uses an unsupported algorithm, or requests
// parameters outside the accepted bounds.
func (h *Hasher) Verify(password, encoded string) error {
	params, salt, want, err := parseArgon2Hash(encoded)
	if err != nil {
		return err
	}
	got := argon2.IDKey([]byte(password), salt, params.time, params.memory, params.threads, params.keyLen)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrInvalidPassword
	}
	return nil
}

// NeedsRehash reports whether the encoded hash was produced with parameters
// that differ from the current ones and should be replaced on next login.
func (h *Hasher) NeedsRehash(encoded string) bool {
	params, _, _, err := parseArgon2Hash(encoded)
	if err != nil {
		return true
	}
	return params.time != h.time ||
		params.memory != h.memory ||
		params.threads != h.threads ||
		params.keyLen != h.keyLen
}

// argon2Params holds the cost parameters recorded in a PHC string.
type argon2Params struct {
	time    uint32
	memory  uint32
	threads uint8
	keyLen  uint32
}

// parseArgon2Hash parses and validates an encoded Argon2id hash.
func parseArgon2Hash(encoded string) (argon2Params, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: malformed PHC string", ErrInvalidHash)
	}
	if parts[1] != "argon2id" {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: unsupported algorithm %q", ErrInvalidHash, parts[1])
	}
	if parts[2] != "v=19" {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: unsupported version %q", ErrInvalidHash, parts[2])
	}

	var params argon2Params
	for _, field := range strings.Split(parts[3], ",") {
		key, value, found := strings.Cut(field, "=")
		if !found {
			return argon2Params{}, nil, nil, fmt.Errorf("%w: malformed parameter %q", ErrInvalidHash, field)
		}
		number, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return argon2Params{}, nil, nil, fmt.Errorf("%w: malformed parameter %q", ErrInvalidHash, field)
		}
		switch key {
		case "m":
			params.memory = uint32(number)
		case "t":
			params.time = uint32(number)
		case "p":
			params.threads = uint8(number)
		default:
			return argon2Params{}, nil, nil, fmt.Errorf("%w: unknown parameter %q", ErrInvalidHash, key)
		}
	}
	if params.memory == 0 || params.time == 0 || params.threads == 0 {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: incomplete cost parameters", ErrInvalidHash)
	}
	if err := params.checkBounds(); err != nil {
		return argon2Params{}, nil, nil, err
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: malformed salt: %v", ErrInvalidHash, err)
	}
	if len(salt) < MinArgon2SaltLen || len(salt) > MaxArgon2SaltLen {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: salt length %d is out of range", ErrInvalidHash, len(salt))
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: malformed hash: %v", ErrInvalidHash, err)
	}
	if len(key) < int(MinArgon2KeyLen) || len(key) > int(MaxArgon2KeyLen) {
		return argon2Params{}, nil, nil, fmt.Errorf("%w: key length %d is out of range", ErrInvalidHash, len(key))
	}
	params.keyLen = uint32(len(key))
	return params, salt, key, nil
}

// checkBounds rejects cost parameters that could exhaust the host.
func (p argon2Params) checkBounds() error {
	if p.memory > MaxArgon2Memory {
		return fmt.Errorf("%w: memory %d KiB exceeds the limit of %d KiB", ErrInvalidHash, p.memory, MaxArgon2Memory)
	}
	if p.time > MaxArgon2Time {
		return fmt.Errorf("%w: iterations %d exceed the limit of %d", ErrInvalidHash, p.time, MaxArgon2Time)
	}
	if p.threads > MaxArgon2Threads {
		return fmt.Errorf("%w: parallelism %d exceeds the limit of %d", ErrInvalidHash, p.threads, MaxArgon2Threads)
	}
	return nil
}
