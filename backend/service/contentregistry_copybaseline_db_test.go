package service

import (
	"errors"
	"testing"

	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/database/dbengine"
	"github.com/phishingclub/phishingclub/testdb"
)

// TestCopiedBaselineNoFalseConflict plays the sqlite to postgres copy of an
// installed page with a Latin-1 byte and a NUL. sqlite recorded the baseline
// from the text as it was, the copy stores it cleaned. CopiedBaseline gives
// the fingerprint sqlite computes, which matches the baseline of an unedited
// page, and the postgres one, which becomes the new baseline: the same
// version again then writes nothing and raises no conflict, a local edit and
// the same version keep the edit, and a real upstream change still updates.
// An edited page does not match its old baseline.
func TestCopiedBaselineNoFalseConflict(t *testing.T) {
	const raw = "<html><body>caf\xe9 \x00 menu</body></html>"
	h := newRegFixture(t)
	pkg, docs := pageDocs("Login", "login.html", raw)
	if _, err := h.reconcile(pkg, docs, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	pageID, ok := h.pageIDByName("Login")
	if !ok {
		t.Fatal("page Login not created")
	}
	// the row as the copy from sqlite left it: the baseline of the raw text
	sqliteBaseline := contentHash("Login\x00" + raw)
	row := h.pageResources()[0]
	if err := h.db.Model(&database.InstalledResource{}).Where("id = ?", row.ID).
		Update("installed_content_hash", sqliteBaseline).Error; err != nil {
		t.Fatal(err)
	}
	stored := h.pageContent(pageID)
	rawOf := map[string]string{stored: raw}

	sqliteHash, postgresHash := h.s.CopiedBaseline(h.ctx, "page", pageID, rawOf)
	if sqliteHash != sqliteBaseline {
		t.Fatal("the sqlite fingerprint of the unedited page does not match its baseline")
	}
	if postgresHash != h.s.storedPageHash(h.ctx, pageID) {
		t.Fatal("the postgres fingerprint is not the stored hash")
	}
	if fpSQLiteText.Load() != nil {
		t.Fatal("the raw text map stayed set")
	}
	if !testdb.IsPostgres() {
		// sqlite stores the text as it is, both are the baseline
		if postgresHash != sqliteBaseline {
			t.Fatal("sqlite fingerprints differ")
		}
		return
	}
	if stored != dbengine.CleanText(raw) {
		t.Fatalf("stored %q", stored)
	}
	// without a new baseline the unchanged page reads as edited
	if postgresHash == sqliteBaseline {
		t.Fatal("the cleaned page hashes as the raw one")
	}
	if err := h.db.Model(&database.InstalledResource{}).Where("id = ?", row.ID).
		Update("installed_content_hash", postgresHash).Error; err != nil {
		t.Fatal(err)
	}

	// the same version again changes nothing
	res, err := h.reconcile(pkg, docs, nil)
	if err != nil {
		t.Fatalf("same version: %v", err)
	}
	if len(res.Pages) != 0 {
		t.Fatalf("an unchanged page was written again: %v", res.Pages)
	}
	// a local edit and the same version: no conflict, the edit stays
	const edited = "<html><body>edited</body></html>"
	h.editPage(pageID, edited)
	if _, err := h.reconcile(pkg, docs, nil); err != nil {
		var uc ErrUpdateConflicts
		if errors.As(err, &uc) {
			t.Fatalf("an unchanged upstream page raised a conflict: %+v", uc.Conflicts)
		}
		t.Fatalf("same version after edit: %v", err)
	}
	if got := h.pageContent(pageID); got != edited {
		t.Fatalf("the local edit was replaced: %q", got)
	}
	// an edited page does not match its baseline as sqlite computes it
	sqliteHash, _ = h.s.CopiedBaseline(h.ctx, "page", pageID, rawOf)
	if sqliteHash == postgresHash || sqliteHash == sqliteBaseline {
		t.Fatal("an edited page matches its baseline")
	}
	// a changed upstream page with the local edit is a conflict
	pkg2, docs2 := pageDocs("Login", "login.html", raw+" v2")
	var uc ErrUpdateConflicts
	if _, err := h.reconcile(pkg2, docs2, nil); !errors.As(err, &uc) {
		t.Fatalf("a changed upstream page over a local edit must conflict, got %v", err)
	}
}
