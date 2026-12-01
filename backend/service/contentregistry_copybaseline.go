package service

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
)

var (
	// fpSQLiteText, when set, maps a cleaned text back to the sqlite text it
	// was copied from, and fpText hashes text as sqlite does, see
	// CopiedBaseline. fpSQLiteMu lets one CopiedBaseline set it at a time.
	fpSQLiteText atomic.Pointer[map[string]string]
	fpSQLiteMu   sync.Mutex
)

// CopiedBaseline returns two drift fingerprints of an installed entity that
// the sqlite to postgres copy stored with cleaned text (see
// dbengine.CleanText). sqliteHash is the fingerprint sqlite computes from the
// text before cleaning: raw maps each cleaned text of the entity back to its
// sqlite text, and any other text is hashed as it is. postgresHash is the
// fingerprint postgres computes from the stored entity. An entity whose
// sqliteHash equals its recorded baseline was not edited after the install,
// and its baseline becomes postgresHash. Both are empty when the entity can
// not be read or its type has no fingerprint.
//
// Only the copy command calls it, before any server runs on the database:
// while it runs, every fingerprint the process computes hashes through raw.
func (s *ContentRegistry) CopiedBaseline(
	ctx context.Context,
	resourceType string,
	id *uuid.UUID,
	raw map[string]string,
) (sqliteHash string, postgresHash string) {
	postgresHash = s.storedHash(ctx, resourceType, id)
	fpSQLiteMu.Lock()
	defer fpSQLiteMu.Unlock()
	fpSQLiteText.Store(&raw)
	defer fpSQLiteText.Store(nil)
	sqliteHash = s.storedHash(ctx, resourceType, id)
	return sqliteHash, postgresHash
}
