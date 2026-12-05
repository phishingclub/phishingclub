package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
)

// TestScimCreateUserConcurrent provisions the same person from many
// connections at once, the way an IdP retry storm does: one create wins, the
// others get the 409 conflict, and only one recipient exists. Both engines;
// on postgres the inserts wait for each other on the email index.
func TestScimCreateUserConcurrent(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "scim.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Company{},
		&database.Recipient{},
		&database.RecipientGroup{},
		&database.RecipientGroupRecipient{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	now := time.Now().UTC()
	companyID := uuid.New()
	if err := db.Create(&database.Company{ID: companyID, CreatedAt: &now, UpdatedAt: &now, Name: "co", AssetsKey: companyID.String()}).Error; err != nil {
		t.Fatalf("company: %v", err)
	}
	svc := &Scim{
		Common:                   Common{Logger: zap.NewNop().Sugar()},
		CompanyRepository:        &repository.Company{DB: db},
		RecipientRepository:      &repository.Recipient{DB: db},
		RecipientGroupRepository: &repository.RecipientGroup{DB: db},
	}
	const callers = 6
	var wg sync.WaitGroup
	results := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = svc.CreateUser(context.Background(), &companyID, nil, &ScimUser{
				UserName: "same.person@example.test",
				Emails:   []ScimEmail{{Value: "same.person@example.test", Primary: true}},
			}, "https://scim.test")
		}(i)
	}
	wg.Wait()
	created := 0
	for i, err := range results {
		if err == nil {
			created++
			continue
		}
		var conflict errs.ConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("call %d: %v, want a conflict", i, err)
		}
	}
	if created != 1 {
		t.Fatalf("created %d, want 1", created)
	}
	var n int64
	if err := db.Model(&database.Recipient{}).Where("company_id = ?", companyID).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("recipients %d, want 1", n)
	}
}

// TestScimTokenPrefixSkipsHash checks a token that starts with other
// characters than the stored prefix is refused without the hash compare, and
// that a token is still checked by the hash when it has the stored prefix or
// when no whole prefix is stored. The stored hash is broken on purpose, so a
// hash compare shows as an error.
func TestScimTokenPrefixSkipsHash(t *testing.T) {
	f := newLoginAuditFixture(t)
	verify := f.scim.CompanyScimConfigService.VerifyToken
	setRow := func(column string, value string) {
		t.Helper()
		if err := f.db.Model(&database.CompanyScimConfig{}).Where("company_id = ?", f.company).Update(column, value).Error; err != nil {
			t.Fatalf("update %s: %v", column, err)
		}
	}
	// the right token passes with the real hash
	if ok, _, err := verify(f.ctx, &f.company, loginTestScimToken); err != nil || !ok {
		t.Fatalf("the right token was refused: ok=%v err=%v", ok, err)
	}
	// a wrong token with the right prefix is refused by the hash
	if ok, _, err := verify(f.ctx, &f.company, loginTestScimToken+"x"); err != nil || ok {
		t.Fatalf("a wrong token with the right prefix: ok=%v err=%v", ok, err)
	}

	setRow("token_hash", "not a hash")
	for name, token := range map[string]string{
		"other prefix":          "zzzzzzzz" + loginTestScimToken[8:],
		"shorter than a prefix": "abc",
	} {
		if ok, _, err := verify(f.ctx, &f.company, token); err != nil || ok {
			t.Fatalf("%s: the hash was compared or the token passed: ok=%v err=%v", name, ok, err)
		}
	}
	// the stored prefix sends the token on to the hash
	if ok, _, err := verify(f.ctx, &f.company, loginTestScimToken); err == nil || ok {
		t.Fatalf("a token with the stored prefix skipped the hash: ok=%v err=%v", ok, err)
	}
	// with no whole stored prefix every token goes to the hash
	for _, prefix := range []string{"", "abc"} {
		setRow("token_prefix", prefix)
		if ok, _, err := verify(f.ctx, &f.company, "zzzzzzzz-other"); err == nil || ok {
			t.Fatalf("stored prefix %q: the token skipped the hash: ok=%v err=%v", prefix, ok, err)
		}
	}
}

func TestScimAuthFailedAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	ip := "203.0.113.12"

	if _, ok, err := f.scim.VerifyAndLoadConfig(f.ctx, &f.company, "wrong-token", ip); err != nil || ok {
		t.Fatalf("expected a refused token, got ok=%v err=%v", ok, err)
	}
	unknown := uuid.New()
	if _, ok, _ := f.scim.VerifyAndLoadConfig(f.ctx, &unknown, "wrong-token", ip); ok {
		t.Fatal("unknown company must not authenticate")
	}
	if _, ok, err := f.scim.VerifyAndLoadConfig(f.ctx, &f.company, loginTestScimToken, ip); err != nil || !ok {
		t.Fatalf("expected the right token to pass: %v", err)
	}

	ev := f.events("Scim.AuthFailed")
	if len(ev) != 1 {
		t.Fatalf("expected one event for the configured company only, got %d: %v", len(ev), ev)
	}
	d := details(ev[0])
	if ev[0]["authorized"] != false || ev[0]["ip"] != ip || d["companyId"] != f.company.String() || d["reason"] != "wrongToken" {
		t.Fatalf("scim auth event: %v", ev[0])
	}
	if strings.Contains(f.buf.String(), "wrong-token") || strings.Contains(f.buf.String(), loginTestScimToken) {
		t.Fatal("a bearer token reached the audit log")
	}
}

func TestScimAuthDisabledAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	if err := f.db.Model(&database.CompanyScimConfig{}).Where("company_id = ?", f.company.String()).
		Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.scim.VerifyAndLoadConfig(f.ctx, &f.company, loginTestScimToken, "203.0.113.23"); err != nil || ok {
		t.Fatalf("expected a disabled config to refuse, ok=%v err=%v", ok, err)
	}
	ev := f.events("Scim.AuthFailed")
	if len(ev) != 1 || details(ev[0])["reason"] != "disabled" {
		t.Fatalf("disabled scim event: %v", ev)
	}
}

// refused SCIM tokens write at most one event per company per interval
func TestScimAuthFailedThrottle(t *testing.T) {
	f := newLoginAuditFixture(t)
	for i := 0; i < 3; i++ {
		_, _, _ = f.scim.VerifyAndLoadConfig(f.ctx, &f.company, "wrong-token", "203.0.113.42")
	}
	if ev := f.events("Scim.AuthFailed"); len(ev) != 1 {
		t.Fatalf("expected one event for three refusals, got %d", len(ev))
	}
	// move the last event back past the interval
	scimAuthFailedThrottle.mu.Lock()
	scimAuthFailedThrottle.byKey[f.company.String()].last = time.Now().Add(-2 * scimAuthFailedThrottle.interval)
	scimAuthFailedThrottle.mu.Unlock()
	_, _, _ = f.scim.VerifyAndLoadConfig(f.ctx, &f.company, "wrong-token", "203.0.113.42")
	ev := f.events("Scim.AuthFailed")
	if len(ev) != 2 || details(ev[1])["suppressed"] != float64(2) {
		t.Fatalf("second event should count the two suppressed refusals: %v", ev)
	}
}

// TestScimDeleteGroupRemovesItFromPrograms checks that a SCIM group delete is
// never refused because a program uses the group: the group leaves the
// campaigns and programs, other groups of the program stay
func TestScimDeleteGroupRemovesItFromPrograms(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "scim.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&database.RecipientGroup{},
		&database.RecipientGroupRecipient{},
		&database.Campaign{},
		&database.CampaignLanguageRoute{},
		&database.CampaignRecipientGroup{},
		&database.Program{},
		&database.ProgramLanguageRoute{},
		&database.ProgramRecipientGroup{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	companyID := uuid.New()
	groupID, otherGroupID := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{groupID, otherGroupID} {
		gid := id
		if err := db.Create(&database.RecipientGroup{ID: &gid, CreatedAt: &now, UpdatedAt: &now, Name: "group " + gid.String(), CompanyID: &companyID}).Error; err != nil {
			t.Fatalf("create group: %v", err)
		}
	}
	programID, campaignID := uuid.New(), uuid.New()
	if err := db.Create(&database.Program{ID: &programID, CreatedAt: &now, UpdatedAt: &now, Name: "program", CompanyID: &companyID}).Error; err != nil {
		t.Fatalf("create program: %v", err)
	}
	if err := db.Create(&database.Campaign{ID: &campaignID, CreatedAt: &now, UpdatedAt: &now, Name: "campaign", CompanyID: &companyID}).Error; err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	for _, row := range []any{
		&database.ProgramRecipientGroup{ProgramID: &programID, RecipientGroupID: &groupID},
		&database.ProgramRecipientGroup{ProgramID: &programID, RecipientGroupID: &otherGroupID},
		&database.CampaignRecipientGroup{CampaignID: &campaignID, RecipientGroupID: &groupID},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create link: %v", err)
		}
	}

	svc := &Scim{
		Common:                   Common{Logger: zap.NewNop().Sugar()},
		RecipientGroupRepository: &repository.RecipientGroup{DB: db},
		CampaignRepository:       &repository.Campaign{DB: db},
		ProgramRepository:        &repository.Program{DB: db},
	}
	if err := svc.DeleteGroup(ctx, &companyID, nil, &groupID); err != nil {
		t.Fatalf("delete group: %v", err)
	}
	var programLinks []database.ProgramRecipientGroup
	if err := db.Find(&programLinks).Error; err != nil {
		t.Fatalf("read program groups: %v", err)
	}
	if len(programLinks) != 1 || *programLinks[0].RecipientGroupID != otherGroupID {
		t.Fatalf("program groups after delete = %+v, want only the other group", programLinks)
	}
	var campaignLinks int64
	db.Model(&database.CampaignRecipientGroup{}).Count(&campaignLinks)
	if campaignLinks != 0 {
		t.Fatalf("campaign groups after delete = %d, want 0", campaignLinks)
	}
	var groups int64
	db.Model(&database.RecipientGroup{}).Where("id = ?", groupID).Count(&groups)
	if groups != 0 {
		t.Fatal("group was not deleted")
	}
}

// TestScimRecipientLanguage checks SCIM maps preferredLanguage, falls back to
// locale when preferredLanguage is absent or not known, leaves unknown values empty
// without failing, clears the field on a full replace without it, and that
// PATCH paths and value maps follow the same rules
func TestScimRecipientLanguage(t *testing.T) {
	for name, tc := range map[string]struct {
		user ScimUser
		want string
	}{
		"preferred tag":         {ScimUser{PreferredLanguage: "da-DK"}, "da"},
		"preferred over locale": {ScimUser{PreferredLanguage: "de", Locale: "fr-FR"}, "de"},
		"locale when absent":    {ScimUser{Locale: "sv_SE"}, "sv"},
		"accept language form":  {ScimUser{PreferredLanguage: "fr-CH;q=0.9, en;q=0.8"}, "fr"},
		"unknown preferred":     {ScimUser{PreferredLanguage: "tlh", Locale: "de-DE"}, "de"},
		"both unknown":          {ScimUser{PreferredLanguage: "tlh", Locale: "xx-YY"}, ""},
		"unknown locale":        {ScimUser{Locale: "xx-YY"}, ""},
		"neither":               {ScimUser{}, ""},
	} {
		if got := scimLanguageFrom(&tc.user); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}

	f := newPoolFixture(t)
	companyID := uuid.New()
	svc := &Scim{Common: f.svc.Common, RecipientRepository: &repository.Recipient{DB: f.db}}
	created, err := svc.CreateUser(f.ctx, &companyID, nil, &ScimUser{
		UserName: "anna@scim.test", Active: true, PreferredLanguage: "nb-NO",
		Emails: []ScimEmail{{Value: "anna@scim.test", Primary: true}},
	}, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.PreferredLanguage != "no" {
		t.Fatalf("create returned %q, want no", created.PreferredLanguage)
	}
	id := uuid.MustParse(created.ID)
	if got := f.storedLanguage(id); got != "no" {
		t.Fatalf("create stored %s, want no", got)
	}
	// an unknown value never fails the sync
	if _, err := svc.CreateUser(f.ctx, &companyID, nil, &ScimUser{
		UserName: "bob@scim.test", Active: true, PreferredLanguage: "Klingon",
		Emails: []ScimEmail{{Value: "bob@scim.test", Primary: true}},
	}, ""); err != nil {
		t.Fatalf("create with an unknown language failed the sync: %v", err)
	}

	patch := func(ops ...ScimPatchOpItem) {
		t.Helper()
		if _, err := svc.PatchUser(f.ctx, &companyID, nil, &id, &ScimPatchOp{Operations: ops}, ""); err != nil {
			t.Fatalf("patch: %v", err)
		}
	}
	patch(ScimPatchOpItem{Op: "replace", Path: "preferredLanguage", Value: "de-AT"})
	if got := f.storedLanguage(id); got != "de" {
		t.Fatalf("patch path stored %s, want de", got)
	}
	patch(ScimPatchOpItem{Op: "replace", Path: "locale", Value: "fr-FR"},
		ScimPatchOpItem{Op: "replace", Path: "preferredLanguage", Value: "it"})
	if got := f.storedLanguage(id); got != "it" {
		t.Fatalf("locale beside preferredLanguage stored %s, want it", got)
	}
	patch(ScimPatchOpItem{Op: "replace", Path: "locale", Value: "fr-FR"})
	if got := f.storedLanguage(id); got != "fr" {
		t.Fatalf("locale alone stored %s, want fr", got)
	}
	patch(ScimPatchOpItem{Op: "replace", Value: map[string]any{"preferredLanguage": "es-MX", "locale": "pt-BR"}})
	if got := f.storedLanguage(id); got != "es" {
		t.Fatalf("value map stored %s, want es", got)
	}
	// an unknown preferredLanguage falls back to a known locale of the request
	patch(ScimPatchOpItem{Op: "replace", Path: "preferredLanguage", Value: "tlh"},
		ScimPatchOpItem{Op: "replace", Path: "locale", Value: "sv-SE"})
	if got := f.storedLanguage(id); got != "sv" {
		t.Fatalf("unknown preferredLanguage beside locale stored %s, want sv", got)
	}
	patch(ScimPatchOpItem{Op: "replace", Value: map[string]any{"preferredLanguage": "tlh", "locale": "nl-NL"}})
	if got := f.storedLanguage(id); got != "nl" {
		t.Fatalf("value map with unknown preferredLanguage stored %s, want nl", got)
	}
	// a remove operation is ignored like for other attributes, so the locale
	// of the same request is used
	patch(ScimPatchOpItem{Op: "remove", Path: "preferredLanguage"},
		ScimPatchOpItem{Op: "replace", Path: "locale", Value: "da-DK"})
	if got := f.storedLanguage(id); got != "da" {
		t.Fatalf("remove preferredLanguage beside locale stored %s, want da", got)
	}
	patch(ScimPatchOpItem{Op: "remove", Path: "preferredLanguage"})
	if got := f.storedLanguage(id); got != "da" {
		t.Fatalf("remove preferredLanguage stored %s, want da kept", got)
	}
	patch(ScimPatchOpItem{Op: "replace", Path: "preferredLanguage", Value: "zz"})
	if got := f.storedLanguage(id); got != "<nil>" {
		t.Fatalf("unknown patch value stored %s, want null", got)
	}

	// PUT is a full replace: a value is set, and leaving it out clears it
	replace := func(u ScimUser) {
		t.Helper()
		u.UserName, u.Active = "anna@scim.test", true
		u.Emails = []ScimEmail{{Value: "anna@scim.test", Primary: true}}
		if _, err := svc.ReplaceUser(f.ctx, &companyID, nil, &id, &u, ""); err != nil {
			t.Fatalf("replace: %v", err)
		}
	}
	replace(ScimUser{Locale: "pl-PL"})
	if got := f.storedLanguage(id); got != "pl" {
		t.Fatalf("replace with locale stored %s, want pl", got)
	}
	replace(ScimUser{PreferredLanguage: "Klingon", Locale: "fi-FI"})
	if got := f.storedLanguage(id); got != "fi" {
		t.Fatalf("replace with unknown preferredLanguage stored %s, want fi", got)
	}
	replace(ScimUser{})
	if got := f.storedLanguage(id); got != "<nil>" {
		t.Fatalf("replace without a language stored %s, want null", got)
	}
}
