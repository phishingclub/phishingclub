package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"go.uber.org/zap/zapcore"
)

func TestSSOCallbackFailureAudit(t *testing.T) {
	logger, buf := bufferLogger(zapcore.InfoLevel)
	s := &SSO{Common: Common{Logger: logger}}
	s.auditSSOFailure(data.SSOProviderOIDC, "203.0.113.8", "exchangeFailed")
	ev := auditEventsNamed(t, buf.String(), "User.SSOLogin")
	if len(ev) != 1 || ev[0]["authorized"] != false || ev[0]["ip"] != "203.0.113.8" ||
		details(ev[0])["provider"] != data.SSOProviderOIDC || details(ev[0])["reason"] != "exchangeFailed" {
		t.Fatalf("callback failure event: %v", ev)
	}
}

func TestOIDCFailureReason(t *testing.T) {
	cases := map[string]error{
		"emailNotVerified": errs.Wrap(errs.ErrSSOEmailNotVerified),
		"noEmail":          errs.Wrap(errs.ErrSSONoEmail),
		"mfaRequired":      fmt.Errorf("%w (acr)", errs.ErrSSOMFARequired),
		"exchangeFailed":   errors.New("oauth2: invalid_grant"),
	}
	for want, err := range cases {
		if got := oidcFailureReason(err); got != want {
			t.Errorf("oidcFailureReason(%v) = %s, want %s", err, got, want)
		}
	}
}
