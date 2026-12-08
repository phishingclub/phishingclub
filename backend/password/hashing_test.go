package password

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestArgon2HasherAndVerifier(t *testing.T) {
	// Create a new hasher with default values
	hasher := NewHasherWithDefaultValues()

	// Test password hashing
	pass := "mysecretpassword"
	hash, err := hasher.Hash(pass)
	if err != nil {
		t.Errorf("Failed to hash password: %v", err)
	}

	// Create a new verifier
	verifier := NewArgon2Verifier()

	// Test password verification
	match, err := verifier.Verify(pass, hash)
	if err != nil {
		t.Errorf("Failed to verify password: %v", err)
	}
	if !match {
		t.Error("Password verification failed")
	}

	// Test incorrect password verification
	incorrectPassword := "incorrectpassword"
	match, err = verifier.Verify(incorrectPassword, hash)
	if err != nil {
		t.Errorf("Failed to verify password: %v", err)
	}
	if match {
		t.Error("Incorrect password should not match")
	}
}

// TestHashSlotsBusy checks a hash or verify with every slot of its pool
// taken waits at most hashWait, then gives ErrBusy without hashing, that a
// full portal pool leaves the default pool free and that a freed slot is
// used again
func TestHashSlotsBusy(t *testing.T) {
	for i := 0; i < cap(PortalPool.slots); i++ {
		PortalPool.slots <- struct{}{}
	}
	portal := NewArgon2VerifierWithPool(PortalPool)
	start := time.Now()
	if _, err := portal.Verify("x", DummyHash); !errors.Is(err, ErrBusy) {
		t.Fatalf("verify with no free slot: %v", err)
	}
	if waited := time.Since(start); waited < hashWait || waited > hashWait+time.Second {
		t.Fatalf("waited %s", waited)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewHasherWithDefaultValues().WithPool(PortalPool).HashContext(ctx, "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("hash with an ended context: %v", err)
	}
	// the admin login uses the default pool, a busy portal does not touch it
	if _, err := NewArgon2Verifier().Verify("x", DummyHash); err != nil {
		t.Fatalf("default pool with a full portal pool: %v", err)
	}
	if _, err := NewHasherWithDefaultValues().Hash("x"); err != nil {
		t.Fatalf("default hash with a full portal pool: %v", err)
	}
	for i := 0; i < cap(PortalPool.slots); i++ {
		<-PortalPool.slots
	}
	if _, err := portal.Verify("x", DummyHash); err != nil {
		t.Fatalf("verify with free slots: %v", err)
	}
	if len(PortalPool.slots) != 0 || len(DefaultPool.slots) != 0 {
		t.Fatal("a verify must give its slot back")
	}
}
