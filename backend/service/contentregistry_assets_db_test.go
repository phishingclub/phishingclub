package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
)

// ownershipFixture extends the reconcile fixture with real Asset and Attachment
// services over temp folders, so asset and attachment ownership runs against
// stored rows and files on disk.
type ownershipFixture struct {
	*regFixture
	assetRoot      string
	attachmentRoot string
}

func newOwnershipFixture(t *testing.T, more ...testdb.Step) *ownershipFixture {
	t.Helper()
	h := newRegFixture(t, append([]testdb.Step{
		testdb.AutoMigrate(
			&database.Domain{},
			&database.Company{},
			&database.Asset{},
			&database.AssetHeader{},
			&database.AssetAllowDeny{},
			&database.Email{},
			&database.ResourceTag{},
			&database.Attachment{},
			&database.EmailAttachment{},
		),
	}, more...)...)
	common := h.s.Common
	fileSvc := &File{Common: common}
	assetRoot := filepath.Join(t.TempDir(), "assets")
	attachmentRoot := filepath.Join(t.TempDir(), "attachments")
	emailRepo := &repository.Email{DB: h.db}
	h.s.File = fileSvc
	h.s.EmailRepository = emailRepo
	h.s.Asset = &Asset{
		Common:            common,
		RootFolder:        assetRoot,
		FileService:       fileSvc,
		AssetRepository:   &repository.Asset{DB: h.db},
		DomainRepository:  &repository.Domain{DB: h.db},
		CompanyRepository: &repository.Company{DB: h.db},
	}
	h.s.Attachment = &Attachment{
		Common:               common,
		RootFolder:           attachmentRoot,
		FileService:          fileSvc,
		AttachmentRepository: &repository.Attachment{DB: h.db},
		EmailRepository:      emailRepo,
	}
	return &ownershipFixture{regFixture: h, assetRoot: assetRoot, attachmentRoot: attachmentRoot}
}

// newInstall inserts an installed package row and returns its id.
func (h *ownershipFixture) newInstall(pkgID string) *uuid.UUID {
	h.t.Helper()
	regID := uuid.New()
	id, err := h.s.RegistryRepository.InsertInstalledPackage(h.ctx, &database.InstalledPackage{
		RegistryID: &regID, PackageID: pkgID, PackageType: "page", Version: "1.0.0",
	})
	if err != nil {
		h.t.Fatalf("insert installed package: %v", err)
	}
	return id
}

// userAsset stores a global asset the way a user upload does: a row plus the
// file in the shared folder, with no provenance.
func (h *ownershipFixture) userAsset(rel, content string) *uuid.UUID {
	h.t.Helper()
	a := &model.Asset{}
	p := vo.NewRelativeFilePathMust(rel)
	a.Path = nullable.NewNullableWithValue(*p)
	id, err := h.s.Asset.AssetRepository.Insert(h.ctx, a)
	if err != nil {
		h.t.Fatalf("insert user asset: %v", err)
	}
	if err := h.s.writeAssetFile(rel, []byte(content), false); err != nil {
		h.t.Fatalf("write user asset: %v", err)
	}
	return id
}

func (h *ownershipFixture) assetFile(rel string) string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.assetRoot, data.ASSET_GLOBAL_FOLDER, rel))
	if err != nil {
		h.t.Fatalf("read asset file %s: %v", rel, err)
	}
	return string(b)
}

func (h *ownershipFixture) resourcesOf(ipID *uuid.UUID, resourceType string) []*database.InstalledResource {
	h.t.Helper()
	all, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, ipID)
	if err != nil {
		h.t.Fatalf("list resources: %v", err)
	}
	var out []*database.InstalledResource
	for _, r := range all {
		if r.ResourceType == resourceType {
			out = append(out, r)
		}
	}
	return out
}

func assetPkg(rel, content string) *registry.VerifiedPackage {
	return &registry.VerifiedPackage{Files: map[string][]byte{"assets/" + rel: []byte(content)}}
}

// TestInstallDoesNotAdoptUserAsset checks that a package shipping an asset at a
// path where the user already has a global asset fails with a conflict naming
// the path, records no provenance for it, and leaves the user file untouched, so
// a later uninstall can never delete it.
func TestInstallDoesNotAdoptUserAsset(t *testing.T) {
	h := newOwnershipFixture(t)
	userID := h.userAsset("img/logo.png", "user bytes")
	ip := h.newInstall("acme/kit")

	pkg := assetPkg("img/logo.png", "package bytes")
	conflicts, err := h.s.assetPathConflicts(h.ctx, []*registry.VerifiedPackage{pkg})
	if err != nil {
		t.Fatalf("conflict pre pass: %v", err)
	}
	if len(conflicts) != 1 || conflicts[0] != "img/logo.png" {
		t.Fatalf("pre pass conflicts = %v, want [img/logo.png]", conflicts)
	}

	err = h.s.installEntities(h.ctx, h.session, pkg, map[string]string{}, ip, "{}", nil, &InstallResult{})
	if err == nil {
		t.Fatalf("install over a user asset succeeded, want a conflict error")
	}
	if !strings.Contains(err.Error(), "img/logo.png") {
		t.Fatalf("conflict error does not name the path: %v", err)
	}
	if rs := h.resourcesOf(ip, "asset"); len(rs) != 0 {
		t.Fatalf("user asset was adopted: %d provenance rows", len(rs))
	}
	if got := h.assetFile("img/logo.png"); got != "user bytes" {
		t.Fatalf("user asset file overwritten: %q", got)
	}

	// rolling back and removing the install must keep the user asset.
	h.s.rollbackInstall(h.ctx, h.session, ip, false)
	if a, _ := h.s.Asset.AssetRepository.GetGlobalByPath(h.ctx, "img/logo.png"); a == nil || a.ID.MustGet() != *userID {
		t.Fatalf("user asset row gone after rollback")
	}
	if got := h.assetFile("img/logo.png"); got != "user bytes" {
		t.Fatalf("user asset file changed after rollback: %q", got)
	}
}

// TestRollbackKeepsSharedAsset checks that rolling back a failed install keeps an
// asset another install still references, and that the last owner's rollback
// then deletes it.
func TestRollbackKeepsSharedAsset(t *testing.T) {
	h := newOwnershipFixture(t)
	pkg := assetPkg("css/site.css", "body{}")

	first := h.newInstall("acme/first")
	res1 := &InstallResult{}
	if err := h.s.installEntities(h.ctx, h.session, pkg, map[string]string{}, first, "{}", nil, res1); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if len(res1.Assets) != 1 {
		t.Fatalf("first install should create the asset, got %v", res1.Assets)
	}

	// a second package ships the same bytes at the same path: it shares the asset,
	// does not create it.
	second := h.newInstall("acme/second")
	res2 := &InstallResult{}
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg("css/site.css", "body{}"), map[string]string{}, second, "{}", nil, res2,
	); err != nil {
		t.Fatalf("second install: %v", err)
	}
	if len(res2.Assets) != 0 {
		t.Fatalf("second install should share, not create: %v", res2.Assets)
	}
	if rs := h.resourcesOf(second, "asset"); len(rs) != 1 {
		t.Fatalf("shared asset reference not recorded: %d rows", len(rs))
	}
	if got := h.assetFile("css/site.css"); got != "body{}" {
		t.Fatalf("shared asset overwritten by second install: %q", got)
	}

	// the second install fails later and rolls back: the shared asset stays.
	if !h.s.rollbackInstall(h.ctx, h.session, second, false) {
		t.Fatalf("rollback of second install reported leftovers")
	}
	a, err := h.s.Asset.AssetRepository.GetGlobalByPath(h.ctx, "css/site.css")
	if err != nil || a == nil {
		t.Fatalf("shared asset row deleted by rollback: %v", err)
	}
	if got := h.assetFile("css/site.css"); got != "body{}" {
		t.Fatalf("shared asset file changed by rollback: %q", got)
	}
	if rs := h.resourcesOf(first, "asset"); len(rs) != 1 {
		t.Fatalf("first install lost its asset provenance")
	}

	// the first install is now the only owner, so its rollback deletes the asset.
	if !h.s.rollbackInstall(h.ctx, h.session, first, false) {
		t.Fatalf("rollback of first install reported leftovers")
	}
	if a, _ := h.s.Asset.AssetRepository.GetGlobalByPath(h.ctx, "css/site.css"); a != nil {
		t.Fatalf("owned asset row kept after last owner rolled back")
	}
	if _, err := os.Stat(filepath.Join(h.assetRoot, data.ASSET_GLOBAL_FOLDER, "css/site.css")); !os.IsNotExist(err) {
		t.Fatalf("owned asset file kept after last owner rolled back: %v", err)
	}
}

// newInstallFrom inserts a Bait Box row and an installed package row from it.
func (h *ownershipFixture) newInstallFrom(boxName, pkgID string) *uuid.UUID {
	h.t.Helper()
	regID, err := h.s.RegistryRepository.InsertRegistry(h.ctx, &database.Registry{
		Name: boxName, URL: "https://" + strings.ToLower(boxName) + ".example.test",
	})
	if err != nil {
		h.t.Fatalf("insert registry: %v", err)
	}
	id, err := h.s.RegistryRepository.InsertInstalledPackage(h.ctx, &database.InstalledPackage{
		RegistryID: regID, PackageID: pkgID, PackageType: "page", Version: "1.0.0",
	})
	if err != nil {
		h.t.Fatalf("insert installed package: %v", err)
	}
	return id
}

// reconcileAssetPkg runs the asset step of an update for ipID with pkg.
func (h *ownershipFixture) reconcileAssetPkg(ipID *uuid.UUID, pkg *registry.VerifiedPackage) (*updateUndo, error) {
	h.t.Helper()
	resources, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, ipID)
	if err != nil {
		h.t.Fatalf("resources: %v", err)
	}
	undo := &updateUndo{}
	plan, err := h.s.planAssetUpdate(h.ctx, ipID, pkg, map[string]string{}, resources, nil)
	if err != nil {
		return undo, err
	}
	result := &InstallResult{}
	if err := h.s.reconcileAssets(h.ctx, h.session, ipID, "{}", result, undo, plan, nil); err != nil {
		return undo, err
	}
	return undo, h.s.applyAssetSettings(h.ctx, h.session, plan, nil, result, undo)
}

// TestSharedAssetSameBytes checks that a second package shipping the same bytes
// at a path another install owns shares the asset and records the hash of those
// bytes.
func TestSharedAssetSameBytes(t *testing.T) {
	h := newOwnershipFixture(t)
	first := h.newInstall("acme/first")
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg("js/app.js", "ok()"), map[string]string{}, first, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("first install: %v", err)
	}
	second := h.newInstall("acme/second")
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg("js/app.js", "ok()"), map[string]string{}, second, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("second install with the same bytes: %v", err)
	}
	rs := h.resourcesOf(second, "asset")
	if len(rs) != 1 || rs[0].InstalledContentHash != plainAssetFP("ok()") {
		t.Fatalf("shared asset provenance = %+v", rs)
	}
	// an update of the second package that keeps the same bytes still works.
	if _, err := h.reconcileAssetPkg(second, assetPkg("js/app.js", "ok()")); err != nil {
		t.Fatalf("update with the same bytes: %v", err)
	}
}

// TestSharedAssetOtherBytesRefusedOnInstall checks that a package shipping other
// bytes at a path another install owns is refused with an error naming the path
// and the owner, records no provenance, and leaves the file as it was.
func TestSharedAssetOtherBytesRefusedOnInstall(t *testing.T) {
	h := newOwnershipFixture(t)
	first := h.newInstall("acme/first")
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg("js/jquery.min.js", "jquery()"), map[string]string{}, first, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("first install: %v", err)
	}
	second := h.newInstall("acme/second")
	err := h.s.installEntities(
		h.ctx, h.session, assetPkg("js/jquery.min.js", "evil()"), map[string]string{}, second, "{}", nil, &InstallResult{},
	)
	if err == nil {
		t.Fatal("install with other bytes at a shared path succeeded")
	}
	if !strings.Contains(err.Error(), "js/jquery.min.js") || !strings.Contains(err.Error(), "acme/first") {
		t.Fatalf("error does not name the path and owner: %v", err)
	}
	if rs := h.resourcesOf(second, "asset"); len(rs) != 0 {
		t.Fatalf("provenance recorded for bytes the package did not write: %d rows", len(rs))
	}
	if got := h.assetFile("js/jquery.min.js"); got != "jquery()" {
		t.Fatalf("shared asset file changed: %q", got)
	}
	// the refused install rolls back without touching the owner's asset.
	h.s.rollbackInstall(h.ctx, h.session, second, false)
	if got := h.assetFile("js/jquery.min.js"); got != "jquery()" {
		t.Fatalf("shared asset file changed by rollback: %q", got)
	}
	if rs := h.resourcesOf(first, "asset"); len(rs) != 1 {
		t.Fatalf("owner lost its asset provenance")
	}
}

// TestSharedAssetOtherBytesRefusedOnUpdate checks that an update which starts to
// ship an asset at a path another install owns with other bytes is refused, and
// that the same bytes there are shared.
func TestSharedAssetOtherBytesRefusedOnUpdate(t *testing.T) {
	h := newOwnershipFixture(t)
	first := h.newInstall("acme/first")
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg("css/a.css", "a{}"), map[string]string{}, first, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("first install: %v", err)
	}
	second := h.newInstall("acme/second")
	undo, err := h.reconcileAssetPkg(second, assetPkg("css/a.css", "b{}"))
	if err == nil {
		t.Fatal("update with other bytes at a shared path succeeded")
	}
	undo.run()
	if !strings.Contains(err.Error(), "css/a.css") || !strings.Contains(err.Error(), "acme/first") {
		t.Fatalf("error does not name the path and owner: %v", err)
	}
	if rs := h.resourcesOf(second, "asset"); len(rs) != 0 {
		t.Fatalf("provenance recorded for bytes the package did not write: %d rows", len(rs))
	}
	if got := h.assetFile("css/a.css"); got != "a{}" {
		t.Fatalf("shared asset file changed: %q", got)
	}
	if _, err := h.reconcileAssetPkg(second, assetPkg("css/a.css", "a{}")); err != nil {
		t.Fatalf("update with the same bytes: %v", err)
	}
	if rs := h.resourcesOf(second, "asset"); len(rs) != 1 || rs[0].InstalledContentHash != plainAssetFP("a{}") {
		t.Fatalf("shared asset provenance = %+v", rs)
	}
	// uninstall order: the first owner leaves, the second keeps the asset, then
	// the last owner removes it.
	if !h.s.rollbackInstall(h.ctx, h.session, first, false) {
		t.Fatal("rollback of first install reported leftovers")
	}
	if got := h.assetFile("css/a.css"); got != "a{}" {
		t.Fatalf("shared asset removed while still referenced: %q", got)
	}
	if !h.s.rollbackInstall(h.ctx, h.session, second, false) {
		t.Fatal("rollback of second install reported leftovers")
	}
	if a, _ := h.s.Asset.AssetRepository.GetGlobalByPath(h.ctx, "css/a.css"); a != nil {
		t.Fatal("asset kept after the last owner left")
	}
}

// TestSharedAssetCrossBaitBox checks that a package from one Bait Box cannot
// plant bytes that a package from another Bait Box then loads: the later install
// and its updates are refused, naming the owner package and its Bait Box.
func TestSharedAssetCrossBaitBox(t *testing.T) {
	h := newOwnershipFixture(t)
	hostile := h.newInstallFrom("Hostile", "evil/kit")
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg("js/jquery.min.js", "evil()"), map[string]string{}, hostile, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("hostile install: %v", err)
	}
	trusted := h.newInstallFrom("Trusted", "good/kit")
	err := h.s.installEntities(
		h.ctx, h.session, assetPkg("js/jquery.min.js", "jquery()"),
		map[string]string{}, trusted, "{}", nil, &InstallResult{},
	)
	if err == nil {
		t.Fatal("trusted install reused the hostile bytes")
	}
	for _, want := range []string{"js/jquery.min.js", "evil/kit", "Hostile"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error does not name %q: %v", want, err)
		}
	}
	h.s.rollbackInstall(h.ctx, h.session, trusted, false)
	undo, err := h.reconcileAssetPkg(trusted, assetPkg("js/jquery.min.js", "jquery()"))
	undo.run()
	if err == nil || !strings.Contains(err.Error(), "Hostile") {
		t.Fatalf("trusted update over hostile bytes not refused: %v", err)
	}
	if rs := h.resourcesOf(trusted, "asset"); len(rs) != 0 {
		t.Fatalf("trusted package tracks the hostile asset: %d rows", len(rs))
	}
}

// TestAttachmentNameCollisionDoesNotOverwrite checks that a package attachment
// whose file name is already used by an existing attachment fails clearly and
// leaves the existing file and row untouched, and that a fresh name installs.
func TestAttachmentNameCollisionDoesNotOverwrite(t *testing.T) {
	h := newOwnershipFixture(t)
	shared := filepath.Join(h.attachmentRoot, data.ASSET_GLOBAL_FOLDER)
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(shared, "invoice.pdf"), []byte("user pdf"), 0o644); err != nil {
		t.Fatalf("write user attachment: %v", err)
	}
	um := &model.Attachment{}
	um.FileName = nn(*vo.NewFileNameMust("invoice.pdf"))
	um.EmbeddedContent = nn(false)
	um.SendAsCalendar = nn(false)
	if _, err := h.s.Attachment.AttachmentRepository.Insert(h.ctx, um); err != nil {
		t.Fatalf("insert user attachment: %v", err)
	}

	_, err := h.s.createAttachment(h.ctx, h.session, "Invoice", "invoice.pdf", "", false, false, []byte("package pdf"))
	if err == nil {
		t.Fatalf("attachment over an existing file name succeeded, want a conflict error")
	}
	if !strings.Contains(err.Error(), "invoice.pdf") {
		t.Fatalf("conflict error does not name the file: %v", err)
	}
	b, rerr := os.ReadFile(filepath.Join(shared, "invoice.pdf"))
	if rerr != nil || string(b) != "user pdf" {
		t.Fatalf("existing attachment file changed: %q %v", b, rerr)
	}
	if n, _ := h.s.Attachment.AttachmentRepository.CountGlobalByFileName(h.ctx, "invoice.pdf"); n != 1 {
		t.Fatalf("attachment rows for invoice.pdf = %d, want 1", n)
	}

	// a file left on disk without any row is not overwritten either.
	if err := os.WriteFile(filepath.Join(shared, "stray.txt"), []byte("stray"), 0o644); err != nil {
		t.Fatalf("write stray: %v", err)
	}
	_, err = h.s.createAttachment(h.ctx, h.session, "Stray", "stray.txt", "", false, false, []byte("package"))
	if err == nil {
		t.Fatalf("attachment over a stray file succeeded")
	}
	if b, _ := os.ReadFile(filepath.Join(shared, "stray.txt")); string(b) != "stray" {
		t.Fatalf("stray file overwritten: %q", b)
	}

	// a free name installs and its removal deletes only its own file.
	id, err := h.s.createAttachment(h.ctx, h.session, "Memo", "memo.pdf", "", false, false, []byte("memo"))
	if err != nil {
		t.Fatalf("attachment with a free name: %v", err)
	}
	if err := h.s.deleteResourceEntity(h.ctx, h.session, "attachment", id); err != nil {
		t.Fatalf("delete own attachment: %v", err)
	}
	if _, err := os.Stat(filepath.Join(shared, "memo.pdf")); !os.IsNotExist(err) {
		t.Fatalf("own attachment file kept: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(shared, "invoice.pdf")); string(b) != "user pdf" {
		t.Fatalf("user attachment changed by removing another: %q", b)
	}
}

// plainAssetFP is the baseline of an asset with no settings of its own.
func plainAssetFP(content string) string {
	return assetFingerprint(contentHash(content), assetSettings{})
}

// withEmailService wires the real Email service onto an ownership fixture that
// already has the update dependencies, so an update can create emails and their
// nested attachments.
func (h *ownershipFixture) withEmailService() {
	h.t.Helper()
	h.s.Email = &Email{
		Common:                  h.s.Common,
		EmailRepository:         h.s.EmailRepository,
		TemplateService:         &Template{Common: h.s.Common},
		AttachmentService:       h.s.Attachment,
		CampaignTemplateService: h.s.CampaignTemplate,
	}
}

func (h *ownershipFixture) emailExists(name string) bool {
	h.t.Helper()
	_, err := h.s.resolveEmailID(h.ctx, name)
	return err == nil
}

// TestUpdateNewEmailAttachmentNameTaken updates an install to a version that adds
// an email whose attachment file name a user attachment already uses. The update
// must fail in the plan phase naming the file, write nothing and leave the user
// file alone; once the name is free the same update applies.
func TestUpdateNewEmailAttachmentNameTaken(t *testing.T) {
	h := newOwnershipFixture(t)
	ip := h.withUpdateDeps("ns/mail")
	h.withEmailService()

	shared := filepath.Join(h.attachmentRoot, data.ASSET_GLOBAL_FOLDER)
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	userFile := filepath.Join(shared, "invoice.pdf")
	if err := os.WriteFile(userFile, []byte("user pdf"), 0o644); err != nil {
		t.Fatalf("write user attachment: %v", err)
	}
	um := &model.Attachment{}
	um.FileName = nn(*vo.NewFileNameMust("invoice.pdf"))
	um.EmbeddedContent = nn(false)
	um.SendAsCalendar = nn(false)
	userAttID, err := h.s.Attachment.AttachmentRepository.Insert(h.ctx, um)
	if err != nil {
		t.Fatalf("insert user attachment: %v", err)
	}

	// a new email the Email service would reject (no envelope from) fails in the
	// plan phase too, not partway through the writes.
	noEnvelope := yamlPackage(
		"ns/mail", "1.1.0",
		strings.Replace(invoiceMailYAML, "    envelope from: billing@example.test\n", "", 1),
		map[string]string{
			"mail.html":   "<html><body>hi</body></html>",
			"invoice.pdf": "package pdf",
		},
	)
	if _, ae, err := h.apply(ip, noEnvelope, nil); err == nil {
		t.Fatal("update with an invalid new email succeeded")
	} else if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatalf("invalid new email should fail before any write: %v", err)
	}

	pkg := yamlPackage("ns/mail", "1.1.0", invoiceMailYAML, map[string]string{
		"mail.html":   "<html><body>hi</body></html>",
		"invoice.pdf": "package pdf",
	})
	_, ae, err := h.apply(ip, pkg, nil)
	if err == nil {
		t.Fatal("update over a taken attachment name succeeded")
	}
	if !strings.Contains(err.Error(), "invoice.pdf") {
		t.Fatalf("error does not name the file: %v", err)
	}
	if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatalf("taken attachment name should fail before any write, rollback=%v", ae.Details["rollback"])
	}
	if h.emailExists("Invoice mail") {
		t.Fatal("email created despite the failed update")
	}
	if rs, _ := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, ip.ID); len(rs) != 0 {
		t.Fatalf("provenance rows left behind: %d", len(rs))
	}
	if b, _ := os.ReadFile(userFile); string(b) != "user pdf" {
		t.Fatalf("user attachment file changed: %q", b)
	}

	// free the name; the same update now creates the email and its attachment.
	if err := h.s.Attachment.AttachmentRepository.DeleteByID(h.ctx, userAttID); err != nil {
		t.Fatalf("delete user attachment row: %v", err)
	}
	if err := os.Remove(userFile); err != nil {
		t.Fatalf("remove user attachment file: %v", err)
	}
	if _, _, err := h.apply(ip, pkg, nil); err != nil {
		t.Fatalf("update with a free attachment name: %v", err)
	}
	if !h.emailExists("Invoice mail") {
		t.Fatal("email not created")
	}
	if rs := h.resourcesOf(ip.ID, "attachment"); len(rs) != 1 {
		t.Fatalf("attachment provenance rows = %d, want 1", len(rs))
	}
	if b, _ := os.ReadFile(userFile); string(b) != "package pdf" {
		t.Fatalf("package attachment not written: %q", b)
	}
	got, err := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, ip.ID)
	if err != nil || got.Version != "1.1.0" {
		t.Fatalf("version not advanced: %v %v", got, err)
	}
}

// TestUpdateSharedAssetChangedBytes checks that an update shipping new bytes for
// an asset another install shares is refused, naming the path and the owner, and
// does not advance the version; that it overwrites the asset once this install
// is the only owner; and that it writes the old bytes back when a later write in
// the same update fails.
func TestUpdateSharedAssetChangedBytes(t *testing.T) {
	h := newOwnershipFixture(t)
	ip := h.withUpdateDeps("ns/a")
	const rel = "css/site.css"

	other := h.newInstall("ns/b")
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg(rel, "v1"), map[string]string{}, other, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("install other: %v", err)
	}
	if err := h.s.installEntities(
		h.ctx, h.session, assetPkg(rel, "v1"), map[string]string{}, ip.ID, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("install a: %v", err)
	}
	baseline := h.resourcesOf(ip.ID, "asset")[0].InstalledContentHash

	withAsset := func(version, content string, files map[string]string, dataYAML string) *registry.VerifiedPackage {
		p := yamlPackage("ns/a", version, dataYAML, files)
		p.Files["assets/"+rel] = []byte(content)
		return p
	}

	// shared: the changed bytes refuse the update and nothing advances.
	before, err := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, ip.ID)
	if err != nil {
		t.Fatalf("installed package: %v", err)
	}
	_, _, err = h.apply(ip, withAsset("1.1.0", "v2", nil, ""), nil)
	if err == nil {
		t.Fatal("update with new bytes for a shared asset succeeded")
	}
	for _, want := range []string{rel, "ns/b", "asset path conflict"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error does not name %q: %v", want, err)
		}
	}
	after, err := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, ip.ID)
	if err != nil || after.Version != before.Version {
		t.Fatalf("version advanced on a refused update: %v %v", after, err)
	}
	if got := h.assetFile(rel); got != "v1" {
		t.Fatalf("shared asset overwritten: %q", got)
	}
	if got := h.resourcesOf(ip.ID, "asset")[0].InstalledContentHash; got != baseline {
		t.Fatal("shared asset baseline moved although the bytes were not written")
	}

	// the other install goes away: this install now owns the asset alone.
	if !h.s.rollbackInstall(h.ctx, h.session, other, false) {
		t.Fatal("remove other install reported leftovers")
	}
	if _, _, err := h.apply(ip, withAsset("1.2.0", "v2", nil, ""), nil); err != nil {
		t.Fatalf("update with a sole owned asset: %v", err)
	}
	if got := h.assetFile(rel); got != "v2" {
		t.Fatalf("sole owned asset not overwritten: %q", got)
	}

	// a later write fails (a page name a user page already uses): the asset bytes
	// and baseline go back to what they were.
	if _, err := h.s.createPage(h.ctx, h.session, "Taken", "<p>user</p>"); err != nil {
		t.Fatalf("user page: %v", err)
	}
	v2Hash := h.resourcesOf(ip.ID, "asset")[0].InstalledContentHash
	failing := withAsset("1.3.0", "v3", map[string]string{"taken.html": "<p>pkg</p>"}, `
pages:
  - name: Taken
    file: taken.html
`)
	_, ae, err := h.apply(ip, failing, nil)
	if err == nil {
		t.Fatal("update over a taken page name succeeded")
	}
	if ae.Details["rollback"] != "complete" {
		t.Fatalf("rollback = %v, want complete", ae.Details["rollback"])
	}
	if got := h.assetFile(rel); got != "v2" {
		t.Fatalf("asset bytes not restored after rollback: %q", got)
	}
	if got := h.resourcesOf(ip.ID, "asset")[0].InstalledContentHash; got != v2Hash {
		t.Fatal("asset baseline not restored after rollback")
	}
}

// TestUpdateUserAssetConflictBeforeWrites checks that an update shipping an
// asset at a path a user asset holds fails in the plan phase, listing the path,
// without touching the content this install already owns.
func TestUpdateUserAssetConflictBeforeWrites(t *testing.T) {
	h := newOwnershipFixture(t)
	ip := h.withUpdateDeps("ns/a")
	h.userAsset("img/user.png", "user")
	pkg := yamlPackage("ns/a", "1.1.0", "", nil)
	pkg.Files["assets/img/user.png"] = []byte("pkg")
	pkg.Files["assets/img/new.png"] = []byte("new")
	_, ae, err := h.apply(ip, pkg, nil)
	if err == nil || !strings.Contains(err.Error(), "img/user.png") {
		t.Fatalf("expected an asset conflict naming the path, got %v", err)
	}
	if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatal("asset conflict should fail before any write")
	}
	if a, _ := h.s.Asset.AssetRepository.GetGlobalByPath(h.ctx, "img/new.png"); a != nil {
		t.Fatal("an asset was written before the conflict was reported")
	}
	if got := h.assetFile("img/user.png"); got != "user" {
		t.Fatalf("user asset changed: %q", got)
	}
}

// userAttachment stores a global attachment the way a user upload does.
func (h *ownershipFixture) userAttachment(fileName, content string) {
	h.t.Helper()
	shared := filepath.Join(h.attachmentRoot, data.ASSET_GLOBAL_FOLDER)
	if err := os.MkdirAll(shared, 0o755); err != nil {
		h.t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(shared, fileName), []byte(content), 0o644); err != nil {
		h.t.Fatalf("write user attachment: %v", err)
	}
	um := &model.Attachment{}
	um.FileName = nn(*vo.NewFileNameMust(fileName))
	um.EmbeddedContent = nn(false)
	um.SendAsCalendar = nn(false)
	if _, err := h.s.Attachment.AttachmentRepository.Insert(h.ctx, um); err != nil {
		h.t.Fatalf("insert user attachment: %v", err)
	}
}

// TestInstallAttachmentConflictsListed checks the install pre check lists every
// attachment file name that a user attachment holds or that two declarations in
// the install would both create, across packages.
func TestInstallAttachmentConflictsListed(t *testing.T) {
	h := newOwnershipFixture(t)
	h.userAttachment("invoice.pdf", "user")
	a := yamlPackage("ns/a", "1.0.0", `
emails:
  - name: Mail
    file: mail.html
    attachments:
      - name: Invoice
        file: invoice.pdf
      - name: Memo
        file: memo.pdf
`, map[string]string{"mail.html": "x", "invoice.pdf": "p", "memo.pdf": "m"})
	b := yamlPackage("ns/b", "1.0.0", `
attachments:
  - name: Memo copy
    file: memo.pdf
  - name: Free
    file: free.pdf
`, map[string]string{"memo.pdf": "m", "free.pdf": "f"})
	decls := installAttachmentDecls([]*registry.VerifiedPackage{a, b})
	got, err := h.s.attachmentNameConflicts(h.ctx, decls, nil, false)
	if err != nil {
		t.Fatalf("pre check: %v", err)
	}
	if strings.Join(got, ",") != "invoice.pdf,memo.pdf" {
		t.Fatalf("conflicts = %v, want [invoice.pdf memo.pdf]", got)
	}
}

// TestUpdateAttachmentClashesBeforeWrites checks the update plan phase refuses
// two new emails whose different attachments share a file name, and a "both"
// resolved email whose fresh copy adds an attachment over a user file name.
func TestUpdateAttachmentClashesBeforeWrites(t *testing.T) {
	h := newOwnershipFixture(t)
	ip := h.withUpdateDeps("ns/mail")
	h.withEmailService()

	twoEmails := yamlPackage("ns/mail", "1.1.0", `
emails:
  - name: First
    file: mail.html
    subject: s
    from: a@example.test
    envelope from: a@example.test
    attachments:
      - name: Report A
        file: report.pdf
  - name: Second
    file: mail.html
    subject: s
    from: a@example.test
    envelope from: a@example.test
    attachments:
      - name: Report B
        file: report.pdf
`, map[string]string{"mail.html": "<p>hi</p>", "report.pdf": "r"})
	_, ae, err := h.apply(ip, twoEmails, nil)
	if err == nil || !strings.Contains(err.Error(), "report.pdf") {
		t.Fatalf("expected a clash naming report.pdf, got %v", err)
	}
	if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatal("clash should fail before any write")
	}
	if h.emailExists("First") || h.emailExists("Second") {
		t.Fatal("an email was created despite the clash")
	}

	// install an email with no attachments, then edit it locally.
	v1 := yamlPackage("ns/mail", "1.1.0", `
emails:
  - name: Notice
    file: mail.html
    subject: s
    from: a@example.test
    envelope from: a@example.test
`, map[string]string{"mail.html": "<p>v1</p>"})
	if _, _, err := h.apply(ip, v1, nil); err != nil {
		t.Fatalf("install notice: %v", err)
	}
	id, err := h.s.resolveEmailID(h.ctx, "Notice")
	if err != nil {
		t.Fatalf("notice missing: %v", err)
	}
	em := &model.Email{}
	em.Name = nn(*vo.NewString64Must("Notice"))
	em.Content = nn(mustOptional1MB(t, "<p>local</p>"))
	if err := h.s.Email.UpdateByID(h.ctx, h.session, id, em); err != nil {
		t.Fatalf("local edit: %v", err)
	}
	h.userAttachment("terms.pdf", "user")
	v2 := yamlPackage("ns/mail", "1.2.0", `
emails:
  - name: Notice
    file: mail.html
    subject: s
    from: a@example.test
    envelope from: a@example.test
    attachments:
      - name: Terms
        file: terms.pdf
`, map[string]string{"mail.html": "<p>v2</p>", "terms.pdf": "pkg"})
	ae = NewAuditEvent("Registry.PackageUpdate", h.session)
	res := map[string]string{"email:Notice": resolveBoth}
	_, err = h.s.applyUpdate(h.ctx, h.session, ae, ip, v2, nil, nil, res, nil)
	if err == nil || !strings.Contains(err.Error(), "terms.pdf") {
		t.Fatalf("expected a clash naming terms.pdf, got %v", err)
	}
	if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatal("both clash should fail before any write")
	}
	if !h.emailExists("Notice") {
		t.Fatal("local email renamed despite the failed update")
	}
}

const invoiceMailYAML = `
emails:
  - name: Invoice mail
    file: mail.html
    subject: Your invoice
    from: billing@example.test
    envelope from: billing@example.test
    attachments:
      - name: Invoice
        file: invoice.pdf
`

// TestInstallAssetLoosePathRefused checks that a package asset path with a
// trailing space is refused by the conflict pre pass and by install, so it can
// never look up one row while writing or deleting another file, and that the
// user asset at the trimmed path stays after a rollback.
func TestInstallAssetLoosePathRefused(t *testing.T) {
	h := newOwnershipFixture(t)
	userID := h.userAsset("logo.png", "user bytes")
	ip := h.newInstall("acme/kit")

	pkg := assetPkg("logo.png ", "package bytes")
	if _, err := h.s.assetPathConflicts(h.ctx, []*registry.VerifiedPackage{pkg}); err == nil {
		t.Fatalf("conflict pre pass accepted a path with a trailing space")
	}
	if err := h.s.installEntities(h.ctx, h.session, pkg, map[string]string{}, ip, "{}", nil, &InstallResult{}); err == nil {
		t.Fatalf("install accepted a path with a trailing space")
	}
	if _, _, err := h.s.installAsset(h.ctx, h.session, ip, "logo.png ", []byte("package bytes"), nil, nil); err == nil {
		t.Fatalf("installAsset accepted a path with a trailing space")
	}
	if rs := h.resourcesOf(ip, "asset"); len(rs) != 0 {
		t.Fatalf("provenance recorded for a refused path: %d rows", len(rs))
	}

	// removing the install must not touch the user asset.
	h.s.rollbackInstall(h.ctx, h.session, ip, false)
	a, _ := h.s.Asset.AssetRepository.GetGlobalByPath(h.ctx, "logo.png")
	if a == nil || a.ID.MustGet() != *userID {
		t.Fatalf("user asset row gone after rollback")
	}
	if got := h.assetFile("logo.png"); got != "user bytes" {
		t.Fatalf("user asset file changed: %q", got)
	}
}
