package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// a forwarding header that is not an IP is ignored
func TestScimClientIPOnlyIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g, _ := gin.CreateTestContext(httptest.NewRecorder())
	g.Request = httptest.NewRequest("GET", "/", nil)
	g.Request.RemoteAddr = "198.51.100.7:4444"
	g.Request.Header.Set("X-Forwarded-For", strings.Repeat("x", 500))
	if got := scimClientIP(g, utils.IPTrust{}); got != "198.51.100.7" {
		t.Fatalf("expected the connection address, got %q", got)
	}
	trusted := utils.IPTrust{Proxies: []string{"198.51.100.7"}}
	if got := scimClientIP(g, trusted); got != "198.51.100.7" {
		t.Fatalf("expected the connection address, got %q", got)
	}
	g.Request.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := scimClientIP(g, trusted); got != "203.0.113.9" {
		t.Fatalf("expected the forwarded IP, got %q", got)
	}
}

// scimConflictFixture is a SCIM controller on a temporary database with one
// company that has SCIM on with a known token
type scimConflictFixture struct {
	db        *gorm.DB
	c         *Scim
	companyID uuid.UUID
	token     string
}

func newScimConflictFixture(t *testing.T) *scimConflictFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dsn := filepath.Join(t.TempDir(), "scim.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Company{},
		&database.CompanyScimConfig{},
		&database.Recipient{},
		&database.RecipientGroup{},
		&database.RecipientGroupRecipient{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := (database.Recipient{}).Migrate(db); err != nil {
		t.Fatalf("recipient migrate: %v", err)
	}
	f := &scimConflictFixture{db: db, companyID: uuid.New(), token: "scim-test-token"}
	now := time.Now().UTC()
	if err := db.Create(&database.Company{ID: f.companyID, CreatedAt: &now, UpdatedAt: &now, Name: "acme", AssetsKey: f.companyID.String()}).Error; err != nil {
		t.Fatalf("company: %v", err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(f.token), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	configs := &repository.CompanyScimConfig{DB: db}
	if _, err := configs.Insert(context.Background(), &model.CompanyScimConfig{
		CompanyID:   nullable.NewNullableWithValue(f.companyID),
		Enabled:     true,
		TokenPrefix: nullable.NewNullableWithValue("scim-tes"),
	}, string(hash)); err != nil {
		t.Fatalf("scim config: %v", err)
	}
	common := service.Common{Logger: zap.NewNop().Sugar()}
	companies := &repository.Company{DB: db}
	f.c = &Scim{
		Common: Common{Response: api.NewJSONResponseHandler(), Logger: zap.NewNop().Sugar()},
		ScimService: &service.Scim{
			Common:                      common,
			CompanyScimConfigRepository: configs,
			CompanyScimConfigService: &service.CompanyScimConfig{
				Common:                      common,
				CompanyScimConfigRepository: configs,
				CompanyRepository:           companies,
			},
			RecipientRepository:      &repository.Recipient{DB: db},
			RecipientGroupRepository: &repository.RecipientGroup{DB: db},
			CompanyRepository:        companies,
		},
	}
	return f
}

// recipient adds a recipient row with the exact email, in the company or
// without one when companyID is nil
func (f *scimConflictFixture) recipient(t *testing.T, email string, companyID *uuid.UUID, minute int) uuid.UUID {
	t.Helper()
	id := uuid.New()
	at := time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC)
	e := email
	if err := f.db.Create(&database.Recipient{ID: &id, CreatedAt: &at, UpdatedAt: &at, Email: &e, CompanyID: companyID}).Error; err != nil {
		t.Fatalf("recipient: %v", err)
	}
	return id
}

// call runs a SCIM user handler for the user and returns the status
func (f *scimConflictFixture) call(t *testing.T, handler func(*gin.Context), method string, userID uuid.UUID, body string) int {
	t.Helper()
	w := httptest.NewRecorder()
	g, _ := gin.CreateTestContext(w)
	g.Request = httptest.NewRequest(method, "/scim/v2/"+f.companyID.String()+"/Users/"+userID.String(), strings.NewReader(body))
	g.Request.Header.Set("Content-Type", "application/json")
	g.Request.Header.Set("Authorization", "Bearer "+f.token)
	g.Request.RemoteAddr = "198.51.100.7:4444"
	g.Params = gin.Params{{Key: "companyID", Value: f.companyID.String()}, {Key: "userID", Value: userID.String()}}
	handler(g)
	if w.Code == http.StatusConflict && !strings.Contains(w.Body.String(), `"uniqueness"`) {
		t.Errorf("409 without the uniqueness scimType: %s", w.Body.String())
	}
	return w.Code
}

// TestScimUserEmailConflictStatus checks that a replace or a patch to an
// email another recipient holds answers 409, whether the service check finds
// it or the unique index of the database refuses the update
func TestScimUserEmailConflictStatus(t *testing.T) {
	f := newScimConflictFixture(t)
	f.recipient(t, "shared@corp.test", nil, 0)
	userID := f.recipient(t, "other@corp.test", &f.companyID, 1)

	replace := func(email string) string {
		return `{"userName":"` + email + `","active":true,"emails":[{"value":"` + email + `","primary":true}]}`
	}
	patch := func(email string) string {
		return `{"Operations":[{"op":"replace","path":"emails[type eq \"work\"].value","value":"` + email + `"}]}`
	}
	if got := f.call(t, f.c.ReplaceUser, http.MethodPut, userID, replace("SHARED@corp.test")); got != http.StatusConflict {
		t.Errorf("replace to a taken email: status %d, want 409", got)
	}
	if got := f.call(t, f.c.PatchUser, http.MethodPatch, userID, patch("Shared@corp.test")); got != http.StatusConflict {
		t.Errorf("patch to a taken email: status %d, want 409", got)
	}

	// two rows of the company that differ only in case, as an old database
	// may hold. A change of case only is not checked by the service, the
	// unique index refuses the update
	upper := f.recipient(t, "Kate@corp.test", &f.companyID, 2)
	f.recipient(t, "kate@corp.test", &f.companyID, 3)
	if got := f.call(t, f.c.ReplaceUser, http.MethodPut, upper, replace("kate@corp.test")); got != http.StatusConflict {
		t.Errorf("replace refused by the index: status %d, want 409", got)
	}
	if got := f.call(t, f.c.PatchUser, http.MethodPatch, upper, patch("KATE@corp.test")); got != http.StatusConflict {
		t.Errorf("patch refused by the index: status %d, want 409", got)
	}

	// a free email still works
	if got := f.call(t, f.c.PatchUser, http.MethodPatch, userID, patch("free@corp.test")); got != http.StatusOK {
		t.Errorf("patch to a free email: status %d, want 200", got)
	}
}
