package middleware

import (
	"testing"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/model"
	"go.uber.org/zap"
)

// TestAdminRoleAllowed checks the admin session gate lets only
// administrators through and refuses company admins, sessions without a
// user and users without a role
func TestAdminRoleAllowed(t *testing.T) {
	logger := zap.NewNop().Sugar()
	withRole := func(role string) *model.Session {
		return &model.Session{User: &model.User{
			ID:   nullable.NewNullableWithValue(uuid.New()),
			Role: &model.Role{ID: uuid.New(), Name: role},
		}}
	}
	for name, tc := range map[string]struct {
		session *model.Session
		allowed bool
	}{
		"super administrator": {withRole(data.RoleSuperAdministrator), true},
		"system":              {withRole(data.RoleSystem), true},
		"company admin":       {withRole(data.RoleCompanyUser), false},
		"unknown role":        {withRole("auditor"), false},
		"no role":             {&model.Session{User: &model.User{}}, false},
		"no user":             {&model.Session{}, false},
		"no session":          {nil, false},
	} {
		if got := adminRoleAllowed(tc.session, logger); got != tc.allowed {
			t.Errorf("%s: allowed = %v, want %v", name, got, tc.allowed)
		}
	}
}
