package controller

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
)

// TestAssetCreateInvalidCompanyID checks an upload with a company id that is
// not a UUID is refused with one validation error and does not reach the
// asset service, which is nil here so reaching it would panic
func TestAssetCreateInvalidCompanyID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "asset.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Option{}); err != nil {
		t.Fatal(err)
	}
	optionRepo := &repository.Option{DB: db}
	id := uuid.New()
	if _, err := optionRepo.Insert(context.Background(), &model.Option{
		ID:    nullable.NewNullableWithValue(id),
		Key:   *vo.NewString127Must(data.OptionKeyMaxFileUploadSizeMB),
		Value: *vo.NewOptionalString1MBMust("10"),
	}); err != nil {
		t.Fatal(err)
	}
	logger := zap.NewNop().Sugar()
	ctrl := &Asset{
		Common: Common{Response: api.NewJSONResponseHandler(), Logger: logger},
		OptionService: &service.Option{
			Common:           service.Common{Logger: logger},
			OptionRepository: optionRepo,
		},
	}

	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("files", "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("content"))
	_ = mw.WriteField("name", "a")
	_ = mw.WriteField("path", "a.txt")
	_ = mw.WriteField("companyID", "not-a-uuid")
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.POST("/", func(g *gin.Context) {
		g.Set("session", sessionWithRole(data.RoleSuperAdministrator))
		ctrl.Create(g)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	if n := strings.Count(w.Body.String(), `"success"`); n != 1 {
		t.Fatalf("%d responses in the body: %s", n, w.Body.String())
	}
}
