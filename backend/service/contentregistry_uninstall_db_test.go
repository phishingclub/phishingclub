package service

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
)

// installLoginPage installs a one page package from a fake registry and returns
// its installed package row and the page id.
func installLoginPage(t *testing.T, h *ownershipFixture) (*database.InstalledPackage, *uuid.UUID) {
	t.Helper()
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h.s.CampaignTemplateRepository = &repository.CampaignTemplate{DB: h.db}
	h.s.CampaignTemplate = h.s.Page.CampaignTemplateService
	srv := fakeRegistry(t, map[string]fakeArchive{
		"acme/login": buildFakeArchive(t, "acme/login", "page", nil, map[string]string{
			"content/login/data.yaml":  "pages:\n  - name: Login\n    file: index.html\n",
			"content/login/index.html": "<html>login</html>",
		}),
	})
	regID, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "fake", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatalf("insert registry: %v", err)
	}
	if _, err := h.s.Install(h.ctx, h.session, regID, "acme", "login", nil, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	ip, err := h.s.RegistryRepository.GetInstalledPackage(h.ctx, regID, "acme/login")
	if err != nil {
		t.Fatalf("installed row: %v", err)
	}
	pageID, ok := h.pageIDByName("Login")
	if !ok {
		t.Fatalf("page not installed")
	}
	return ip, pageID
}

// insertCampaign adds a campaign row and returns its id.
func insertCampaign(
	t *testing.T,
	h *ownershipFixture,
	name string,
	templateID, denyPageID *uuid.UUID,
	closeAt *time.Time,
) uuid.UUID {
	t.Helper()
	now := time.Now()
	id := uuid.New()
	row := &database.Campaign{
		ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: name,
		CampaignTemplateID: templateID, DenyPageID: denyPageID, CloseAt: closeAt,
	}
	if err := h.db.Create(row).Error; err != nil {
		t.Fatalf("insert campaign: %v", err)
	}
	return id
}

func campaignRow(t *testing.T, h *ownershipFixture, id uuid.UUID) database.Campaign {
	t.Helper()
	var row database.Campaign
	if err := h.db.Where("id = ?", id.String()).First(&row).Error; err != nil {
		t.Fatalf("campaign %s: %v", id, err)
	}
	return row
}

// TestUninstallPreviewMatchesRemove checks the preview splits campaigns the way
// the delete paths treat them. While an open campaign uses the page as its deny
// page, the page delete is refused: the preview lists the page as blocked and
// nothing as closed or changed, and remove keeps the page and changes no
// campaign. Once that campaign is closed, a campaign without a close time and
// one that has a later close time are both closed now, and the closed campaign
// loses its deny page. Remove must then close exactly the campaigns
// the preview listed as closed.
func TestUninstallPreviewMatchesRemove(t *testing.T) {
	h := newOwnershipFixture(t)
	ip, pageID := installLoginPage(t, h)

	now := time.Now()
	tplID := uuid.New()
	identID := uuid.New()
	if err := h.db.Create(&database.CampaignTemplate{
		ID: &tplID, CreatedAt: &now, UpdatedAt: &now, Name: "Tpl", LandingPageID: pageID,
		URLIdentifierID: &identID, StateIdentifierID: &identID,
	}).Error; err != nil {
		t.Fatalf("insert template: %v", err)
	}
	future := now.Add(48 * time.Hour).UTC().Truncate(time.Second)
	openID := insertCampaign(t, h, "Open", &tplID, nil, nil)
	scheduledID := insertCampaign(t, h, "Scheduled", &tplID, nil, &future)
	otherTpl := uuid.New()
	denyOnlyID := insertCampaign(t, h, "DenyOnly", &otherTpl, pageID, nil)

	// the open campaign DenyOnly holds the page
	preview, err := h.s.UninstallPreview(h.ctx, h.session, ip.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(preview.Blocked) != 1 || preview.Blocked[0].Name != "Login" ||
		preview.Blocked[0].ResourceType != "page" || preview.Blocked[0].UsedByCount != 1 ||
		len(preview.Blocked[0].UsedBy) != 1 || preview.Blocked[0].UsedBy[0] != "campaign DenyOnly" {
		t.Fatalf("expected the Login page blocked by campaign DenyOnly, got %+v", preview.Blocked)
	}
	if preview.CampaignCount != 0 || preview.ChangedCount != 0 {
		t.Fatalf("a page that stays changes no campaign, got closed %+v, changed %+v",
			preview.Campaigns, preview.Changed)
	}
	err = h.s.Remove(h.ctx, h.session, ip.ID)
	if err == nil || !strings.Contains(err.Error(), "stay installed") || !strings.Contains(err.Error(), "DenyOnly") {
		t.Fatalf("expected remove to keep the page used by DenyOnly, got %v", err)
	}
	if _, ok := h.pageIDByName("Login"); !ok {
		t.Fatalf("the Login page should stay installed")
	}
	if _, err := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, ip.ID); err != nil {
		t.Fatalf("the package should stay installed: %v", err)
	}
	if row := campaignRow(t, h, denyOnlyID); row.DenyPageID == nil || *row.DenyPageID != *pageID {
		t.Fatalf("DenyOnly should keep its deny page, got %v", row.DenyPageID)
	}
	if row := campaignRow(t, h, openID); row.CloseAt != nil {
		t.Fatalf("Open should not be closed while the page stays, got %v", row.CloseAt)
	}

	// once DenyOnly is closed the page goes and DenyOnly loses it
	if err := h.db.Model(&database.Campaign{}).Where("id = ?", denyOnlyID.String()).
		Update("closed_at", now).Error; err != nil {
		t.Fatalf("close DenyOnly: %v", err)
	}
	preview, err = h.s.UninstallPreview(h.ctx, h.session, ip.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(preview.Blocked) != 0 {
		t.Fatalf("a closed campaign does not hold the page, got %+v", preview.Blocked)
	}
	// a campaign with a later close time is closed now too
	if preview.CampaignCount != 2 || len(preview.Campaigns) != 2 {
		t.Fatalf("expected Open and Scheduled to be closed, got %+v", preview.Campaigns)
	}
	if preview.ChangedCount != 0 {
		t.Fatalf("a closed campaign is not listed as changed, got %+v", preview.Changed)
	}

	if err := h.s.Remove(h.ctx, h.session, ip.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := h.pageIDByName("Login"); ok {
		t.Fatalf("the Login page should be removed")
	}
	var closed []string
	for _, id := range []uuid.UUID{openID, scheduledID, denyOnlyID} {
		row := campaignRow(t, h, id)
		if row.CloseAt == nil {
			continue
		}
		// a close time set by the remove is not far in the future
		if row.CloseAt.Before(now.Add(time.Hour)) {
			closed = append(closed, row.Name)
		}
	}
	var previewClosed []string
	for _, c := range preview.Campaigns {
		previewClosed = append(previewClosed, c.Name)
	}
	sort.Strings(closed)
	sort.Strings(previewClosed)
	if strings.Join(closed, ",") != strings.Join(previewClosed, ",") {
		t.Fatalf("remove closed %v but the preview listed %v", closed, previewClosed)
	}
	if row := campaignRow(t, h, scheduledID); row.CloseAt == nil || !row.CloseAt.Before(future) {
		t.Fatalf("the later close time of Scheduled should be brought forward, got %v", row.CloseAt)
	}
	if row := campaignRow(t, h, denyOnlyID); row.DenyPageID != nil {
		t.Fatalf("the closed DenyOnly should have lost its deny page")
	}
}

// TestUninstallPreviewBlockedMemberKeepsItsMembers checks a bundle whose
// referenced package has a page an open campaign filters with: remove keeps
// that package and so the package it references, and the preview lists only
// the packages remove gets to. Uninstalling the blocked package itself takes
// none of its members.
func TestUninstallPreviewBlockedMemberKeepsItsMembers(t *testing.T) {
	h := newOwnershipFixture(t)
	member, pageID := installLoginPage(t, h)
	bundleID := h.newInstall("acme/bundle")
	subID := h.newInstall("acme/sub")
	for _, id := range []*uuid.UUID{member.ID, subID} {
		if err := h.s.RegistryRepository.SetInstalledAsDependency(h.ctx, id, true); err != nil {
			t.Fatalf("mark dependency: %v", err)
		}
	}
	if err := h.s.RegistryRepository.InsertPackageMember(h.ctx, bundleID, member.ID); err != nil {
		t.Fatalf("link member: %v", err)
	}
	if err := h.s.RegistryRepository.InsertPackageMember(h.ctx, member.ID, subID); err != nil {
		t.Fatalf("link sub member: %v", err)
	}
	otherTpl := uuid.New()
	insertCampaign(t, h, "DenyOnly", &otherTpl, pageID, nil)

	preview, err := h.s.UninstallPreview(h.ctx, h.session, bundleID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if strings.Join(preview.Members, ",") != "acme/login" {
		t.Fatalf("expected only acme/login to be reached, got %v", preview.Members)
	}
	if len(preview.Blocked) != 1 || preview.Blocked[0].PackageID != "acme/login" {
		t.Fatalf("expected the Login page of acme/login blocked, got %+v", preview.Blocked)
	}
	preview, err = h.s.UninstallPreview(h.ctx, h.session, member.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(preview.Members) != 0 || len(preview.Blocked) != 1 {
		t.Fatalf("a blocked package takes no members, got members %v blocked %+v", preview.Members, preview.Blocked)
	}

	if err := h.s.Remove(h.ctx, h.session, bundleID); err == nil {
		t.Fatalf("expected remove to be incomplete")
	}
	for _, id := range []*uuid.UUID{member.ID, subID} {
		if _, err := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, id); err != nil {
			t.Fatalf("package %s should stay installed: %v", id, err)
		}
	}
}

// TestUninstallPreviewFlagsRemovedAllowList checks a campaign whose only allow
// list the uninstall deletes is flagged as reachable by everyone, while one that
// keeps another allow list is listed without that flag.
func TestUninstallPreviewFlagsRemovedAllowList(t *testing.T) {
	h := newOwnershipFixture(t)
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}, &database.CampaignAllowDeny{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h.regFixture.withAllowDenyService()
	h.s.CampaignTemplateRepository = &repository.CampaignTemplate{DB: h.db}
	h.s.CampaignTemplate = h.s.Page.CampaignTemplateService

	ipID := h.newInstall("acme/filter")
	officeID, err := h.s.createAllowDeny(h.ctx, h.session, "Office", true, "10.0.0.0/8", "", "", "", "")
	if err != nil {
		t.Fatalf("create allow list: %v", err)
	}
	if err := h.s.recordResource(
		h.ctx, ipID, "allowdeny", "Office", officeID, h.s.storedAllowDenyHash(h.ctx, officeID), "{}",
	); err != nil {
		t.Fatalf("record resource: %v", err)
	}
	userListID, err := h.s.createAllowDeny(h.ctx, h.session, "User list", true, "192.168.0.0/16", "", "", "", "")
	if err != nil {
		t.Fatalf("create user allow list: %v", err)
	}

	tpl := uuid.New()
	onlyID := insertCampaign(t, h, "OnlyOffice", &tpl, nil, nil)
	bothID := insertCampaign(t, h, "Both", &tpl, nil, nil)
	for _, link := range []struct{ c, ad *uuid.UUID }{{&onlyID, officeID}, {&bothID, officeID}, {&bothID, userListID}} {
		if err := h.db.Create(&database.CampaignAllowDeny{CampaignID: link.c, AllowDenyID: link.ad}).Error; err != nil {
			t.Fatalf("link allow list: %v", err)
		}
	}

	preview, err := h.s.UninstallPreview(h.ctx, h.session, ipID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.CampaignCount != 0 {
		t.Fatalf("an allow list delete closes no campaign, got %+v", preview.Campaigns)
	}
	if preview.ChangedCount != 2 {
		t.Fatalf("expected both campaigns to be changed, got %+v", preview.Changed)
	}
	for _, c := range preview.Changed {
		switch c.Name {
		case "OnlyOffice":
			if !c.OpenToEveryone || !strings.Contains(c.Losses[0], "reachable by everyone") {
				t.Fatalf("OnlyOffice should be flagged as reachable by everyone, got %+v", c)
			}
		case "Both":
			if c.OpenToEveryone {
				t.Fatalf("Both keeps another allow list and should not be flagged, got %+v", c)
			}
		default:
			t.Fatalf("unexpected campaign %q", c.Name)
		}
		if !strings.Contains(strings.Join(c.Losses, ";"), `allow list "Office" removed`) {
			t.Fatalf("expected the allow list loss for %s, got %v", c.Name, c.Losses)
		}
	}
}

// TestRollbackInstallRunsOnCancelledContext checks a rollback still removes
// everything when the request context has already ended.
func TestRollbackInstallRunsOnCancelledContext(t *testing.T) {
	h := newOwnershipFixture(t)
	ip, _ := installLoginPage(t, h)

	ctx, cancel := context.WithCancel(h.ctx)
	cancel()
	if !h.s.rollbackInstall(ctx, h.session, ip.ID, false) {
		t.Fatalf("rollback on a cancelled context did not complete")
	}
	if _, ok := h.pageIDByName("Login"); ok {
		t.Fatalf("the installed page should be removed")
	}
	if _, err := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, ip.ID); err == nil {
		t.Fatalf("the installed package row should be removed")
	}
}

// TestRemoveUnauthorizedDoesNotWaitOnLock checks a caller without access is
// refused at once, even while another operation holds the lock.
func TestRemoveUnauthorizedDoesNotWaitOnLock(t *testing.T) {
	h := newOwnershipFixture(t)
	unlock, err := h.s.lockOps(h.ctx)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	defer unlock()
	session := &model.Session{
		IP: "127.0.0.1",
		User: &model.User{
			ID:   nn(uuid.New()),
			Role: &model.Role{ID: uuid.New(), Name: data.RoleCompanyUser},
		},
	}
	ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	id := uuid.New()
	start := time.Now()
	if err := h.s.Remove(ctx, session, &id); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("expected ErrAuthorizationFailed, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("unauthorized remove waited on the lock")
	}
}

// createAllowDeny creates an allow deny list the way an install would, for tests
// that need one owned by a package.
func (s *ContentRegistry) createAllowDeny(
	ctx context.Context,
	session *model.Session,
	name string,
	allowed bool,
	cidrs, countryCodes, asns, ja4, headersJSON string,
) (*uuid.UUID, error) {
	m, err := buildAllowDenyModel(name, allowed, cidrs, countryCodes, asns, ja4, headersJSON)
	if err != nil {
		return nil, err
	}
	return s.AllowDeny.Create(ctx, session, m)
}

// storedAllowDenyHash is the content hash of a stored allow deny list.
func (s *ContentRegistry) storedAllowDenyHash(ctx context.Context, id *uuid.UUID) string {
	return s.storedHash(ctx, "allowdeny", id)
}

// TestUninstallPreviewDeletedTemplateClosesNow checks a campaign whose template
// the removal deletes is listed as closed, also when it already has a later close
// time, and that remove then closes it now
func TestUninstallPreviewDeletedTemplateClosesNow(t *testing.T) {
	h := newOwnershipFixture(t)
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h.s.CampaignTemplateRepository = &repository.CampaignTemplate{DB: h.db}
	h.s.CampaignTemplate = h.s.Page.CampaignTemplateService

	now := time.Now()
	tplID := uuid.New()
	identID := uuid.New()
	if err := h.db.Create(&database.CampaignTemplate{
		ID: &tplID, CreatedAt: &now, UpdatedAt: &now, Name: "Pkg tpl",
		URLIdentifierID: &identID, StateIdentifierID: &identID,
	}).Error; err != nil {
		t.Fatalf("insert template: %v", err)
	}
	ipID := h.newInstall("acme/tpl")
	if err := h.s.recordResource(h.ctx, ipID, "campaigntemplate", "Pkg tpl", &tplID, "x", "{}"); err != nil {
		t.Fatalf("record resource: %v", err)
	}
	future := now.Add(72 * time.Hour).UTC().Truncate(time.Second)
	laterID := insertCampaign(t, h, "Later", &tplID, nil, &future)

	preview, err := h.s.UninstallPreview(h.ctx, h.session, ipID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.CampaignCount != 1 || len(preview.Campaigns) != 1 || preview.Campaigns[0].Name != "Later" {
		t.Fatalf("expected Later to be listed as closed, got %+v", preview.Campaigns)
	}
	if err := h.s.Remove(h.ctx, h.session, ipID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if row := campaignRow(t, h, laterID); row.CloseAt == nil || !row.CloseAt.Before(now.Add(time.Hour)) {
		t.Fatalf("Later should close now, close at is %v", row.CloseAt)
	}
}

// TestRemoveBundleRetryAfterMemberFailure removes a bundle whose member's page
// cannot be deleted. The first uninstall reports the failure and keeps the
// bundle, the member and the link; once the block is gone a retry removes
// everything.
func TestRemoveBundleRetryAfterMemberFailure(t *testing.T) {
	h := newRegFixture(t)
	bundle := h.withUpdateDeps("ns/bundle")

	memberID := uuid.New()
	member := h.insertPackage(&memberID, "ns/member")
	if err := h.db.Model(&database.InstalledPackage{}).
		Where("id = ?", member.ID).
		Update("installed_as_dependency", true).Error; err != nil {
		t.Fatalf("mark dependency: %v", err)
	}
	if err := h.s.RegistryRepository.InsertPackageMember(h.ctx, bundle.ID, member.ID); err != nil {
		t.Fatalf("link member: %v", err)
	}
	install := func(ipID *uuid.UUID, name string) {
		pkg, docs := pageDocs(name, name+".html", "<p>"+name+"</p>")
		if err := h.s.installDocEntities(
			h.ctx, h.session, pkg, "", docs[0].dy, map[string]string{}, ipID, "{}", nil, &InstallResult{},
		); err != nil {
			t.Fatalf("install %s: %v", name, err)
		}
	}
	install(bundle.ID, "BundlePage")
	install(member.ID, "MemberPage")

	if err := testdb.CreateFailTrigger(h.db, "block_member_page", "BEFORE DELETE", "pages", "old.name = 'MemberPage'", "blocked"); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	err := h.s.Remove(h.ctx, h.session, bundle.ID)
	if err == nil || !strings.Contains(err.Error(), "uninstall incomplete") {
		t.Fatalf("expected an incomplete uninstall, got %v", err)
	}
	if _, ok := h.pageIDByName("BundlePage"); ok {
		t.Fatal("bundle page not removed on the first pass")
	}
	if _, ok := h.pageIDByName("MemberPage"); !ok {
		t.Fatal("blocked member page was removed")
	}
	if _, gerr := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, bundle.ID); gerr != nil {
		t.Fatalf("bundle row removed although a member failed: %v", gerr)
	}
	if _, gerr := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, member.ID); gerr != nil {
		t.Fatalf("member row removed although its page failed: %v", gerr)
	}
	if ms, _ := h.s.RegistryRepository.GetPackageMembers(h.ctx, bundle.ID); len(ms) != 1 {
		t.Fatalf("member link rows = %d, want 1", len(ms))
	}
	if rs, _ := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, member.ID); len(rs) != 1 {
		t.Fatalf("member provenance rows = %d, want 1", len(rs))
	}

	if err := testdb.DropFailTrigger(h.db, "block_member_page", "pages"); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if err := h.s.Remove(h.ctx, h.session, bundle.ID); err != nil {
		t.Fatalf("retry uninstall: %v", err)
	}
	if _, ok := h.pageIDByName("MemberPage"); ok {
		t.Fatal("member page left after retry")
	}
	for _, id := range []*uuid.UUID{bundle.ID, member.ID} {
		if _, gerr := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, id); gerr == nil {
			t.Fatalf("package %s still installed after retry", id)
		}
	}
	if ms, _ := h.s.RegistryRepository.GetPackageMembers(h.ctx, bundle.ID); len(ms) != 0 {
		t.Fatalf("member links left after retry: %d", len(ms))
	}
}

// TestUninstallPreviewCampaignsAndEdits checks the uninstall preview names the
// running campaign whose template uses an installed page, skips a closed one,
// and flags the page once it was edited after install.
func TestUninstallPreviewCampaignsAndEdits(t *testing.T) {
	h := newOwnershipFixture(t)
	ip, pageID := installLoginPage(t, h)

	preview, err := h.s.UninstallPreview(h.ctx, h.session, ip.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.CampaignCount != 0 || len(preview.Edited) != 0 {
		t.Fatalf("fresh install should affect nothing, got %+v", preview)
	}

	now := time.Now()
	tplID := uuid.New()
	identID := uuid.New()
	if err := h.db.Create(&database.CampaignTemplate{
		ID: &tplID, CreatedAt: &now, UpdatedAt: &now, Name: "Tpl", LandingPageID: pageID,
		URLIdentifierID: &identID, StateIdentifierID: &identID,
	}).Error; err != nil {
		t.Fatalf("insert template: %v", err)
	}
	past := now.Add(-time.Hour)
	for _, c := range []struct {
		name     string
		closedAt *time.Time
	}{{"Running", nil}, {"Done", &past}} {
		id := uuid.New()
		row := &database.Campaign{
			ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: c.name,
			CampaignTemplateID: &tplID, ClosedAt: c.closedAt,
		}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatalf("insert campaign: %v", err)
		}
	}
	h.editPage(pageID, "<html>edited</html>")

	preview, err = h.s.UninstallPreview(h.ctx, h.session, ip.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.CampaignCount != 1 || len(preview.Campaigns) != 1 || preview.Campaigns[0].Name != "Running" {
		t.Fatalf("expected only the running campaign, got %+v", preview.Campaigns)
	}
	if len(preview.Edited) != 1 || preview.Edited[0].ResourceType != "page" || preview.Edited[0].Name != "Login" {
		t.Fatalf("expected the edited page, got %+v", preview.Edited)
	}
}

// withPrograms wires the program tables and repository into a registry fixture
func withPrograms(t *testing.T, h *ownershipFixture) {
	t.Helper()
	if err := h.db.AutoMigrate(
		&database.InstalledPackageMember{},
		&database.Program{},
		&database.ProgramLanguageRoute{},
		&database.ProgramStep{},
		&database.ProgramAllowDeny{},
		&database.ProgramWebhook{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h.s.CampaignTemplateRepository = &repository.CampaignTemplate{DB: h.db}
	h.s.CampaignTemplate = h.s.Page.CampaignTemplateService
	h.s.CampaignTemplate.ProgramRepository = &repository.Program{DB: h.db}
	h.s.Page.ProgramRepository = h.s.CampaignTemplate.ProgramRepository
}

// insertProgram adds a program with one step on the template and its hidden
// campaign, and returns the program id
func insertProgram(t *testing.T, h *ownershipFixture, name string, closed bool, templateID, denyPageID *uuid.UUID) uuid.UUID {
	t.Helper()
	now := time.Now()
	id, stepID, campaignID := uuid.New(), uuid.New(), uuid.New()
	row := &database.Program{ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: name, DenyPageID: denyPageID}
	if closed {
		row.ClosedAt = &now
	}
	if err := h.db.Create(row).Error; err != nil {
		t.Fatalf("insert program: %v", err)
	}
	if templateID != nil {
		if err := h.db.Create(&database.ProgramStep{
			ID: &stepID, CreatedAt: &now, UpdatedAt: &now, ProgramID: &id, CampaignTemplateID: templateID,
		}).Error; err != nil {
			t.Fatalf("insert step: %v", err)
		}
	}
	if err := h.db.Create(&database.Campaign{
		ID: &campaignID, CreatedAt: &now, UpdatedAt: &now,
		Name:               "__program:" + stepID.String() + ":0:abcd1234",
		CampaignTemplateID: templateID, DenyPageID: denyPageID, ProgramID: &id,
	}).Error; err != nil {
		t.Fatalf("insert hidden campaign: %v", err)
	}
	return id
}

// TestUninstallBlockedByOpenProgramTemplate checks the preview names the open
// program that uses a template the uninstall deletes, never its hidden
// campaign, that the uninstall is refused up front, and that a closed program
// does not block
func TestUninstallBlockedByOpenProgramTemplate(t *testing.T) {
	h := newOwnershipFixture(t)
	withPrograms(t, h)
	now := time.Now()
	tplID, identID := uuid.New(), uuid.New()
	if err := h.db.Create(&database.CampaignTemplate{
		ID: &tplID, CreatedAt: &now, UpdatedAt: &now, Name: "Pkg tpl",
		URLIdentifierID: &identID, StateIdentifierID: &identID,
	}).Error; err != nil {
		t.Fatalf("insert template: %v", err)
	}
	ipID := h.newInstall("acme/tpl")
	if err := h.s.recordResource(h.ctx, ipID, "campaigntemplate", "Pkg tpl", &tplID, "x", "{}"); err != nil {
		t.Fatalf("record resource: %v", err)
	}
	openID := insertProgram(t, h, "Quarterly", false, &tplID, nil)
	insertProgram(t, h, "Archived", true, &tplID, nil)

	preview, err := h.s.UninstallPreview(h.ctx, h.session, ipID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	for _, c := range preview.Campaigns {
		if strings.HasPrefix(c.Name, "__program:") {
			t.Fatalf("a hidden program campaign was listed: %+v", c)
		}
	}
	if len(preview.Programs) != 1 || preview.Programs[0].Name != "Quarterly" || !preview.Programs[0].Blocks ||
		preview.Programs[0].ID != openID.String() || preview.ProgramCount != 1 || !preview.ProgramsBlock {
		t.Fatalf("expected only the open program, blocking, got %+v", preview.Programs)
	}

	err = h.s.Remove(h.ctx, h.session, ipID)
	var validation errs.ValidationError
	if !errors.As(err, &validation) || !strings.Contains(err.Error(), "Quarterly") {
		t.Fatalf("expected a refusal naming the program, got %v", err)
	}
	var count int64
	h.db.Model(&database.CampaignTemplate{}).Where("id = ?", tplID.String()).Count(&count)
	if count != 1 {
		t.Fatal("a refused uninstall must delete nothing")
	}

	// once the program is closed the uninstall goes through
	if err := h.db.Model(&database.Program{}).Where("id = ?", openID.String()).Update("closed_at", now).Error; err != nil {
		t.Fatalf("close program: %v", err)
	}
	if err := h.s.Remove(h.ctx, h.session, ipID); err != nil {
		t.Fatalf("remove after close: %v", err)
	}
}

// TestUninstallPreviewNamesProgramUsingPage checks a page an open program uses
// as deny page is listed as blocked under the program, never its hidden
// campaign, and that remove keeps it. Once the program is closed the page is
// removed.
func TestUninstallPreviewNamesProgramUsingPage(t *testing.T) {
	h := newOwnershipFixture(t)
	withPrograms(t, h)
	ip, pageID := installLoginPage(t, h)
	programID := insertProgram(t, h, "Always on", false, nil, pageID)

	preview, err := h.s.UninstallPreview(h.ctx, h.session, ip.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.ChangedCount != 0 || preview.ProgramCount != 0 {
		t.Fatalf("a page that stays changes nothing, got changed %+v programs %+v", preview.Changed, preview.Programs)
	}
	if len(preview.Blocked) != 1 || strings.Join(preview.Blocked[0].UsedBy, ",") != "program Always on" {
		t.Fatalf("expected the page blocked by program Always on, got %+v", preview.Blocked)
	}
	if err := h.s.Remove(h.ctx, h.session, ip.ID); err == nil || !strings.Contains(err.Error(), "program Always on") {
		t.Fatalf("expected remove to keep the page used by the program, got %v", err)
	}
	if _, ok := h.pageIDByName("Login"); !ok {
		t.Fatalf("the Login page should stay installed")
	}

	if err := h.db.Model(&database.Program{}).Where("id = ?", programID.String()).
		Update("closed_at", time.Now()).Error; err != nil {
		t.Fatalf("close program: %v", err)
	}
	preview, err = h.s.UninstallPreview(h.ctx, h.session, ip.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(preview.Blocked) != 0 || preview.ProgramCount != 0 {
		t.Fatalf("a closed program neither holds the page nor is listed, got %+v %+v", preview.Blocked, preview.Programs)
	}
	if err := h.s.Remove(h.ctx, h.session, ip.ID); err != nil {
		t.Fatalf("remove after close: %v", err)
	}
	if _, ok := h.pageIDByName("Login"); ok {
		t.Fatalf("the Login page should be removed")
	}
}

// TestUninstallPreviewLanguageRowUses checks that a package page used only by
// a German language row lists only the campaigns and programs that can reach
// German, the same ones the removal closes or holds, in every company
func TestUninstallPreviewLanguageRowUses(t *testing.T) {
	h := newOwnershipFixture(t)
	withPrograms(t, h)
	ip, pageID := installLoginPage(t, h)
	if err := h.db.AutoMigrate(
		&database.CampaignTemplateLanguage{},
		&database.CampaignLanguageRoute{},
		&database.CampaignRecipient{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	now := time.Now()
	tplID, identID, ownPage, emailID, rowID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if err := h.db.Create(&database.Page{ID: &ownPage, CreatedAt: &now, UpdatedAt: &now, Name: "Own", Content: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Create(&database.CampaignTemplate{
		ID: &tplID, CreatedAt: &now, UpdatedAt: &now, Name: "Tpl", LandingPageID: &ownPage,
		URLIdentifierID: &identID, StateIdentifierID: &identID, Language: "en",
	}).Error; err != nil {
		t.Fatalf("insert template: %v", err)
	}
	if err := h.db.Create(&database.CampaignTemplateLanguage{
		ID: &rowID, CreatedAt: &now, UpdatedAt: &now, CampaignTemplateID: &tplID, Language: "de",
		EmailID: &emailID, LandingPageID: pageID, IsUsable: true,
	}).Error; err != nil {
		t.Fatalf("insert language row: %v", err)
	}
	route := func(campaignID uuid.UUID, fallback string) {
		if err := h.db.Model(&database.Campaign{}).Where("id = ?", campaignID.String()).
			Updates(map[string]any{"language_route_by": "country", "language_default": fallback}).Error; err != nil {
			t.Fatal(err)
		}
	}
	insertCampaign(t, h, "NoRouting", &tplID, nil, nil)
	toDanish := insertCampaign(t, h, "ToDanish", &tplID, nil, nil)
	route(toDanish, "da")
	toGerman := insertCampaign(t, h, "ToGerman", &tplID, nil, nil)
	route(toGerman, "de")
	stamped := insertCampaign(t, h, "Stamped", &tplID, nil, nil)
	crID, recipientID, de := uuid.New(), uuid.New(), "de"
	if err := h.db.Create(&database.CampaignRecipient{
		ID: &crID, CreatedAt: &now, UpdatedAt: &now, CampaignID: &stamped, RecipientID: &recipientID,
		CampaignTemplateID: &tplID, Language: &de, SendAt: &now, SentAt: &now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// a campaign and a program of a company are named as well
	companyID := uuid.New()
	inCompany := insertCampaign(t, h, "CompanyGerman", &tplID, nil, nil)
	route(inCompany, "de")
	companyProgram := insertProgram(t, h, "CompanyProgram", false, &tplID, nil)
	for _, update := range []struct {
		model any
		id    uuid.UUID
	}{{&database.Campaign{}, inCompany}, {&database.Program{}, companyProgram}} {
		if err := h.db.Model(update.model).Where("id = ?", update.id.String()).
			Updates(map[string]any{"company_id": companyID.String()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := h.db.Model(&database.Program{}).Where("id = ?", companyProgram.String()).
		Updates(map[string]any{"language_route_by": "country", "language_default": "de"}).Error; err != nil {
		t.Fatal(err)
	}
	insertProgram(t, h, "EnglishProgram", false, &tplID, nil)
	german := insertProgram(t, h, "GermanProgram", false, &tplID, nil)
	if err := h.db.Model(&database.Program{}).Where("id = ?", german.String()).
		Updates(map[string]any{"language_route_by": "country", "language_default": "de"}).Error; err != nil {
		t.Fatal(err)
	}

	preview, err := h.s.UninstallPreview(h.ctx, h.session, ip.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	var names []string
	for _, c := range preview.Campaigns {
		names = append(names, c.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "CompanyGerman,Stamped,ToGerman" || preview.CampaignCount != 3 {
		t.Fatalf("want only the campaigns reaching German, got %v (%d)", names, preview.CampaignCount)
	}
	var programs []string
	for _, p := range preview.Programs {
		programs = append(programs, p.Name)
		if p.Blocks {
			t.Fatalf("want no blocking program, got %+v", p)
		}
		if len(p.Losses) != 1 || !strings.Contains(p.Losses[0], "German") {
			t.Fatalf("want the loss to name German, got %v", p.Losses)
		}
	}
	sort.Strings(programs)
	if strings.Join(programs, ",") != "CompanyProgram,GermanProgram" || preview.ProgramCount != 2 {
		t.Fatalf("want only the programs picking German, got %v (%d)", programs, preview.ProgramCount)
	}

	if err := h.s.Remove(h.ctx, h.session, ip.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	var closed []string
	var rows []database.Campaign
	if err := h.db.Where("program_id IS NULL AND close_at IS NOT NULL").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		closed = append(closed, row.Name)
	}
	sort.Strings(closed)
	if strings.Join(closed, ",") != strings.Join(names, ",") {
		t.Fatalf("remove closed %v but the preview listed %v", closed, names)
	}
}

// newForeignKeyRegFixture is the reconcile fixture over a database with foreign
// keys on, as the server runs it, with the oauth provider and api sender
// services wired.
func newForeignKeyRegFixture(t *testing.T) *regFixture {
	t.Helper()
	h := newRegFixture(t)
	dsn := filepath.Join(t.TempDir(), "fk.db") + "?_foreign_keys=ON"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	// one connection, so the pragmas below apply to every query.
	sqlDB.SetMaxOpenConns(1)
	// migrate with foreign keys off the way the server does, then turn them on.
	if err := testdb.SetForeignKeys(db, false); err != nil {
		t.Fatalf("pragma off: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Page{},
		&database.Email{},
		&database.ResourceTag{},
		&database.Domain{},
		&database.Identifier{},
		&database.OAuthProvider{},
		&database.OAuthState{},
		&database.APISender{},
		&database.APISenderHeader{},
		&database.CampaignTemplate{},
		&database.CampaignTemplateLanguage{},
		&database.Campaign{},
		&database.CampaignLanguageRoute{},
		&database.CampaignTemplatePool{},
		&database.CampaignRecipient{},
		&database.Registry{},
		&database.InstalledPackage{},
		&database.InstalledResource{},
		&database.InstalledPackageMember{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := testdb.SetForeignKeys(db, true); err != nil {
		t.Fatalf("pragma on: %v", err)
	}
	if on, err := testdb.ForeignKeysOn(db); err != nil || !on {
		t.Fatalf("foreign keys not on: %v %v", on, err)
	}

	common := h.s.Common
	ctRepo := &repository.CampaignTemplate{DB: db}
	ctSvc := &CampaignTemplate{
		Common:                     common,
		CampaignTemplateRepository: ctRepo,
		CampaignRepository:         &repository.Campaign{DB: db},
		IdentifierRepository:       &repository.Identifier{DB: db},
	}
	oauthRepo := &repository.OAuthProvider{DB: db}
	oauthSvc := &OAuthProvider{
		Common:                  common,
		OAuthProviderRepository: oauthRepo,
		OAuthStateRepository:    &repository.OAuthState{DB: db},
	}
	senderRepo := &repository.APISender{DB: db}
	pageRepo := &repository.Page{DB: db}
	h.db = db
	h.s.RegistryRepository = &repository.Registry{DB: db}
	h.s.PageRepository = pageRepo
	h.s.Page = &Page{
		Common:                  common,
		PageRepository:          pageRepo,
		CampaignRepository:      ctSvc.CampaignRepository,
		CampaignTemplateService: ctSvc,
		TemplateService:         &Template{Common: common},
	}
	h.s.CampaignTemplate = ctSvc
	h.s.CampaignTemplateRepository = ctRepo
	h.s.IdentifierRepository = ctSvc.IdentifierRepository
	h.s.DomainRepository = &repository.Domain{DB: db}
	h.s.EmailRepository = &repository.Email{DB: db}
	h.s.OAuthProvider = oauthSvc
	h.s.OAuthProviderRepository = oauthRepo
	h.s.APISenderRepository = senderRepo
	h.s.APISender = &APISender{
		Common:                  common,
		TemplateService:         &Template{Common: common},
		CampaignTemplateService: ctSvc,
		APISenderRepository:     senderRepo,
		OAuthProviderService:    oauthSvc,
	}
	return h
}

// oauthSenderPackage ships an oauth provider and an api sender that names it.
func oauthSenderPackage() *registry.VerifiedPackage {
	return typedPackage("ns/graph", "apisender", "1.0.0", `
oauthProviders:
  - name: Graph
    authURL: https://login.example.test/authorize
    tokenURL: https://login.example.test/token
    scopes: mail.send
    clientID: client
    clientSecret: secret
apiSenders:
  - name: Graph Sender
    requestMethod: POST
    requestURL: https://graph.example.test/send
    requestBody: "{}"
    expectedResponseStatusCode: 202
    oauthProvider: Graph
`, nil)
}

// assertOAuthSenderGone checks the provider, the sender and every provenance row
// of the install are gone.
func (h *regFixture) assertOAuthSenderGone(step string, ipID *uuid.UUID) {
	h.t.Helper()
	var providers, senders int64
	h.db.Model(&database.OAuthProvider{}).Count(&providers)
	h.db.Model(&database.APISender{}).Count(&senders)
	if providers != 0 || senders != 0 {
		h.t.Fatalf("%s: left %d oauth providers and %d api senders", step, providers, senders)
	}
	rows, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, ipID)
	if err != nil {
		h.t.Fatalf("%s: list resources: %v", step, err)
	}
	if len(rows) != 0 {
		h.t.Fatalf("%s: %d provenance rows left", step, len(rows))
	}
	if _, err := h.s.RegistryRepository.GetInstalledPackageByID(h.ctx, ipID); err == nil {
		h.t.Fatalf("%s: installed package row left", step)
	}
}

// TestRemoveOAuthProviderWithOwnSender installs a package with an oauth provider
// and an api sender that points at it, with foreign keys on. The provider is
// recorded first, so deleting in that order fails on the sender's key. Uninstall
// and an install rollback must both delete the sender first and finish in one go.
func TestRemoveOAuthProviderWithOwnSender(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	pkg := oauthSenderPackage()

	ip := h.install(&regID, "ns/graph", nil, fetchFrom(pkg))
	rows, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, ip.ID)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	if len(rows) != 2 || rows[0].ResourceType != "oauthprovider" || rows[1].ResourceType != "apisender" {
		t.Fatalf("expected the provider recorded before the sender, got %d rows", len(rows))
	}
	if err := h.s.remove(h.ctx, h.session, ip.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	h.assertOAuthSenderGone("uninstall", ip.ID)

	ip = h.install(&regID, "ns/graph", nil, fetchFrom(pkg))
	if !h.s.rollbackInstall(h.ctx, h.session, ip.ID, false) {
		t.Fatal("rollback reported leftovers")
	}
	h.assertOAuthSenderGone("rollback", ip.ID)
}
