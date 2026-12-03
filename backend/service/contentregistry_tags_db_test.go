package service

import (
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/registry"
)

// TestSyncPackageTags checks the tags of a Bait Box package list are stored,
// follow a later change, and reach the installed entities of the package.
func TestSyncPackageTags(t *testing.T) {
	h := newRegFixture(t)
	regID, err := h.s.RegistryRepository.InsertRegistry(h.ctx, &database.Registry{Name: "Box", URL: "https://box.test"})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", maxPackageTagLen+1)
	index := &registry.IndexResult{
		Packages: []registry.PackageSummary{
			{Namespace: "acme", Name: "login", Tags: []string{"Microsoft", " login ", "microsoft", "", long, "nu\x00l"}},
			{Namespace: "acme", Name: "plain"},
			{Namespace: "ac/me", Name: "odd", Tags: []string{"odd"}},
			{Namespace: "acme", Name: "nu\x00l", Tags: []string{"odd"}},
		},
		TagColors: map[string]string{"Microsoft": "blue", " login ": "url(x)"},
	}
	h.s.syncPackageTags(h.ctx, regID, index)
	stored, err := h.s.RegistryRepository.GetRegistryPackageTags(h.ctx, regID)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(packageTagKeys(stored), "|")
	if want := "acme/login\x1flogin\x1f|acme/login\x1fmicrosoft\x1fblue"; got != want {
		t.Fatalf("stored tags: got %q, want %q", got, want)
	}
	// the same list again writes nothing: the rows keep their ids
	firstID := stored[0].ID.String()
	h.s.syncPackageTags(h.ctx, regID, index)
	again, _ := h.s.RegistryRepository.GetRegistryPackageTags(h.ctx, regID)
	if len(again) != 2 || again[0].ID.String() != firstID {
		t.Fatal("an unchanged tag list must not be written again")
	}

	ip, err := h.s.RegistryRepository.InsertInstalledPackage(h.ctx, &database.InstalledPackage{
		RegistryID: regID, PackageID: "acme/login", PackageType: "page", Version: "1.0.0", ContentHash: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	pageID := uuid.New()
	if _, err := h.s.RegistryRepository.InsertInstalledResource(h.ctx, &database.InstalledResource{
		InstalledPackageID: ip, ResourceType: "page", ResourceID: &pageID, InstalledContentHash: "h",
	}); err != nil {
		t.Fatal(err)
	}
	tagsOf := func() string {
		views, err := h.s.ListInstalledResources(h.ctx, h.session)
		if err != nil {
			t.Fatal(err)
		}
		if len(views) != 1 {
			t.Fatalf("got %d resources, want 1", len(views))
		}
		names := []string{}
		for _, tag := range views[0].Tags {
			names = append(names, tag.Name+":"+tag.Color)
		}
		return strings.Join(names, ",")
	}
	if got := tagsOf(); got != "login:,microsoft:blue" {
		t.Fatalf("resource tags: got %q", got)
	}
	// a tag edited in the Bait Box follows on the next read of its list
	index.Packages[0].Tags = []string{"okta"}
	h.s.syncPackageTags(h.ctx, regID, index)
	if got := tagsOf(); got != "okta:" {
		t.Fatalf("resource tags after the change: got %q", got)
	}
}

// TestPackageTagRowsCap checks a huge package list cannot fill the table, and
// that the installed packages keep their tags when the list is cut.
func TestPackageTagRowsCap(t *testing.T) {
	index := &registry.IndexResult{}
	for i := 0; i < maxPackageTagRows+50; i++ {
		index.Packages = append(index.Packages, registry.PackageSummary{
			Namespace: "bulk", Name: "p" + strconv.Itoa(i), Tags: []string{"a"},
		})
	}
	index.Packages = append(index.Packages, registry.PackageSummary{
		Namespace: "acme", Name: "installed", Tags: []string{"kept"},
	})
	rows := packageTagRows(index, map[string]bool{"acme/installed": true})
	if len(rows) != maxPackageTagRows {
		t.Fatalf("got %d rows, want %d", len(rows), maxPackageTagRows)
	}
	if rows[0].PackageID != "acme/installed" || rows[0].Tag != "kept" {
		t.Fatalf("the installed package must come first, got %s %s", rows[0].PackageID, rows[0].Tag)
	}
}
