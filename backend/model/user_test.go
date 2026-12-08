package model

import (
	"testing"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/vo"
)

// TestUserCompanyForRole checks a company admin needs a company, a super
// administrator must have none, and only administrators are admin server
// users
func TestUserCompanyForRole(t *testing.T) {
	newUser := func(role string, company bool) *User {
		u := &User{
			Name:     nullable.NewNullableWithValue(*vo.NewUserFullnameMust("A User")),
			Username: nullable.NewNullableWithValue(*vo.NewUsernameMust("auser")),
			Email:    nullable.NewNullableWithValue(*vo.NewEmailMust("a@example.test")),
			Role:     &Role{ID: uuid.New(), Name: role},
		}
		if company {
			u.CompanyID = nullable.NewNullableWithValue(uuid.New())
		}
		return u
	}
	for _, tc := range []struct {
		role    string
		company bool
		ok      bool
	}{
		{data.RoleCompanyUser, true, true},
		{data.RoleCompanyUser, false, false},
		{data.RoleSuperAdministrator, false, true},
		{data.RoleSuperAdministrator, true, false},
	} {
		err := newUser(tc.role, tc.company).Validate()
		if (err == nil) != tc.ok {
			t.Errorf("role %s company %v: got %v", tc.role, tc.company, err)
		}
	}
	if !IsAdminServerUser(newUser(data.RoleSuperAdministrator, false)) ||
		!IsAdminServerUser(newUser(data.RoleSystem, false)) {
		t.Fatal("administrators must be admin server users")
	}
	if IsAdminServerUser(newUser(data.RoleCompanyUser, true)) || IsAdminServerUser(&User{}) || IsAdminServerUser(nil) {
		t.Fatal("company admins and users without a role must not be admin server users")
	}
}
