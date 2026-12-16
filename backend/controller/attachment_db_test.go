package controller

import (
	"bytes"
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
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// TestAttachmentSortColumns checks that every sort the attachments page can
// ask for is a column the repository allows, and that the two flag columns
// sort by their value
func TestAttachmentSortColumns(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "attachments.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Attachment{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rows := []struct {
		name     string
		embedded bool
		calendar bool
	}{
		{"a", true, false},
		{"b", false, true},
	}
	for _, r := range rows {
		id := uuid.New()
		if err := db.Create(&database.Attachment{
			ID: &id, CreatedAt: &now, UpdatedAt: &now,
			Name: r.name, Filename: r.name + ".txt",
			EmbeddedContent: r.embedded, SendAsCalendar: r.calendar,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	repo := &repository.Attachment{DB: db}
	list := func(sortBy string, desc bool) []string {
		q := &vo.QueryArgs{OrderBy: sortBy, Desc: desc}
		q.RemapOrderBy(AttachmentColumnsMap)
		if q.OrderBy == "" {
			t.Fatalf("%q is not in the sort map", sortBy)
		}
		res, err := repo.GetAllByContext(context.Background(), nil, q)
		if err != nil {
			t.Fatalf("sort by %q: %v", sortBy, err)
		}
		names := []string{}
		for _, a := range res.Rows {
			names = append(names, a.Name.MustGet().String())
		}
		return names
	}
	// the names the attachments page sends, its column titles in lower case
	for key := range AttachmentColumnsMap {
		list(key, false)
	}
	if got := list("embedded content", true); len(got) != 2 || got[0] != "a" {
		t.Fatalf("embedded content desc %v, want a first", got)
	}
	if got := list("send as calendar", true); len(got) != 2 || got[0] != "b" {
		t.Fatalf("send as calendar desc %v, want b first", got)
	}
}

// a session whose role holds no permissions must not list attachments, and
// the attempt must be in the audit log
func TestAttachmentListDeniedWithoutPermission(t *testing.T) {
	gin.SetMode(gin.TestMode)

	auditBuf := &bytes.Buffer{}
	auditLogger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(auditBuf),
		zapcore.InfoLevel,
	)).Sugar()
	ctrl := &Attachment{
		Common: Common{
			Response: api.NewJSONResponseHandler(),
			Logger:   zap.NewNop().Sugar(),
		},
		// the database is never reached on the denied path
		AttachmentService: &service.Attachment{
			Common: service.Common{Logger: zap.NewNop().Sugar(), AuditLogger: auditLogger},
		},
	}
	session := &model.Session{
		IP: "192.0.2.10",
		User: &model.User{
			ID:   nullable.NewNullableWithValue(uuid.New()),
			Role: &model.Role{Name: data.RoleCompanyUser},
		},
	}
	r := gin.New()
	r.GET("/attachment", func(g *gin.Context) {
		g.Set("session", session)
		ctrl.GetAllForContext(g)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/attachment", nil))

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", w.Code, w.Body.String())
	}
	got := auditBuf.String()
	if !strings.Contains(got, `"name":"Attachment.GetAll"`) || !strings.Contains(got, `"authorized":false`) {
		t.Fatalf("denied attempt missing from audit log: %q", got)
	}
}
