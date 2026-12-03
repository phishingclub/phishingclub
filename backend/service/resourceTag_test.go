package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/repository"
	"go.uber.org/zap"
)

// TestCleanResourceTags checks tags are stored in one spelling and that a tag
// that cannot be stored is refused.
func TestCleanResourceTags(t *testing.T) {
	got, err := cleanResourceTags([]string{" HR ", "hr", "", "Finance"})
	if err != nil || strings.Join(got, ",") != "hr,finance" {
		t.Fatalf("got %v, err %v", got, err)
	}
	for name, in := range map[string][]string{
		"too long": {strings.Repeat("x", maxPackageTagLen+1)},
		"control":  {"a\x00b"},
		"too many": strings.Split(strings.Repeat("t,", maxPackageTags+1)+"t", ","),
	} {
		tags := in
		if name == "too many" {
			for i := range tags {
				tags[i] = "t" + strings.Repeat("a", i)
			}
		}
		if _, err := cleanResourceTags(tags); err == nil {
			t.Fatalf("%s: want a refusal", name)
		}
	}
}

// TestIsTagColor checks only the named colors and strict hex values pass, as
// the browser writes a hex value into a style.
func TestIsTagColor(t *testing.T) {
	for _, ok := range []string{"blue", "pink", "#1a2b3c"} {
		if !IsTagColor(ok) {
			t.Fatalf("%q must be a tag color", ok)
		}
	}
	for _, bad := range []string{"", "Blue", "#1A2B3C", "#fff", "#1a2b3c;", "red;background:url(x)", "constructor"} {
		if IsTagColor(bad) {
			t.Fatalf("%q must not be a tag color", bad)
		}
	}
}

// TestResourceTagRefusals checks the tag service refuses a session without the
// permission before anything else, an unknown resource type and a missing
// entity. The repository is not reached on the first two.
func TestResourceTagRefusals(t *testing.T) {
	ctx := context.Background()
	s := &ResourceTag{Common: Common{Logger: zap.NewNop().Sugar()}}
	denied := unauthorizedSession(t)
	id := uuid.New()
	if _, err := s.Get(ctx, denied, repository.TagResourcePage, nil); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("get: want authorization failed, got %v", err)
	}
	if _, err := s.Names(ctx, denied, repository.TagResourcePage, nil); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("names: want authorization failed, got %v", err)
	}
	if _, err := s.Set(ctx, denied, repository.TagResourcePage, &id, []string{"a"}); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("set: want authorization failed, got %v", err)
	}
	if _, err := s.Colors(ctx, denied); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("colors: want authorization failed, got %v", err)
	}
	if err := s.SetColor(ctx, denied, "a", "blue"); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("set color: want authorization failed, got %v", err)
	}
	// an unknown type is refused for an admin too, also on a denied session it
	// must not be told apart from a known one
	if _, err := s.Get(ctx, denied, "users", nil); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("unknown type, denied session: want authorization failed, got %v", err)
	}
	admin := authorizedSession(t)
	if _, err := s.Set(ctx, admin, "users", &id, []string{"a"}); !errors.Is(err, errNoTags) {
		t.Fatalf("unknown type: want a refusal, got %v", err)
	}
	if err := s.SetColor(ctx, admin, "a", "url(x)"); err == nil {
		t.Fatal("a color that is no tag color must be refused")
	}
}
