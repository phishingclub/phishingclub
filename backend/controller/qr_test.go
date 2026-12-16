package controller

import (
	"bytes"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/model"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// sessionWithRole is a session of a user with the role
func sessionWithRole(role string) *model.Session {
	return &model.Session{
		IP: "192.0.2.10",
		User: &model.User{
			ID:   nullable.NewNullableWithValue(uuid.New()),
			Role: &model.Role{Name: role},
		},
	}
}

// serveWithSession calls the handler with the session and the JSON body
func serveWithSession(session *model.Session, body string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/", func(g *gin.Context) {
		g.Set("session", session)
		handler(g)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

// TestQRNeedsPermission checks a session whose role holds no permissions gets
// no QR code, and an administrator still does
func TestQRNeedsPermission(t *testing.T) {
	q := &QRGenerator{Common: Common{Response: api.NewJSONResponseHandler(), Logger: zap.NewNop().Sugar()}}
	body := `{"url":"otpauth://totp/x?secret=JBSWY3DPEHPK3PXP"}`
	for name, handler := range map[string]gin.HandlerFunc{"html": q.ToHTML, "totp": q.ToTOTPURL} {
		if w := serveWithSession(sessionWithRole(data.RoleCompanyUser), body, handler); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: a role with no permissions got %d: %s", name, w.Code, w.Body.String())
		}
		if w := serveWithSession(sessionWithRole(data.RoleSuperAdministrator), body, handler); w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Errorf("%s: an administrator got %d", name, w.Code)
		}
	}
}

// TestQRTOTPResponseIsOnlyThePNG checks a QR code response is the PNG and
// nothing after it, and that no failure is logged for a request that worked
func TestQRTOTPResponseIsOnlyThePNG(t *testing.T) {
	logBuf := &bytes.Buffer{}
	logger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(logBuf),
		zapcore.DebugLevel,
	)).Sugar()
	q := &QRGenerator{Common: Common{Response: api.NewJSONResponseHandler(), Logger: logger}}
	body := `{"url":"otpauth://totp/x?secret=JBSWY3DPEHPK3PXP"}`
	w := serveWithSession(sessionWithRole(data.RoleSuperAdministrator), body, q.ToTOTPURL)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content type %q", ct)
	}
	img := w.Body.Bytes()
	if _, err := png.Decode(bytes.NewReader(img)); err != nil {
		t.Fatalf("not a PNG: %v", err)
	}
	// the IEND chunk is 4 bytes of type and 4 bytes of checksum and ends a PNG
	end := bytes.LastIndex(img, []byte("IEND"))
	if end < 0 || end+8 != len(img) {
		t.Fatalf("%d bytes follow the PNG: %q", len(img)-(end+8), img[end+8:])
	}
	if logBuf.Len() != 0 {
		t.Fatalf("a request that worked logged: %s", logBuf.String())
	}
}
