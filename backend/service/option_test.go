package service

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/vo"
)

func TestAuditOptionValueRedactsSSOSecret(t *testing.T) {
	secret := "super-secret-value-123"
	value := `{"enabled":true,"providerType":"entraid","clientID":"cid","tenantID":"tid","clientSecret":"` + secret + `","redirectURL":"https://example.test/cb"}`

	got := auditOptionValue(data.OptionKeyAdminSSOLogin, value)
	if strings.Contains(got, secret) {
		t.Fatalf("audit value contains the client secret: %s", got)
	}
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("audit value should mark the secret as redacted: %s", got)
	}
	if !strings.Contains(got, `"clientID":"cid"`) {
		t.Fatalf("audit value should keep non secret fields: %s", got)
	}
}

func TestAuditOptionValueUnparsableSSOIsWithheld(t *testing.T) {
	got := auditOptionValue(data.OptionKeyAdminSSOLogin, `{"clientSecret":"abc"`)
	if got != "[redacted]" {
		t.Fatalf("expected whole value withheld, got %s", got)
	}
}

func TestAuditOptionValueOtherKeysUnchanged(t *testing.T) {
	for _, v := range []string{data.OptionValueDisplayModeWhitebox, data.OptionValueDisplayModeAll} {
		if got := auditOptionValue(data.OptionKeyDisplayMode, v); got != v {
			t.Fatalf("expected value %s unchanged, got %s", v, got)
		}
	}
}

func TestIsValidDisplayMode(t *testing.T) {
	for _, v := range []string{
		data.OptionValueDisplayModeWhitebox,
		data.OptionValueDisplayModeBlackbox,
		data.OptionValueDisplayModeAll,
	} {
		if !isValidDisplayMode(v) {
			t.Fatalf("expected %q to be a valid display mode", v)
		}
	}
	for _, v := range []string{"", "ALL", "both", "whitebox "} {
		if isValidDisplayMode(v) {
			t.Fatalf("expected %q to be rejected", v)
		}
	}
}

// a converted service function: an invalid option key is a validation
// failure after the permission check
func TestSetOptionByKeyFailedIsAudited(t *testing.T) {
	logger, buf := bufferLogger(0)
	o := &Option{Common: Common{Logger: logger}}
	session := adminSession(uuid.New(), data.RoleSuperAdministrator)
	err := o.SetOptionByKey(context.Background(), session, &model.Option{
		Key:   *vo.NewString127Must("no_such_option"),
		Value: *vo.NewOptionalString1MBMust("x"),
	})
	if err == nil {
		t.Fatal("expected an invalid key to fail")
	}
	out := buf.String()
	if strings.Count(out, `"name":"Option.SetOptionByKey"`) != 1 ||
		!strings.Contains(out, `"result":"failed"`) || !strings.Contains(out, `"errorClass":"validation"`) {
		t.Fatalf("failed option event: %q", out)
	}
}

// the value of an unknown option key is not written, it could be a secret
func TestSetOptionByKeyUnknownKeyHidesValue(t *testing.T) {
	logger, buf := bufferLogger(0)
	o := &Option{Common: Common{Logger: logger}}
	session := adminSession(uuid.New(), data.RoleSuperAdministrator)
	_ = o.SetOptionByKey(context.Background(), session, &model.Option{
		Key:   *vo.NewString127Must("no_such_option"),
		Value: *vo.NewOptionalString1MBMust("pasted-secret-value"),
	})
	if strings.Contains(buf.String(), "pasted-secret-value") {
		t.Fatalf("the value of an unknown key reached the audit log: %q", buf.String())
	}
}
