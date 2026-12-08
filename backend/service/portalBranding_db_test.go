package service

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"gorm.io/gorm"
)

// portalImage reads what the portal of a company shows for a slot
func (f *brandingFixture) portalImage(companyID uuid.UUID, slot string) ([]byte, bool) {
	f.t.Helper()
	content, found, err := f.branding.PortalImage(context.Background(), &companyID, slot)
	if err != nil {
		f.t.Fatalf("portal image: %v", err)
	}
	return content, found
}

func (f *brandingFixture) resolve(companyID uuid.UUID) *model.ResolvedPortalBranding {
	f.t.Helper()
	r, err := f.branding.ResolvePortal(context.Background(), &companyID)
	if err != nil {
		f.t.Fatalf("resolve: %v", err)
	}
	return r
}

// TestPortalBrandingImageScopes checks a company image is only served for
// that company, the global image is the fallback, then the built in look,
// and the admin images are never inherited
func TestPortalBrandingImageScopes(t *testing.T) {
	f := newBrandingFixture(t)
	b := f.branding
	ctx := context.Background()
	slot := data.BrandingSlotHeaderLogo

	r := f.resolve(f.c1)
	if r.Title != model.PortalBrandingBuiltinTitle || r.HeaderLogo != data.BrandingModeDefault ||
		r.Sources[slot] != model.PortalPolicySourceBuiltin || r.Sources[model.PortalBrandingFieldTitle] != model.PortalPolicySourceBuiltin {
		t.Fatalf("nothing stored must resolve built in, got %+v", r)
	}
	if _, found := f.portalImage(f.c1, slot); found {
		t.Fatal("no image at any level must be not found")
	}

	// the admin image is the operator's own look
	if err := b.SetImage(ctx, f.session, slot, testPNG(t, 9, 9)); err != nil {
		t.Fatal(err)
	}
	if _, found := f.portalImage(f.c1, slot); found {
		t.Fatal("the admin image must not be inherited by the portal")
	}

	global, own := testPNG(t, 10, 10), testPNG(t, 11, 11)
	if err := b.SetPortalImage(ctx, f.session, nil, slot, global); err != nil {
		t.Fatal(err)
	}
	if err := b.SetPortalImage(ctx, f.session, &f.c1, slot, own); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b.RootFolder, "portal", "company", f.c1.String(), "header-logo.png")); err != nil {
		t.Fatalf("company image folder: %v", err)
	}
	if got, _ := f.portalImage(f.c1, slot); !bytes.Equal(got, own) {
		t.Fatal("c1 must get its own image")
	}
	if got, _ := f.portalImage(f.c2, slot); !bytes.Equal(got, global) {
		t.Fatal("c2 must get the global image, never the image of c1")
	}
	// no company, as before sign in on the shared host, is the global level
	if got, found, err := b.PortalImage(ctx, nil, slot); err != nil || !found || !bytes.Equal(got, global) {
		t.Fatalf("no company must get the global image: %v %v", found, err)
	}
	if rg, err := b.ResolvePortal(ctx, nil); err != nil || rg.Sources[slot] != model.PortalPolicySourceGlobal {
		t.Fatalf("no company must resolve the global level: %+v %v", rg, err)
	}
	r1, r2 := f.resolve(f.c1), f.resolve(f.c2)
	if r1.Sources[slot] != model.PortalPolicySourceCompany || r2.Sources[slot] != model.PortalPolicySourceGlobal ||
		r1.HeaderLogo != data.BrandingModeCustom || r2.HeaderLogo != data.BrandingModeCustom || r1.LoginLogo != data.BrandingModeDefault {
		t.Fatalf("sources c1 %v c2 %v", r1.Sources, r2.Sources)
	}
	if r1.Version == r2.Version {
		t.Fatal("the version must differ when the images differ")
	}

	// the admin preview of a level shows what its portal shows
	got, found, err := b.GetPortalImage(ctx, f.session, &f.c2, slot)
	if err != nil || !found || !bytes.Equal(got, global) {
		t.Fatalf("preview c2: %v %v", found, err)
	}

	if err := b.ResetPortalImage(ctx, f.session, &f.c1, slot); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.portalImage(f.c1, slot); !bytes.Equal(got, global) {
		t.Fatal("after reset c1 must fall back to the global image")
	}
	if err := b.ResetPortalImage(ctx, f.session, nil, slot); err != nil {
		t.Fatal(err)
	}
	if _, found := f.portalImage(f.c1, slot); found {
		t.Fatal("after both resets the built in look must be used")
	}
	if _, found := f.portalImage(f.c1, "../../login-logo"); found {
		t.Fatal("an unknown slot must be not found")
	}
}

// TestPortalBrandingUnknownCompany checks a company that is not in the
// database is not found and gets no folder
func TestPortalBrandingUnknownCompany(t *testing.T) {
	f := newBrandingFixture(t)
	b := f.branding
	ctx := context.Background()
	unknown := uuid.New()
	if err := b.SetPortalImage(ctx, f.session, &unknown, data.BrandingSlotLoginLogo, testPNG(t, 2, 2)); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("upload for an unknown company: %v", err)
	}
	if _, err := b.GetPortal(ctx, f.session, &unknown); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("get for an unknown company: %v", err)
	}
	if _, err := b.SetPortalText(ctx, f.session, &unknown, strp("x"), nil, nil); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("text for an unknown company: %v", err)
	}
	if _, err := b.ResolvePortal(ctx, &unknown); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("resolve for an unknown company: %v", err)
	}
	if _, _, err := b.PortalImage(ctx, &unknown, data.BrandingSlotLoginLogo); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("image for an unknown company: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.RootFolder, "portal", "company", unknown.String())); !os.IsNotExist(err) {
		t.Fatalf("no folder may be made for an unknown company: %v", err)
	}
}

// TestPortalBrandingPNGValidation checks only small real PNG files are
// stored
func TestPortalBrandingPNGValidation(t *testing.T) {
	f := newBrandingFixture(t)
	b := f.branding
	ctx := context.Background()
	valid := testPNG(t, 2, 2)
	for name, content := range map[string][]byte{
		"empty":      nil,
		"svg":        []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"html":       []byte(`<html><script>alert(1)</script></html>`),
		"truncated":  valid[:len(valid)-12],
		"too wide":   testPNG(t, data.BrandingMaxImageDimension+1, 1),
		"too large":  append(append([]byte{}, valid...), make([]byte, data.BrandingMaxUploadBytes)...),
		"png header": append([]byte("\x89PNG\r\n\x1a\n"), []byte("not a png")...),
	} {
		err := b.SetPortalImage(ctx, f.session, &f.c1, data.BrandingSlotLoginLogo, content)
		var v errs.ValidationError
		if !errors.As(err, &v) {
			t.Errorf("%s: want a validation error, got %v", name, err)
		}
	}
	if _, found := f.portalImage(f.c1, data.BrandingSlotLoginLogo); found {
		t.Fatal("a refused file must not be stored")
	}
	if err := b.SetPortalImage(ctx, f.session, &f.c1, "../../../escape", valid); err == nil {
		t.Fatal("an unknown slot must be refused")
	}
}

// TestPortalBrandingFields checks title, colour, display and side image
// rules and that each resolves company, global, built in on its own
func TestPortalBrandingFields(t *testing.T) {
	f := newBrandingFixture(t)
	b := f.branding
	ctx := context.Background()

	for _, bad := range []string{"", "   ", strings.Repeat("a", 65), "a<b", "a>b", "tab\there", "nul\x00", "\xff"} {
		if _, err := b.SetPortalText(ctx, f.session, nil, strp(bad), nil, nil); err == nil {
			t.Errorf("title %q must be refused", bad)
		}
	}
	for _, bad := range []string{"#abc", "445ecc", "#gggggg", "#445ecc;x", "red", "#445ecc ", " #445ecc", "#445ECCff"} {
		if _, err := b.SetPortalText(ctx, f.session, nil, nil, strp(bad), nil); err == nil {
			t.Errorf("colour %q must be refused", bad)
		}
		_, err := b.SetPortalText(ctx, f.session, nil, nil, nil, strp(bad))
		if err == nil || !strings.Contains(err.Error(), model.PortalBrandingFieldPortalColor) {
			t.Errorf("portal colour %q must be refused on its own field: %v", bad, err)
		}
	}
	view, err := b.SetPortalText(ctx, f.session, nil, strp("  Acme security  "), strp("#445ECC"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if *view.Branding.Title != "Acme security" || *view.Branding.AccentColor != "#445ecc" {
		t.Fatalf("stored %+v", view.Branding)
	}
	if _, err := b.SetPortalText(ctx, f.session, nil, strp(strings.Repeat("é", 64)), strp("#000000"), nil); err != nil {
		t.Fatalf("64 characters must be allowed: %v", err)
	}
	if _, err := b.SetPortalText(ctx, f.session, nil, strp("Acme security"), strp("#445ecc"), nil); err != nil {
		t.Fatal(err)
	}

	// c1 sets its own title only
	if _, err := b.SetPortalText(ctx, f.session, &f.c1, strp("C1 portal"), nil, nil); err != nil {
		t.Fatal(err)
	}
	r1, r2 := f.resolve(f.c1), f.resolve(f.c2)
	if r1.Title != "C1 portal" || r1.Sources[model.PortalBrandingFieldTitle] != model.PortalPolicySourceCompany ||
		r1.AccentColor == nil || *r1.AccentColor != "#445ecc" || r1.Sources[model.PortalBrandingFieldAccentColor] != model.PortalPolicySourceGlobal {
		t.Fatalf("c1 %+v", r1)
	}
	if r2.Title != "Acme security" || r2.Sources[model.PortalBrandingFieldTitle] != model.PortalPolicySourceGlobal {
		t.Fatalf("c2 %+v", r2)
	}
	// no level sets a portal colour, so it is the resolved login colour
	if r1.PortalColor == nil || *r1.PortalColor != "#445ecc" ||
		r1.Sources[model.PortalBrandingFieldPortalColor] != model.PortalPolicySourceBuiltin {
		t.Fatalf("c1 portal colour must be the login colour %+v", r1)
	}
	// c1 login colour only: its portal colour follows its own login colour
	if _, err := b.SetPortalText(ctx, f.session, &f.c1, strp("C1 portal"), strp("#222222"), nil); err != nil {
		t.Fatal(err)
	}
	if r := f.resolve(f.c1); r.AccentColor == nil || *r.AccentColor != "#222222" || r.PortalColor == nil || *r.PortalColor != "#222222" {
		t.Fatalf("c1 portal colour must follow its login colour %+v", r)
	}
	// a global portal colour comes before the company login colour
	view, err = b.SetPortalText(ctx, f.session, nil, strp("Acme security"), strp("#445ecc"), strp("#11AA11"))
	if err != nil {
		t.Fatal(err)
	}
	if view.Branding.PortalColor == nil || *view.Branding.PortalColor != "#11aa11" {
		t.Fatalf("stored portal colour %+v", view.Branding)
	}
	r1, r2 = f.resolve(f.c1), f.resolve(f.c2)
	if r1.PortalColor == nil || *r1.PortalColor != "#11aa11" || r1.Sources[model.PortalBrandingFieldPortalColor] != model.PortalPolicySourceGlobal ||
		*r1.AccentColor != "#222222" {
		t.Fatalf("c1 must take the global portal colour %+v", r1)
	}
	if r2.PortalColor == nil || *r2.PortalColor != "#11aa11" || *r2.AccentColor != "#445ecc" {
		t.Fatalf("c2 colours %+v", r2)
	}
	// the company portal colour comes first
	if _, err := b.SetPortalText(ctx, f.session, &f.c1, strp("C1 portal"), nil, strp("#333333")); err != nil {
		t.Fatal(err)
	}
	if r := f.resolve(f.c1); *r.PortalColor != "#333333" || r.Sources[model.PortalBrandingFieldPortalColor] != model.PortalPolicySourceCompany ||
		*r.AccentColor != "#445ecc" {
		t.Fatalf("c1 own portal colour %+v", r)
	}

	// clearing global gives the built in values
	if _, err := b.SetPortalText(ctx, f.session, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if r2 := f.resolve(f.c2); r2.Title != model.PortalBrandingBuiltinTitle || r2.AccentColor != nil || r2.PortalColor != nil {
		t.Fatalf("cleared global %+v", r2)
	}

	// display: bad values take the default, nil inherits
	slot := data.BrandingSlotLoginLogo
	if err := b.SetPortalDisplay(ctx, f.session, nil, slot, &BrandingDisplay{
		Fit: data.BrandingFitFill, Scale: 150, Background: data.BrandingBackgroundDark, PositionX: "right", PositionY: "bottom",
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetPortalDisplay(ctx, f.session, &f.c1, slot, &BrandingDisplay{
		Fit: "url(x)", Scale: 9999, Background: "red;", PositionX: "evil", PositionY: "top",
	}); err != nil {
		t.Fatal(err)
	}
	r1, r2 = f.resolve(f.c1), f.resolve(f.c2)
	if d := r1.Display[slot]; d != defaultDisplay(slot) || r1.Sources["display."+slot] != model.PortalPolicySourceCompany {
		t.Fatalf("invalid fields must take the default: %+v", d)
	}
	if d := r2.Display[slot]; d.Fit != data.BrandingFitFill || d.Scale != 150 || r2.Sources["display."+slot] != model.PortalPolicySourceGlobal {
		t.Fatalf("c2 display %+v", d)
	}
	if err := b.SetPortalDisplay(ctx, f.session, &f.c1, slot, nil); err != nil {
		t.Fatal(err)
	}
	if d := f.resolve(f.c1).Display[slot]; d.Fit != data.BrandingFitFill {
		t.Fatalf("a cleared display must inherit: %+v", d)
	}

	// side image: global hides it, a company upload shows its own, a reset
	// inherits again
	side := data.BrandingSlotLoginSideImage
	if err := b.SetPortalSideImageHidden(ctx, f.session, nil, boolp(true)); err != nil {
		t.Fatal(err)
	}
	if !f.resolve(f.c1).LoginSideImageHidden {
		t.Fatal("c1 must inherit the hidden side image")
	}
	if err := b.SetPortalImage(ctx, f.session, &f.c1, side, testPNG(t, 4, 4)); err != nil {
		t.Fatal(err)
	}
	if f.resolve(f.c1).LoginSideImageHidden || !f.resolve(f.c2).LoginSideImageHidden {
		t.Fatal("an uploaded side image must show for that company only")
	}
	if err := b.ResetPortalImage(ctx, f.session, &f.c1, side); err != nil {
		t.Fatal(err)
	}
	if r := f.resolve(f.c1); !r.LoginSideImageHidden || r.Sources[model.PortalBrandingFieldLoginSideImageHidden] != model.PortalPolicySourceGlobal {
		t.Fatalf("after reset the hidden state must inherit: %+v", r)
	}
	if _, err := b.SetPortalText(ctx, f.session, &f.c1, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if v, err := b.GetPortal(ctx, f.session, &f.c1); err != nil || v.Branding.Title != nil || v.Resolved.Title != model.PortalBrandingBuiltinTitle {
		t.Fatalf("cleared c1 %+v %v", v, err)
	}
}

// TestPortalBrandingAuth checks only an administrator manages the portal
// branding
func TestPortalBrandingAuth(t *testing.T) {
	f := newBrandingFixture(t)
	b := f.branding
	ctx := context.Background()
	user := sessionWithRole(data.RoleCompanyUser)
	if _, err := b.GetPortal(ctx, user, &f.c1); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("get: %v", err)
	}
	if err := b.SetPortalImage(ctx, user, &f.c1, data.BrandingSlotLoginLogo, testPNG(t, 2, 2)); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("image: %v", err)
	}
	if _, err := b.SetPortalText(ctx, user, nil, strp("x"), nil, nil); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("text: %v", err)
	}
	if _, _, err := b.GetPortalImage(ctx, user, nil, data.BrandingSlotLoginLogo); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("preview: %v", err)
	}
}
