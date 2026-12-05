package controller

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/service"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// TestReportPDFNeedsPermission checks a session whose role holds no
// permissions is refused before the PDF setting is read, and that the refusal
// is in the audit log. The option service is nil, so reading the setting
// would panic.
func TestReportPDFNeedsPermission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	audit := &bytes.Buffer{}
	logger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(audit),
		zapcore.InfoLevel,
	)).Sugar()
	common := service.Common{Logger: zap.NewNop().Sugar(), AuditLogger: logger}
	r := &ReportTemplate{
		Common:                Common{Response: api.NewJSONResponseHandler(), Logger: zap.NewNop().Sugar()},
		ReportTemplateService: &service.ReportTemplate{Common: common},
		CampaignService:       &service.Campaign{Common: common},
	}
	session := sessionWithRole(data.RoleCompanyUser)
	router := gin.New()
	router.Use(func(g *gin.Context) { g.Set("session", session) })
	router.GET("/campaign/:id/report", r.GeneratePDFByCampaignID)
	router.POST("/preview", r.PreviewPDF)

	for name, req := range map[string]*http.Request{
		"Campaign.ExportReport":     httptest.NewRequest(http.MethodGet, "/campaign/"+uuid.NewString()+"/report", nil),
		"ReportTemplate.PreviewPDF": httptest.NewRequest(http.MethodPost, "/preview", strings.NewReader(`{"content":"x"}`)),
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: a role with no permissions got %d: %s", name, w.Code, w.Body.String())
		}
		if !strings.Contains(audit.String(), name) {
			t.Errorf("%s: the refusal is not in the audit log: %s", name, audit.String())
		}
	}
	if strings.Contains(audit.String(), `"authorized":true`) || strings.Contains(audit.String(), `"authorized": true`) {
		t.Errorf("a refused request was audited as allowed: %s", audit.String())
	}
}
