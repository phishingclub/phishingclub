package password

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	goerrors "errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/go-errors/errors"

	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/random"
	"golang.org/x/crypto/argon2"
)

const (
	// DummyHash is used for negating timing attacks on login.
	// If the user it not found, this hash is used to compare the password against.
	// This will ensure that the response time is closer to the response time when the user is found.
	// If the DefaultArgon* values are changed, this value must be updated.
	DummyHash = "argon2id$v=19$m=65536,t=2,p=1$yUvXmqefdwzTurx0pMH3i4NLaHJ57sdkIvrHtWwuh7I$rWsAgfbeXsNzU5+CTtJ5oelaS+YDlgO3UTqna/jZFskWZAojCGjuAV8KYHHrztYy9/FbFNsdvyOrujNzqGFCWQ"
)

const (
	DefaultArgon2Memory      = 64 * 1024
	DefaultArgon2Iterations  = 2
	DefaultArgon2Parallelism = 1
	DefaultArgon2KeyLen      = 64
)

// ErrBusy is returned when no hash slot frees up in time. No hashing was
// done.
var ErrBusy = goerrors.New("password hashing is busy")

// hashWait is how long a hash or verify waits for a free slot
const hashWait = 2 * time.Second

// Pool bounds the hashes and verifies that run at the same time. Each one
// takes DefaultArgon2Memory of memory, so the pools together bound the
// memory used for hashing.
type Pool struct {
	slots chan struct{}
}

// NewPool returns a pool of size slots
func NewPool(size int) *Pool {
	return &Pool{slots: make(chan struct{}, size)}
}

// DefaultPool is used by every hasher and verifier without a pool of its
// own, the admin login among them
var DefaultPool = NewPool(defaultPoolSize())

// PortalPool is used by the company portal only, so a flood of portal
// logins cannot keep the admin login busy
var PortalPool = NewPool(2)

func defaultPoolSize() int {
	n := runtime.NumCPU() / 2
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}

// acquire waits up to hashWait for a slot, ErrBusy when none frees up or
// the context ends first. A nil pool is the default pool.
func (p *Pool) acquire(ctx context.Context) (func(), error) {
	if p == nil {
		p = DefaultPool
	}
	if ctx.Err() != nil {
		return nil, ErrBusy
	}
	release := func() { <-p.slots }
	select {
	case p.slots <- struct{}{}:
		return release, nil
	default:
	}
	timer := time.NewTimer(hashWait)
	defer timer.Stop()
	select {
	case p.slots <- struct{}{}:
		return release, nil
	case <-timer.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ErrBusy
	}
}

// Argon2Hasher is a hasher for password.
type Argon2Hasher struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
	keyLen      uint32
	pool        *Pool
}

// WithPool returns a copy of the hasher that hashes in the pool
func (h *Argon2Hasher) WithPool(pool *Pool) *Argon2Hasher {
	c := *h
	c.pool = pool
	return &c
}

// NewHasher creates a new hasher.
func NewHasher(memory uint32, iterations uint32, parallelism uint8, keyLen uint32) *Argon2Hasher {
	return &Argon2Hasher{
		memory:      memory,
		iterations:  iterations,
		parallelism: parallelism,
		keyLen:      keyLen,
	}
}

// NewHasherWithDefaultValues creates a new hasher with default values.
func NewHasherWithDefaultValues() *Argon2Hasher {
	return &Argon2Hasher{
		memory:      DefaultArgon2Memory,
		iterations:  DefaultArgon2Iterations,
		parallelism: DefaultArgon2Parallelism,
		keyLen:      DefaultArgon2KeyLen,
	}
}

// Hash hashes the password using Argon2, see HashContext
func (h *Argon2Hasher) Hash(password string) (string, error) {
	return h.HashContext(context.Background(), password)
}

// HashContext hashes the password using Argon2 in a hash slot. It returns
// ErrBusy when no slot frees up in time.
func (h *Argon2Hasher) HashContext(ctx context.Context, password string) (string, error) {
	release, err := h.pool.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	saltBytes, err := random.GenerateRandomBytes(32)
	if err != nil {
		return "", errs.Wrap(err)
	}
	passwordBytes := []byte(password)
	hashBytes := argon2.IDKey(passwordBytes, saltBytes, h.iterations, h.memory, h.parallelism, h.keyLen)
	hashString := fmt.Sprintf("argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, h.memory, h.iterations, h.parallelism,
		base64.RawStdEncoding.EncodeToString(saltBytes),
		base64.RawStdEncoding.EncodeToString(hashBytes))
	return hashString, nil
}

type Argon2Params struct {
	Time        uint32
	Memory      uint32
	Parallelism uint8
	KeyLen      uint32
}
type Argon2Verifier struct {
	pool *Pool
}

// NewArgon2Verifier returns a verifier that uses the default pool
func NewArgon2Verifier() *Argon2Verifier {
	return &Argon2Verifier{}
}

// NewArgon2VerifierWithPool returns a verifier that uses the pool
func NewArgon2VerifierWithPool(pool *Pool) *Argon2Verifier {
	return &Argon2Verifier{pool: pool}
}

// Verify verifies a password against an Argon2 hash, see VerifyContext
func (v *Argon2Verifier) Verify(password string, encodedHash string) (bool, error) {
	return v.VerifyContext(context.Background(), password, encodedHash)
}

// VerifyContext verifies a password against an Argon2 hash in a hash slot.
// It returns ErrBusy when no slot frees up in time.
func (v *Argon2Verifier) VerifyContext(ctx context.Context, password string, encodedHash string) (bool, error) {
	// a nil verifier uses the default pool
	var pool *Pool
	if v != nil {
		pool = v.pool
	}
	release, err := pool.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	params, salt, hash, err := decodeHash(encodedHash)
	if err != nil {
		return false, errs.Wrap(err)
	}
	computedHash := argon2.IDKey([]byte(password), salt, params.Time, params.Memory, params.Parallelism, params.KeyLen)
	return subtle.ConstantTimeCompare(hash, computedHash) == 1, nil
}

// decodeHash decodes an Argon2 hash string.
func decodeHash(encodedHash string) (Argon2Params, []byte, []byte, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 5 {
		return Argon2Params{}, nil, nil, fmt.Errorf("invalid hash format: '%s' - has %d parts", encodedHash, len(parts))
	}

	params := Argon2Params{}
	var err error

	paramParts := strings.Split(parts[2], ",")
	if len(paramParts) != 3 {
		return Argon2Params{}, nil, nil, errors.New("invalid hash format: failed to parse parameters")
	}

	memoryVal, err := strconv.ParseUint(paramParts[0][2:], 10, 32)
	if err != nil {
		return Argon2Params{}, nil, nil, errors.New("invalid hash format: failed to parse memory")
	}
	params.Memory = uint32(memoryVal)

	timeVal, err := strconv.ParseUint(paramParts[1][2:], 10, 32)
	if err != nil {
		return Argon2Params{}, nil, nil, errors.New("invalid hash format: failed to parse time")
	}
	params.Time = uint32(timeVal)

	parallelismVal, err := strconv.ParseUint(paramParts[2][2:], 10, 8)
	if err != nil {
		return Argon2Params{}, nil, nil, errors.New("invalid hash format: failed to parse parallelism")
	}
	params.Parallelism = uint8(parallelismVal)

	params.KeyLen = uint32(DefaultArgon2KeyLen)

	salt, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return Argon2Params{}, nil, nil, errors.New("invalid hash format: failed to decode salt")
	}

	hash, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return Argon2Params{}, nil, nil, errors.New("invalid hash format: failed to decode hash")
	}

	return params, salt, hash, nil
}
