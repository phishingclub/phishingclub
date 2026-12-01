package database

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/phishingclub/phishingclub/testdb"
)

// TestInstanceLock checks a second instance on the same postgres database is
// refused while the first holds the lock, and admitted after it is released
func TestInstanceLock(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "lock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	first, err := AcquireInstanceLock(db)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if !testdb.IsPostgres() {
		// sqlite needs no lock, a second one is fine
		if _, err := AcquireInstanceLock(db); err != nil {
			t.Fatalf("sqlite lock: %v", err)
		}
		return
	}
	// another connection of the same pool is another session, like a
	// second instance
	if _, err := AcquireInstanceLock(db); !errors.Is(err, ErrOtherInstanceRunning) {
		t.Fatalf("second lock: want ErrOtherInstanceRunning, got %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	second, err := AcquireInstanceLock(db)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// TestInstanceLockWatch checks that Watch reports a lost lock: once when the
// session holding it is ended by the server, once when the session lives on
// without the lock. It stays quiet while the lock is held.
func TestInstanceLockWatch(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "lock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !testdb.IsPostgres() {
		lock, err := AcquireInstanceLock(db)
		if err != nil {
			t.Fatalf("sqlite lock: %v", err)
		}
		// sqlite has no lock to watch, the handler is never called
		lock.Watch(time.Millisecond, func(err error) { t.Errorf("sqlite lost: %v", err) })
		time.Sleep(20 * time.Millisecond)
		if err := lock.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
		return
	}
	ctx := context.Background()
	watch := func(lock *InstanceLock) <-chan error {
		lost := make(chan error, 2)
		lock.Watch(20*time.Millisecond, func(err error) { lost <- err })
		select {
		case err := <-lost:
			t.Fatalf("lost while held: %v", err)
		case <-time.After(150 * time.Millisecond):
		}
		return lost
	}
	waitLost := func(lost <-chan error) error {
		select {
		case err := <-lost:
			return err
		case <-time.After(10 * time.Second):
			t.Fatalf("the lost handler was not called")
		}
		return nil
	}

	t.Run("session ended", func(t *testing.T) {
		lock, err := AcquireInstanceLock(db)
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		var pid int
		if err := lock.conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		lost := watch(lock)
		if err := db.Exec("SELECT pg_terminate_backend(?)", pid).Error; err != nil {
			t.Fatalf("terminate: %v", err)
		}
		if err := waitLost(lost); err == nil {
			t.Fatalf("lost without a reason")
		}
		select {
		case err := <-lost:
			t.Fatalf("lost reported twice: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		// the session is gone, releasing reports it and discards the conn
		_ = lock.Release()
		// the lock ended with the session, another instance may start
		next, err := AcquireInstanceLock(db)
		if err != nil {
			t.Fatalf("lock after the session ended: %v", err)
		}
		if err := next.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
	})

	t.Run("lock gone on a live session", func(t *testing.T) {
		lock, err := AcquireInstanceLock(db)
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		lost := watch(lock)
		lock.mu.Lock()
		_, err = lock.conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", instanceLockKey)
		lock.mu.Unlock()
		if err != nil {
			t.Fatalf("unlock: %v", err)
		}
		if err := waitLost(lost); !errors.Is(err, ErrInstanceLockLost) {
			t.Fatalf("lost reason %v, want ErrInstanceLockLost", err)
		}
		_ = lock.Release()
	})

	t.Run("release stops the watch", func(t *testing.T) {
		lock, err := AcquireInstanceLock(db)
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		lost := watch(lock)
		if err := lock.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
		select {
		case err := <-lost:
			t.Fatalf("lost after release: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	})
}

// TestStopOnInstanceLockLoss checks the handler reports and exits non zero
func TestStopOnInstanceLockLoss(t *testing.T) {
	var reported error
	code := -1
	StopOnInstanceLockLoss(
		func(err error) { reported = err },
		func(c int) { code = c },
	)(ErrInstanceLockLost)
	if !errors.Is(reported, ErrInstanceLockLost) || code != 1 {
		t.Fatalf("reported %v, exit code %d", reported, code)
	}
}

// TestInstanceLockIdleTimeout checks the idle timeout of the lock session:
// a watched lock stays held past it, a lock nobody checks is ended by
// postgres and freed for a new instance, and the check intervals of the
// server and the copy are far below it
func TestInstanceLockIdleTimeout(t *testing.T) {
	if InstanceLockCheckInterval*4 > InstanceLockIdleTimeout {
		t.Fatalf("check interval %s is too close to the idle timeout %s", InstanceLockCheckInterval, InstanceLockIdleTimeout)
	}
	if !testdb.IsPostgres() {
		return
	}
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "lock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ctx := context.Background()
	const idle = time.Second

	t.Run("the timeout is set on the session", func(t *testing.T) {
		lock, err := AcquireInstanceLock(db)
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		defer func() { _ = lock.Release() }()
		var ms string
		lock.mu.Lock()
		err = lock.conn.QueryRowContext(ctx, "SELECT setting FROM pg_settings WHERE name = 'idle_session_timeout'").Scan(&ms)
		lock.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if want := "120000"; ms != want {
			t.Fatalf("idle_session_timeout %s ms, want %s", ms, want)
		}
	})

	t.Run("watched lock survives", func(t *testing.T) {
		lock, err := acquireInstanceLock(db, idle)
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		defer func() { _ = lock.Release() }()
		lost := make(chan error, 1)
		lock.Watch(200*time.Millisecond, func(err error) { lost <- err })
		select {
		case err := <-lost:
			t.Fatalf("lost a watched lock: %v", err)
		case <-time.After(3 * idle):
		}
		if err := lock.Held(ctx); err != nil {
			t.Fatalf("watched lock not held: %v", err)
		}
		if _, err := AcquireInstanceLock(db); !errors.Is(err, ErrOtherInstanceRunning) {
			t.Fatalf("second lock next to a watched one: want ErrOtherInstanceRunning, got %v", err)
		}
	})

	t.Run("lock nobody checks is freed", func(t *testing.T) {
		lock, err := acquireInstanceLock(db, idle)
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		time.Sleep(3 * idle)
		if err := lock.Held(ctx); err == nil {
			t.Fatalf("the idle lock session was not ended")
		}
		// taken before the old lock is released, postgres freed it
		next, err := AcquireInstanceLock(db)
		_ = lock.Release()
		if err != nil {
			t.Fatalf("lock after the idle session ended: %v", err)
		}
		if err := next.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
	})
}
