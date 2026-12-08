package service

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/repository"
	"go.uber.org/zap"
)

// testPNG encodes a PNG of the size, the width also marks the content
func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: uint8(w), A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// brandingFixture has two companies and a branding service with its own
// branding root
type brandingFixture struct {
	*companyScopeFixture
	branding *Branding
}

func newBrandingFixture(t *testing.T) *brandingFixture {
	t.Helper()
	base := newCompanyScopeFixture(t)
	if err := base.db.AutoMigrate(&database.Option{}, &database.PortalBranding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := (&database.PortalBranding{}).Migrate(base.db); err != nil {
		t.Fatalf("extra migrate: %v", err)
	}
	log := zap.NewNop().Sugar()
	common := Common{Logger: log, AuditLogger: log}
	return &brandingFixture{
		companyScopeFixture: base,
		branding: &Branding{
			Common:                   common,
			RootFolder:               filepath.Join(t.TempDir(), "branding"),
			OptionRepository:         &repository.Option{DB: base.db},
			FileService:              &File{Common: common},
			PortalBrandingRepository: &repository.PortalBranding{DB: base.db},
			CompanyRepository:        &repository.Company{DB: base.db},
		},
	}
}

// TestBrandingInstallScope checks the admin branding keeps its files in the
// branding root and its state in options, and that portal images never
// show up in it
func TestBrandingInstallScope(t *testing.T) {
	f := newBrandingFixture(t)
	b := f.branding
	ctx := context.Background()
	if _, found, err := b.GetImage(data.BrandingSlotLoginLogo); err != nil || found {
		t.Fatalf("no root yet must be not found, got %v %v", found, err)
	}
	img := testPNG(t, 3, 3)
	if err := b.SetImage(ctx, f.session, data.BrandingSlotLoginLogo, img); err != nil {
		t.Fatalf("set image: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.RootFolder, "login-logo.png")); err != nil {
		t.Fatalf("the admin image must be in the branding root: %v", err)
	}
	got, found, err := b.GetImage(data.BrandingSlotLoginLogo)
	if err != nil || !found || !bytes.Equal(got, img) {
		t.Fatalf("get image: %v %v", found, err)
	}
	if err := b.SetSideImageHidden(ctx, f.session, true); err != nil {
		t.Fatal(err)
	}
	if err := b.SetDisplay(ctx, f.session, data.BrandingSlotLoginLogo, BrandingDisplay{Fit: data.BrandingFitCover, Scale: 150}); err != nil {
		t.Fatal(err)
	}
	state, err := b.GetState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.LoginLogo != data.BrandingModeCustom || state.HeaderLogo != data.BrandingModeDefault ||
		!state.LoginSideImageHidden || state.Display[data.BrandingSlotLoginLogo].Fit != data.BrandingFitCover ||
		state.Display[data.BrandingSlotLoginLogo].Scale != 150 {
		t.Fatalf("state %+v", state)
	}

	// a portal image of every level leaves the admin branding alone
	if err := b.SetPortalImage(ctx, f.session, nil, data.BrandingSlotHeaderLogo, testPNG(t, 5, 5)); err != nil {
		t.Fatal(err)
	}
	if err := b.SetPortalImage(ctx, f.session, &f.c1, data.BrandingSlotHeaderLogo, testPNG(t, 6, 6)); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := b.GetImage(data.BrandingSlotHeaderLogo); found {
		t.Fatal("a portal image must not be an admin image")
	}
	if state, _ := b.GetState(ctx); state.HeaderLogo != data.BrandingModeDefault {
		t.Fatal("a portal image must not change the admin state")
	}

	if err := b.Reset(ctx, f.session, data.BrandingSlotLoginLogo); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := b.GetImage(data.BrandingSlotLoginLogo); found {
		t.Fatal("reset must remove the admin image")
	}
	if _, found, _ := b.GetImage("../portal/global/header-logo"); found {
		t.Fatal("an unknown slot must not be read")
	}
	if err := b.SetImage(ctx, f.session, "nope", img); err == nil {
		t.Fatal("an unknown slot must be refused")
	}
}
