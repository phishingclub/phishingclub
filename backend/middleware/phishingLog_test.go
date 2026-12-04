package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// TestPhishingLogLeavesOutWhoAsked: at the info level neither the access line
// nor a panic line holds the query, the id in a route, the user agent or the
// address of the request. At the debug level the access line has them. The
// lure code in a path is covered by TestLureCodeResolvesOnRecipientTemplateDomain.
func TestPhishingLogLeavesOutWhoAsked(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const id = "3f0c5d1e-aaaa-bbbb-cccc-1234567890ab"
	const agent = "TestAgent/9.9"
	run := func(level zapcore.Level, target string) string {
		var buf bytes.Buffer
		logger := zap.New(zapcore.NewCore(
			zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&buf), level,
		))
		r := gin.New()
		r.Use(PhishingAccessLog(logger), PhishingRecovery(logger))
		r.GET("/rb/:crID/:rbID", func(c *gin.Context) { c.Status(http.StatusOK) })
		r.GET("/panic/:crID", func(*gin.Context) { panic("boom") })
		r.NoRoute(func(c *gin.Context) { c.Status(http.StatusOK) })
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("User-Agent", agent)
		req.RemoteAddr = "203.0.113.77:4444"
		r.ServeHTTP(httptest.NewRecorder(), req)
		return buf.String()
	}
	for _, target := range []string{"/login?rid=" + id, "/rb/" + id + "/x", "/panic/" + id + "?rid=" + id} {
		out := run(zapcore.InfoLevel, target)
		if out == "" {
			t.Fatalf("%s: nothing was logged", target)
		}
		for _, secret := range []string{id, agent, "203.0.113.77"} {
			if strings.Contains(out, secret) {
				t.Fatalf("%s: the log holds %q: %s", target, secret, out)
			}
		}
	}
	if out := run(zapcore.InfoLevel, "/panic/"+id); !strings.Contains(out, "panic in phishing server handler") {
		t.Fatalf("the panic was not logged: %s", out)
	}
	out := run(zapcore.DebugLevel, "/login?rid="+id)
	for _, want := range []string{id, agent, "203.0.113.77"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the debug line lacks %q: %s", want, out)
		}
	}
}
