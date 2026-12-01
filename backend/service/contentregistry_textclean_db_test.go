package service

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/database/dbengine"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
)

// TestRegistryLatin1PageNoFalseConflict installs a page whose file has a
// Latin-1 byte and a NUL. Postgres stores the page cleaned, so the package
// side of the fingerprint is cleaned the same way: the same version again
// writes nothing, and with a local edit the same version raises no conflict.
// A real upstream change still does.
func TestRegistryLatin1PageNoFalseConflict(t *testing.T) {
	const page = "<html><body>caf\xe9 \x00 menu</body></html>"
	h := newRegFixture(t)
	pkg, docs := pageDocs("Login", "login.html", page)
	if _, err := h.reconcile(pkg, docs, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	pageID, ok := h.pageIDByName("Login")
	if !ok {
		t.Fatal("page Login not created")
	}
	want := page
	if testdb.IsPostgres() {
		want = dbengine.CleanText(page)
	}
	if got := h.pageContent(pageID); got != want {
		t.Fatalf("stored page %q, want %q", got, want)
	}
	baseline := h.pageResources()[0].InstalledContentHash
	if got := h.s.storedPageHash(h.ctx, pageID); got != baseline {
		t.Fatal("the installed page reads as edited")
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

	// a changed upstream page with the local edit is a conflict
	pkg2, docs2 := pageDocs("Login", "login.html", page+" v2")
	_, err = h.reconcile(pkg2, docs2, nil)
	var uc ErrUpdateConflicts
	if !errors.As(err, &uc) {
		t.Fatalf("a changed upstream page over a local edit must conflict, got %v", err)
	}
}

// TestRegistryNULPageName installs a page whose declared name holds a NUL,
// as a YAML "\0" escape gives it. Postgres stores the name cleaned, so the
// declared name is matched cleaned too: the same version writes nothing, a
// changed version updates the page, and a changed version over a local edit
// is a conflict, as on sqlite. No second page is made.
func TestRegistryNULPageName(t *testing.T) {
	const name = "Login\x00"
	h := newRegFixture(t)
	pkg, docs := pageDocs(name, "login.html", "<html>v1</html>")
	if _, err := h.reconcile(pkg, docs, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	rows := h.pageResources()
	if len(rows) != 1 {
		t.Fatalf("%d page rows after install, want 1", len(rows))
	}
	pageID := rows[0].ResourceID

	// the same version again changes nothing
	res, err := h.reconcile(pkg, docs, nil)
	if err != nil {
		t.Fatalf("same version: %v", err)
	}
	if len(res.Pages) != 0 {
		t.Fatalf("an unchanged page was written again: %v", res.Pages)
	}

	// a changed version updates the page in place
	pkg2, docs2 := pageDocs(name, "login.html", "<html>v2</html>")
	if _, err := h.reconcile(pkg2, docs2, nil); err != nil {
		t.Fatalf("changed version: %v", err)
	}
	if got := h.pageContent(pageID); got != "<html>v2</html>" {
		t.Fatalf("page content %q after the changed version", got)
	}

	// a changed version over a local edit is a conflict, the edit stays
	h.editPage(pageID, "<html>operator edit</html>")
	pkg3, docs3 := pageDocs(name, "login.html", "<html>v3</html>")
	_, err = h.reconcile(pkg3, docs3, nil)
	var uc ErrUpdateConflicts
	if !errors.As(err, &uc) {
		t.Fatalf("a changed upstream page over a local edit must conflict, got %v", err)
	}
	if got := h.pageContent(pageID); got != "<html>operator edit</html>" {
		t.Fatalf("the local edit was replaced: %q", got)
	}
	if rows := h.pageResources(); len(rows) != 1 || *rows[0].ResourceID != *pageID {
		t.Fatalf("page rows changed: %+v", rows)
	}
}

// TestRegistryNULAttachmentName checks an attachment whose declared name
// holds a NUL matches its installed row, whose name the database stores
// (cleaned on postgres), so an unchanged attachment set does not keep an
// update available
func TestRegistryNULAttachmentName(t *testing.T) {
	h := newRegFixture(t)
	const name = "invoice\x00.pdf"
	body := []byte("%PDF-1.4 attachment")
	pkg := &registry.VerifiedPackage{Files: map[string][]byte{"invoice.pdf": body}}
	dy := &installDataYAML{}
	dy.Emails = append(dy.Emails, struct {
		Name         string                  `yaml:"name"`
		File         string                  `yaml:"file"`
		Subject      string                  `yaml:"subject"`
		From         string                  `yaml:"from"`
		EnvelopeFrom string                  `yaml:"envelope from"`
		Attachments  []installAttachmentYAML `yaml:"attachments"`
	}{Name: "Invoice", Attachments: []installAttachmentYAML{{Name: name, File: "invoice.pdf"}}})
	docs := []contentDoc{{prefix: "", dy: dy}}

	// the row as the install writes it and reads it back
	rowID, id, now := uuid.New(), uuid.New(), time.Now()
	row := &database.InstalledResource{
		ID: &rowID, CreatedAt: &now, UpdatedAt: &now, InstalledPackageID: h.ipID,
		ResourceType: "attachment", ResourceID: &id,
		SourceName: name, InstalledContentHash: contentHash(string(body)),
	}
	if err := h.db.Create(row).Error; err != nil {
		t.Fatalf("row: %v", err)
	}
	resources, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, h.ipID)
	if err != nil || len(resources) != 1 {
		t.Fatalf("read rows: %d %v", len(resources), err)
	}
	if testdb.IsPostgres() && resources[0].SourceName != dbengine.CleanText(name) {
		t.Fatalf("stored name %q, want it cleaned", resources[0].SourceName)
	}
	if h.s.attachmentsChanged(docs, pkg, resources) {
		t.Fatal("an unchanged attachment with a NUL in its name reads as changed")
	}
}

// TestSMTPFingerprintHeaderOrder checks the SMTP fingerprint of package
// headers equals the one of the same headers as the database stores them,
// also when cleaning changes their sort order (a NUL sorts before 0x05, its
// replacement after it)
func TestSMTPFingerprintHeaderOrder(t *testing.T) {
	// opens the engine of the run, fpText follows it
	_ = newRegFixture(t)
	smtp := func(values ...string) *model.SMTPConfiguration {
		m := &model.SMTPConfiguration{}
		for _, v := range values {
			m.Headers = append(m.Headers, &model.SMTPHeader{
				Key:   nn(*vo.NewString127Must("X-Tag")),
				Value: nn(*vo.NewString255Must(v)),
			})
		}
		return m
	}
	raw := smtp("a\x00", "a\x05")
	stored := raw
	if testdb.IsPostgres() {
		stored = smtp(dbengine.CleanText("a\x00"), "a\x05")
	}
	if smtpFingerprint(raw) != smtpFingerprint(stored) {
		t.Fatal("package headers and stored headers hash differently")
	}
	if !sameSMTPHeaders(raw.Headers, stored.Headers) {
		t.Fatal("package headers and stored headers do not compare equal")
	}
}
