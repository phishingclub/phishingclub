package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/password"
	"go.uber.org/zap"
)

func companyIDQueryContext(rawQuery string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	g, _ := gin.CreateTestContext(rec)
	g.Request = httptest.NewRequest(http.MethodGet, "/?"+rawQuery, nil)
	return g, rec
}

func TestStrictCompanyIDQuery(t *testing.T) {
	g, _ := companyIDQueryContext("")
	cid, ok := strictCompanyIDQuery(g, api.NewJSONResponseHandler())
	if !ok || cid != nil {
		t.Fatalf("no companyID must mean no company, got ok=%v cid=%v", ok, cid)
	}

	g, _ = companyIDQueryContext("companyID=8a7f3c2e-1b4d-4c6a-9e0f-123456789abc")
	cid, ok = strictCompanyIDQuery(g, api.NewJSONResponseHandler())
	if !ok || cid == nil || cid.String() != "8a7f3c2e-1b4d-4c6a-9e0f-123456789abc" {
		t.Fatalf("a valid companyID must parse, got ok=%v cid=%v", ok, cid)
	}

	g, rec := companyIDQueryContext("companyID=not-a-uuid")
	cid, ok = strictCompanyIDQuery(g, api.NewJSONResponseHandler())
	if ok || cid != nil {
		t.Fatalf("a bad companyID must be refused, got ok=%v cid=%v", ok, cid)
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a bad companyID, got %d", rec.Code)
	}
}

// TestBusyHashIs429 checks a busy password hash answers 429, also when
// wrapped, from both shared error handlers
func TestBusyHashIs429(t *testing.T) {
	c := &Common{Response: api.NewJSONResponseHandler(), Logger: zap.NewNop().Sugar()}
	g, rec := companyIDQueryContext("")
	if c.handleErrors(g, errs.Wrap(password.ErrBusy)) || rec.Code != http.StatusTooManyRequests {
		t.Fatalf("handleErrors: expected 429, got %d", rec.Code)
	}
	g, rec = companyIDQueryContext("")
	if handleServerError(g, c.Response, password.ErrBusy) || rec.Code != http.StatusTooManyRequests {
		t.Fatalf("handleServerError: expected 429, got %d", rec.Code)
	}
}
