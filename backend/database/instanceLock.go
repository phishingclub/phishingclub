package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"sync"
	"time"

	"gorm.io/gorm"
)

// instanceLockKey is the postgres advisory lock key one running instance
// holds. Advisory locks are kept per database, so it only stops a second
// instance on the same database.
const instanceLockKey int64 = 0x5048434c55420001

// ErrOtherInstanceRunning is returned when another instance holds the lock
var ErrOtherInstanceRunning = errors.New("another phishing club instance is running against this database, only one instance may use a database")

// ErrInstanceLockLost is passed to the lost handler of Watch when the
// session that held the lock still runs but no longer holds it
var ErrInstanceLockLost = errors.New("the database instance lock is no longer held")

// InstanceLockCheckInterval is how often a running instance checks that it
// still holds the lock, see Watch
const InstanceLockCheckInterval = 10 * time.Second

// instanceLockCheckSQL finds the advisory lock of the key held by the
// session that runs it. pg_locks shows a bigint key as its high 32 bits in
// classid and its low 32 bits in objid, with objsubid 1.
const instanceLockCheckSQL = `SELECT COUNT(*) FROM pg_locks
	WHERE locktype = 'advisory'
	AND pid = pg_backend_pid()
	AND granted
	AND objsubid = 1
	AND classid::bigint = ($1::bigint >> 32)
	AND objid::bigint = ($1::bigint & 4294967295)`

// InstanceLockIdleTimeout is the idle_session_timeout of the lock session.
// Watch runs a check on the session far more often, so the session of a
// live instance is never idle that long. When the host of an instance dies
// without closing its connection, postgres ends the session after this time
// and the lock is free for a new instance. It also replaces a shorter
// timeout of the role or the database, which could end a live lock session.
const InstanceLockIdleTimeout = 120 * time.Second

// instanceLockIdleTimeoutSQL sets idle_session_timeout of the lock session
// to the value given in milliseconds. The setting is new in postgres 14, an
// older server has no row in pg_settings and nothing is set.
const instanceLockIdleTimeoutSQL = `SELECT set_config(name, $1, false)
	FROM pg_settings WHERE name = 'idle_session_timeout'`

// InstanceLock is the lock a running instance holds on its database
type InstanceLock struct {
	// mu keeps a check of Watch and Release from using conn at once
	mu   sync.Mutex
	conn *sql.Conn
	// stop ends Watch, done is closed when it has ended
	stop context.CancelFunc
	done chan struct{}
}

// AcquireInstanceLock takes the instance lock on postgres. It must be taken
// before any migration, as the migration and the background work of the
// application assume a single instance. The lock is held by a dedicated
// connection of the pool for the lifetime of the process, it ends with that
// session or with Release. sqlite needs no lock and gets an empty one.
func AcquireInstanceLock(db *gorm.DB) (*InstanceLock, error) {
	return acquireInstanceLock(db, InstanceLockIdleTimeout)
}

// acquireInstanceLock is AcquireInstanceLock with the idle timeout of the
// lock session
func acquireInstanceLock(db *gorm.DB, idleTimeout time.Duration) (*InstanceLock, error) {
	if !IsPostgres(db) {
		return &InstanceLock{}, nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var acquired bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, instanceLockKey).Scan(&acquired); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !acquired {
		_ = conn.Close()
		return nil, ErrOtherInstanceRunning
	}
	// the checks of Watch keep the session of a live instance busy, the
	// timeout ends the session of a dead one and frees the lock
	timeout := strconv.FormatInt(idleTimeout.Milliseconds(), 10)
	if _, err := conn.ExecContext(ctx, instanceLockIdleTimeoutSQL, timeout); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return nil, err
	}
	return &InstanceLock{conn: conn}, nil
}

// Watch checks every interval that the session of the lock is alive and
// still holds the lock. The lock ends with its session, for example when
// postgres restarts or the connection drops, and a second instance could
// then start next to this one. When the check fails, lost is called once
// with the reason and Watch stops; the caller must stop the process. The
// check runs in its own goroutine until Release. The interval must be well
// below InstanceLockIdleTimeout: the check is what keeps the session from
// being ended as idle. sqlite has no lock and Watch does nothing.
func (l *InstanceLock) Watch(interval time.Duration, lost func(error)) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil || l.stop != nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	l.stop = stop
	l.done = make(chan struct{})
	go func() {
		defer close(l.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			err := l.check(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				lost(err)
				return
			}
		}
	}()
}

// check returns nil when the session of the lock is alive and holds it
func (l *InstanceLock) check(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var held int
	if err := l.conn.QueryRowContext(ctx, instanceLockCheckSQL, instanceLockKey).Scan(&held); err != nil {
		return err
	}
	if held != 1 {
		return ErrInstanceLockLost
	}
	return nil
}

// Held returns nil when the session of the lock is alive and still holds
// the lock, and always nil on sqlite. A one shot command that holds the lock
// for its whole run checks it with this right before it commits.
func (l *InstanceLock) Held(ctx context.Context) error {
	if l == nil {
		return ErrInstanceLockLost
	}
	return l.check(ctx)
}

// Release gives up the lock. Closing a *sql.Conn hands the session back to
// the pool where it would keep the lock, so the lock is released first, and
// when that fails the connection is discarded, which ends the session.
func (l *InstanceLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	stop, done := l.stop, l.done
	l.stop, l.done = nil, nil
	l.mu.Unlock()
	if stop != nil {
		stop()
		<-done
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return nil
	}
	conn := l.conn
	l.conn = nil
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, instanceLockKey); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return err
	}
	return conn.Close()
}

// StopOnInstanceLockLoss is the lost handler of Watch the application uses:
// it reports the reason and ends the process with exit code 1, so a second
// instance never runs next to this one. exit is os.Exit outside tests.
func StopOnInstanceLockLoss(report func(error), exit func(code int)) func(error) {
	return func(err error) {
		report(err)
		exit(1)
	}
}
