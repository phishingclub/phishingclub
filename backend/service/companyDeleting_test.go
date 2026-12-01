package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestDeleteMarkReleasedOnPanic checks a panic while the mark lock is held
// leaves the lock free for the next delete and for saves
func TestDeleteMarkReleasedOnPanic(t *testing.T) {
	var l deleteMarkLock
	id := uuid.New()
	func() {
		defer func() { _ = recover() }()
		unlock, err := l.mark(context.Background(), id)
		if err != nil {
			t.Fatalf("mark: %v", err)
		}
		defer unlock()
		panic("boom")
	}()
	unlock, err := l.mark(context.Background(), id)
	if err != nil {
		t.Fatalf("the lock must be free after a panic: %v", err)
	}
	unlock()
	l.read(&id)()
	if len(l.entries) != 0 {
		t.Fatalf("unused entries must be removed, %d left", len(l.entries))
	}
}

// TestDeleteMarkKeyedPerID checks a save that holds one company does not
// keep the delete of another company waiting
func TestDeleteMarkKeyedPerID(t *testing.T) {
	var l deleteMarkLock
	busy, other := uuid.New(), uuid.New()
	release := l.read(&busy)
	defer release()
	start := time.Now()
	unlock, err := l.mark(context.Background(), other)
	if err != nil {
		t.Fatalf("an unrelated delete must not wait: %v", err)
	}
	unlock()
	if time.Since(start) > time.Second {
		t.Fatal("an unrelated delete waited")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := l.mark(ctx, busy); err == nil {
		t.Fatal("the delete of the held company must wait")
	}
}
