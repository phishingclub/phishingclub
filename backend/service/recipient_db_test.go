package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// emailScopeFixture is a database with two companies and the recipient
// schema, including the unique index of the recipients without a company
type emailScopeFixture struct {
	t        *testing.T
	ctx      context.Context
	db       *gorm.DB
	session  *model.Session
	a, b     uuid.UUID
	recipSvc *Recipient
	scimSvc  *Scim
}

func newEmailScopeFixture(t *testing.T) *emailScopeFixture {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "email.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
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
	if err := (database.Recipient{}).Migrate(db); err != nil {
		t.Fatalf("recipient migrate: %v", err)
	}
	now := time.Now().UTC()
	f := &emailScopeFixture{
		t:       t,
		ctx:     context.Background(),
		db:      db,
		session: authorizedSession(t),
		a:       uuid.New(),
		b:       uuid.New(),
	}
	for i, id := range []uuid.UUID{f.a, f.b} {
		if err := db.Create(&database.Company{
			ID: id, CreatedAt: &now, UpdatedAt: &now,
			Name: []string{"company a", "company b"}[i], AssetsKey: id.String(),
		}).Error; err != nil {
			t.Fatalf("company: %v", err)
		}
	}
	common := Common{Logger: zap.NewNop().Sugar()}
	recipients := &repository.Recipient{DB: db}
	companies := &repository.Company{DB: db}
	f.recipSvc = &Recipient{
		Common:              common,
		RecipientRepository: recipients,
		CompanyRepository:   companies,
	}
	f.scimSvc = &Scim{
		Common:                   common,
		CompanyRepository:        companies,
		RecipientRepository:      recipients,
		RecipientGroupRepository: &repository.RecipientGroup{DB: db},
	}
	return f
}

// newRecipient is a recipient with the email, in the company or without one
// when companyID is nil
func newRecipient(email string, companyID *uuid.UUID) *model.Recipient {
	r := &model.Recipient{Email: nullable.NewNullableWithValue(*vo.NewEmailMust(email))}
	if companyID != nil {
		r.CompanyID = nullable.NewNullableWithValue(*companyID)
	}
	return r
}

// create adds a recipient through the service
func (f *emailScopeFixture) create(email string, companyID *uuid.UUID) (*uuid.UUID, error) {
	return f.recipSvc.Create(f.ctx, f.session, newRecipient(email, companyID))
}

// row reads a recipient row
func (f *emailScopeFixture) row(id uuid.UUID) database.Recipient {
	f.t.Helper()
	var row database.Recipient
	if err := f.db.Where("id = ?", id).First(&row).Error; err != nil {
		f.t.Fatalf("read recipient: %v", err)
	}
	return row
}

// count returns how many recipients hold the exact email
func (f *emailScopeFixture) count(email string) int64 {
	f.t.Helper()
	var n int64
	if err := f.db.Model(&database.Recipient{}).Where("email = ?", email).Count(&n).Error; err != nil {
		f.t.Fatalf("count: %v", err)
	}
	return n
}

// isNotUnique reports whether err is the email taken error of the service
func isNotUnique(err error) bool {
	return isValidationError(err) && strings.Contains(err.Error(), "not unique")
}

// TestRecipientEmailUniquePerCompany checks the admin create: the same email
// is allowed in two companies, refused twice in one company in any letter
// case, and a recipient without a company shares its email with no one
func TestRecipientEmailUniquePerCompany(t *testing.T) {
	f := newEmailScopeFixture(t)
	if _, err := f.create("kate@corp.test", &f.a); err != nil {
		t.Fatalf("create in a: %v", err)
	}
	if _, err := f.create("kate@corp.test", &f.b); err != nil {
		t.Fatalf("the same email in another company: %v", err)
	}
	if f.count("kate@corp.test") != 2 {
		t.Fatal("want two recipients, one per company")
	}
	if _, err := f.create("kate@corp.test", &f.a); !isNotUnique(err) {
		t.Fatalf("duplicate in a: want not unique, got %v", err)
	}
	if _, err := f.create("KATE@Corp.test", &f.a); !isNotUnique(err) {
		t.Fatalf("case variant in a: want not unique, got %v", err)
	}
	// a company email may not be taken by a recipient without a company
	if _, err := f.create("Kate@corp.test", nil); !isNotUnique(err) {
		t.Fatalf("shared with a company email: want not unique, got %v", err)
	}
	// the email of a recipient without a company may not be used by a company
	if _, err := f.create("shared@corp.test", nil); err != nil {
		t.Fatalf("create shared: %v", err)
	}
	if _, err := f.create("SHARED@corp.test", &f.a); !isNotUnique(err) {
		t.Fatalf("company with a shared email: want not unique, got %v", err)
	}
	if _, err := f.create("shared@corp.test", nil); !isNotUnique(err) {
		t.Fatalf("second shared: want not unique, got %v", err)
	}
}

// TestRecipientEmailDatabaseIndexes checks what the database itself refuses:
// two exact equal emails in one company, and two recipients without a company
// with the same email. A case variant passes the database, the service check
// refuses it.
func TestRecipientEmailDatabaseIndexes(t *testing.T) {
	f := newEmailScopeFixture(t)
	now := time.Now().UTC()
	insert := func(email string, companyID *uuid.UUID) error {
		id := uuid.New()
		e := email
		return f.db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &e, CompanyID: companyID}).Error
	}
	if err := insert("x@corp.test", nil); err != nil {
		t.Fatal(err)
	}
	if err := insert("x@corp.test", nil); !repository.IsUniqueViolation(err, repository.AnyUniqueKey) {
		t.Fatalf("two shared recipients with one email: want a unique violation, got %v", err)
	}
	if err := insert("y@corp.test", &f.a); err != nil {
		t.Fatal(err)
	}
	if err := insert("y@corp.test", &f.a); !repository.IsUniqueViolation(err, repository.AnyUniqueKey) {
		t.Fatalf("one email twice in a company: want a unique violation, got %v", err)
	}
	if err := insert("y@corp.test", &f.b); err != nil {
		t.Fatalf("the email in another company: %v", err)
	}
	if err := insert("Y@corp.test", &f.a); err != nil {
		t.Fatalf("the database index is exact, a case variant passes it: %v", err)
	}
	// the scim conflict check reads the error of the new indexes
	if !isScimUniqueConflict(insert("y@corp.test", &f.b)) || !isScimUniqueConflict(insert("x@corp.test", nil)) {
		t.Fatal("isScimUniqueConflict does not see the per company or shared index")
	}
}

// TestRecipientImportStaysInCompany checks the CSV import: a row matches a
// recipient of the target company or one without a company, never one of
// another company, which is left as it was
func TestRecipientImportStaysInCompany(t *testing.T) {
	f := newEmailScopeFixture(t)
	aID, err := f.create("kate@corp.test", &f.a)
	if err != nil {
		t.Fatal(err)
	}
	sharedID, err := f.create("shared@corp.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	named := func(email, first string) *model.Recipient {
		r := newRecipient(email, nil)
		r.FirstName = nullable.NewNullableWithValue(*vo.NewOptionalString127Must(first))
		return r
	}
	result, err := f.recipSvc.Import(f.ctx, f.session, []*model.Recipient{
		named("Kate@corp.test", "Bea"),
		named("shared@corp.test", "Shared"),
	}, false, &f.b, nil)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if result.Summary.Created != 1 || result.Summary.Updated != 1 || result.Summary.Failed != 0 {
		t.Fatalf("summary %+v, want one created and one updated", result.Summary)
	}
	if a := f.row(*aID); a.FirstName != "" || a.CompanyID == nil || *a.CompanyID != f.a {
		t.Fatalf("the recipient of company a was changed: %+v", a)
	}
	var b database.Recipient
	if err := f.db.Where("company_id = ? AND email = ?", f.b, "kate@corp.test").First(&b).Error; err != nil {
		t.Fatalf("no recipient made in company b: %v", err)
	}
	if b.FirstName != "Bea" {
		t.Fatalf("company b recipient first name %q, want Bea", b.FirstName)
	}
	if s := f.row(*sharedID); s.FirstName != "Shared" || s.CompanyID != nil {
		t.Fatalf("the shared recipient was not updated in place: %+v", s)
	}

	// an import without a company does not touch a company recipient, the
	// row fails as the email is taken
	result, err = f.recipSvc.Import(f.ctx, f.session, []*model.Recipient{named("kate@corp.test", "Nope")}, false, nil, nil)
	if err != nil {
		t.Fatalf("shared import: %v", err)
	}
	if result.Summary.Failed != 1 || result.Summary.Success != 0 {
		t.Fatalf("summary %+v, want the row to fail", result.Summary)
	}
	if a := f.row(*aID); a.FirstName != "" {
		t.Fatalf("the shared import changed company a: %+v", a)
	}
}

// TestScimEmailPerCompany checks SCIM: a create in company b works when the
// email is in company a, a duplicate in the same company and the email of a
// recipient without a company are conflicts, and an email change is checked
// the same way
func TestScimEmailPerCompany(t *testing.T) {
	f := newEmailScopeFixture(t)
	scimUser := func(email string) *ScimUser {
		return &ScimUser{UserName: email, Active: true, Emails: []ScimEmail{{Value: email, Primary: true}}}
	}
	isConflict := func(err error) bool {
		var conflict errs.ConflictError
		return errors.As(err, &conflict)
	}
	aID, err := f.create("kate@corp.test", &f.a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.create("shared@corp.test", nil); err != nil {
		t.Fatal(err)
	}
	created, err := f.scimSvc.CreateUser(f.ctx, &f.b, nil, scimUser("Kate@corp.test"), "https://scim.test")
	if err != nil {
		t.Fatalf("scim create in b with the email in a: %v", err)
	}
	if f.count("kate@corp.test") != 2 {
		t.Fatal("want one recipient per company")
	}
	if _, err := f.scimSvc.CreateUser(f.ctx, &f.b, nil, scimUser("KATE@corp.test"), "https://scim.test"); !isConflict(err) {
		t.Fatalf("scim duplicate in b: want a conflict, got %v", err)
	}
	if _, err := f.scimSvc.CreateUser(f.ctx, &f.b, nil, scimUser("shared@corp.test"), "https://scim.test"); !isConflict(err) {
		t.Fatalf("scim create with a shared email: want a conflict, got %v", err)
	}
	if a := f.row(*aID); a.CompanyID == nil || *a.CompanyID != f.a {
		t.Fatalf("company a recipient changed: %+v", a)
	}

	// email changes of the company b recipient
	bID, err := uuid.Parse(created.ID)
	if err != nil {
		t.Fatalf("scim id %q: %v", created.ID, err)
	}
	other, err := f.scimSvc.CreateUser(f.ctx, &f.b, nil, scimUser("other@corp.test"), "https://scim.test")
	if err != nil {
		t.Fatal(err)
	}
	otherID := uuid.MustParse(other.ID)
	patch := func(id uuid.UUID, email string) error {
		_, err := f.scimSvc.PatchUser(f.ctx, &f.b, nil, &id, &ScimPatchOp{Operations: []ScimPatchOpItem{
			{Op: "replace", Path: `emails[type eq "work"].value`, Value: email},
		}}, "https://scim.test")
		return err
	}
	if err := patch(otherID, "Kate@corp.test"); !isConflict(err) {
		t.Fatalf("patch to an email of the same company: want a conflict, got %v", err)
	}
	if err := patch(otherID, "shared@corp.test"); !isConflict(err) {
		t.Fatalf("patch to a shared email: want a conflict, got %v", err)
	}
	if _, err := f.scimSvc.ReplaceUser(f.ctx, &f.b, nil, &otherID, scimUser("SHARED@corp.test"), "https://scim.test"); !isConflict(err) {
		t.Fatalf("replace to a shared email: want a conflict, got %v", err)
	}
	// the email of a recipient of another company is free
	if err := f.db.Where("id = ?", bID).Delete(&database.Recipient{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := patch(otherID, "kate@corp.test"); err != nil {
		t.Fatalf("patch to the email of company a: %v", err)
	}
	// a change of case only is the own address of the recipient
	if _, err := f.scimSvc.ReplaceUser(f.ctx, &f.b, nil, &otherID, scimUser("KATE@corp.test"), "https://scim.test"); err != nil {
		t.Fatalf("replace with a case change: %v", err)
	}
	if got := f.row(otherID); got.Email == nil || *got.Email != "kate@corp.test" {
		t.Fatalf("email %v, want kate@corp.test", got.Email)
	}
}

// TestRecipientEmailNonASCIICase checks the email check lowers the new email
// the way Insert stores it: a letter outside ASCII in another case is the
// same address, for a company against a shared recipient and the other way
func TestRecipientEmailNonASCIICase(t *testing.T) {
	f := newEmailScopeFixture(t)
	if _, err := f.create("ärger@corp.test", nil); err != nil {
		t.Fatalf("create shared: %v", err)
	}
	if _, err := f.create("Ärger@corp.test", &f.a); !isNotUnique(err) {
		t.Fatalf("company with the shared email in another case: want not unique, got %v", err)
	}
	if _, err := f.create("ÖLUND@corp.test", &f.a); err != nil {
		t.Fatalf("create in a: %v", err)
	}
	if f.count("ölund@corp.test") != 1 {
		t.Fatal("want the company email stored lowered")
	}
	if _, err := f.create("Ölund@corp.test", nil); !isNotUnique(err) {
		t.Fatalf("shared with a company email in another case: want not unique, got %v", err)
	}
	if _, err := f.create("Ölund@corp.test", &f.a); !isNotUnique(err) {
		t.Fatalf("case variant in the company: want not unique, got %v", err)
	}
	if _, err := f.create("Ölund@corp.test", &f.b); err != nil {
		t.Fatalf("the email in another company: %v", err)
	}
	created, err := f.scimSvc.CreateUser(f.ctx, &f.b, nil, &ScimUser{
		UserName: "ÄRGER@corp.test", Active: true,
		Emails: []ScimEmail{{Value: "ÄRGER@corp.test", Primary: true}},
	}, "https://scim.test")
	var conflict errs.ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("scim create with the shared email in another case: want a conflict, got %v %v", created, err)
	}
}

// TestRecipientEmailConcurrentCreates runs creates of one address at the same
// time, shared and in one company through the admin create and SCIM, and
// case variants in one company. Exactly one recipient results each time.
func TestRecipientEmailConcurrentCreates(t *testing.T) {
	f := newEmailScopeFixture(t)
	run := func(creates []func() error) {
		t.Helper()
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]error, len(creates))
		for i, create := range creates {
			wg.Add(1)
			go func(i int, create func() error) {
				defer wg.Done()
				<-start
				results[i] = create()
			}(i, create)
		}
		close(start)
		wg.Wait()
		ok := 0
		for _, err := range results {
			if err == nil {
				ok++
			}
		}
		if ok != 1 {
			t.Fatalf("%d creates passed, want 1: %v", ok, results)
		}
	}
	admin := func(email string, companyID *uuid.UUID) func() error {
		return func() error {
			_, err := f.create(email, companyID)
			return err
		}
	}
	scim := func(email string, companyID uuid.UUID) func() error {
		return func() error {
			_, err := f.scimSvc.CreateUser(f.ctx, &companyID, nil, &ScimUser{
				UserName: email, Active: true, Emails: []ScimEmail{{Value: email, Primary: true}},
			}, "https://scim.test")
			return err
		}
	}
	rows := func(lower string) int64 {
		t.Helper()
		var n int64
		if err := f.db.Model(&database.Recipient{}).
			Where(clause.Expr{SQL: "LOWER(?) = ?", Vars: []any{clause.Column{Name: "email"}, lower}}).
			Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}

	for round := 0; round < 5; round++ {
		email := fmt.Sprintf("race%d@corp.test", round)
		upper := strings.ToUpper(email[:1]) + email[1:]
		run([]func() error{
			admin(email, nil), admin(upper, &f.a), scim(upper, f.a),
			admin(upper, nil), admin(email, &f.a), scim(email, f.a),
		})
		if n := rows(email); n != 1 {
			t.Fatalf("shared against company: %d recipients of %s, want 1", n, email)
		}

		email = fmt.Sprintf("dup%d@corp.test", round)
		run([]func() error{
			admin(email, &f.a), admin(strings.ToUpper(email), &f.a), admin("Dup"+email[3:], &f.a),
			scim(strings.ToUpper(email), f.a), scim(email, f.a),
		})
		if n := rows(email); n != 1 {
			t.Fatalf("case variants in a company: %d recipients of %s, want 1", n, email)
		}
	}
}

// TestRecipientEmailLookupPrefersCompany checks the import lookup returns the
// recipient of the company before a shared one with the same address, and of
// several the oldest, every time
func TestRecipientEmailLookupPrefersCompany(t *testing.T) {
	f := newEmailScopeFixture(t)
	insert := func(email string, companyID *uuid.UUID, minute int) uuid.UUID {
		t.Helper()
		id := uuid.New()
		at := time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC)
		e := email
		if err := f.db.Create(&database.Recipient{ID: &id, CreatedAt: &at, UpdatedAt: &at, Email: &e, CompanyID: companyID}).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	// rows an old database may hold: a shared row first, then two case
	// variants in company a
	shared := insert("kate@corp.test", nil, 0)
	insert("KATE@corp.test", &f.a, 2)
	oldest := insert("Kate@corp.test", &f.a, 1)
	recipients := &repository.Recipient{DB: f.db}
	for i := 0; i < 5; i++ {
		got, err := recipients.GetByEmailLowerInCompanyContext(f.ctx, vo.NewEmailMust("kate@CORP.test"), &f.a, "id", "company_id")
		if err != nil {
			t.Fatal(err)
		}
		if id := got.ID.MustGet(); id != oldest {
			t.Fatalf("company a lookup %s, want the oldest company row %s", id, oldest)
		}
		got, err = recipients.GetByEmailLowerInCompanyContext(f.ctx, vo.NewEmailMust("kate@corp.test"), &f.b, "id")
		if err != nil {
			t.Fatal(err)
		}
		if id := got.ID.MustGet(); id != shared {
			t.Fatalf("company b lookup %s, want the shared row %s", id, shared)
		}
		got, err = recipients.GetByEmailLowerInCompanyContext(f.ctx, vo.NewEmailMust("KATE@corp.test"), nil, "id")
		if err != nil {
			t.Fatal(err)
		}
		if id := got.ID.MustGet(); id != shared {
			t.Fatalf("shared lookup %s, want the shared row %s", id, shared)
		}
	}
}

// TestRecipientGroupImportWithoutCompany checks an import without a company
// into a group of a company works as an import into that company: a row with
// the email of a company recipient updates it, a new row creates a recipient
// of the company, and both join the group
func TestRecipientGroupImportWithoutCompany(t *testing.T) {
	f := newEmailScopeFixture(t)
	kate, err := f.create("kate@corp.test", &f.a)
	if err != nil {
		t.Fatal(err)
	}
	groupID := uuid.New()
	now := time.Now().UTC()
	if err := f.db.Create(&database.RecipientGroup{ID: &groupID, CreatedAt: &now, UpdatedAt: &now, Name: "a group", CompanyID: &f.a}).Error; err != nil {
		t.Fatal(err)
	}
	recipients := &repository.Recipient{DB: f.db}
	groups := &RecipientGroup{
		Common:                   f.recipSvc.Common,
		RecipientGroupRepository: &repository.RecipientGroup{DB: f.db},
		RecipientRepository:      recipients,
		RecipientService:         f.recipSvc,
		CompanyRepository:        &repository.Company{DB: f.db},
	}
	named := func(email, first string) *model.Recipient {
		r := newRecipient(email, nil)
		r.FirstName = nullable.NewNullableWithValue(*vo.NewOptionalString127Must(first))
		return r
	}
	result, err := groups.Import(f.ctx, f.session, []*model.Recipient{
		named("Kate@corp.test", "Kate"),
		named("new@corp.test", "New"),
	}, false, &groupID, nil, nil)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if result.Summary.Updated != 1 || result.Summary.Created != 1 || result.Summary.Failed != 0 {
		t.Fatalf("summary %+v, want one updated and one created", result.Summary)
	}
	if row := f.row(*kate); row.FirstName != "Kate" {
		t.Fatalf("company recipient not updated: %+v", row)
	}
	var created database.Recipient
	if err := f.db.Where("email = ?", "new@corp.test").First(&created).Error; err != nil {
		t.Fatal(err)
	}
	if created.CompanyID == nil || *created.CompanyID != f.a {
		t.Fatalf("new recipient company %v, want company a", created.CompanyID)
	}
	var members int64
	if err := f.db.Model(&database.RecipientGroupRecipient{}).Where("recipient_group_id = ?", groupID).Count(&members).Error; err != nil || members != 2 {
		t.Fatalf("group members %d %v, want 2", members, err)
	}
}
