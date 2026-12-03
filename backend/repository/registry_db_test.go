package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/vo"
)

// TestWithPackageTag checks the tag filter of a list keeps only the entities of
// its own type that a package with the tag installed, and that a package of
// the same name in another registry does not lend its tags.
func TestWithPackageTag(t *testing.T) {
	db, captured := newBuilderDB(t,
		&database.Page{}, &database.Company{}, &database.InstalledPackage{},
		&database.InstalledResource{}, &database.RegistryPackageTag{}, &database.ResourceTag{},
	)
	ctx := context.Background()
	reg := &Registry{DB: db}
	pages := &Page{DB: db}
	regA, regB := uuid.New(), uuid.New()

	page := func(name string) *uuid.UUID {
		id := uuid.New()
		row := &database.Page{ID: &id, CreatedAt: now(), UpdatedAt: now(), Name: name, Content: "x"}
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		return &id
	}
	install := func(registryID uuid.UUID, packageID, resourceType string, resourceID *uuid.UUID) {
		ip, err := reg.InsertInstalledPackage(ctx, &database.InstalledPackage{
			RegistryID: &registryID, PackageID: packageID, PackageType: "page", Version: "1.0.0", ContentHash: "h",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.InsertInstalledResource(ctx, &database.InstalledResource{
			InstalledPackageID: ip, ResourceType: resourceType, ResourceID: resourceID, InstalledContentHash: "h",
		}); err != nil {
			t.Fatal(err)
		}
	}
	tagged := page("tagged")
	otherTag := page("other tag")
	otherRegistry := page("other registry")
	page("made by hand")
	install(regA, "acme/login", "page", tagged)
	install(regA, "acme/notice", "page", otherTag)
	install(regB, "acme/login", "page", otherRegistry)
	// an email of a tagged package whose id is also the id of a page
	notAPage := page("not from a page resource")
	install(regA, "acme/mail", "email", notAPage)
	if err := reg.ReplaceRegistryPackageTags(ctx, &regA, []*database.RegistryPackageTag{
		{PackageID: "acme/login", Tag: "microsoft", Color: "blue"},
		{PackageID: "acme/login", Tag: "login"},
		{PackageID: "acme/notice", Tag: "hr"},
		{PackageID: "acme/mail", Tag: "microsoft"},
	}); err != nil {
		t.Fatal(err)
	}

	names := func(tag string) []string {
		res, err := pages.GetAll(ctx, nil, &PageOption{QueryArgs: &vo.QueryArgs{Tag: tag, OrderBy: "name"}})
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, p := range res.Rows {
			out = append(out, p.Name.MustGet().String())
		}
		return out
	}
	if got := names("microsoft"); len(got) != 1 || got[0] != "tagged" {
		t.Fatalf("tag microsoft: got %v, want [tagged]", got)
	}
	checkPlaceholders(t, lastQuery(t, captured))
	if got := names("hr"); len(got) != 1 || got[0] != "other tag" {
		t.Fatalf("tag hr: got %v, want [other tag]", got)
	}
	if got := names("no such tag"); len(got) != 0 {
		t.Fatalf("unknown tag: got %v, want none", got)
	}
	if got := names("' OR 1=1 --"); len(got) != 0 {
		t.Fatalf("a tag is a value, never SQL: got %v", got)
	}
	if got := names(""); len(got) != 5 {
		t.Fatalf("no tag: got %v, want every page", got)
	}

	// storing the tags again replaces the rows of that registry only
	if err := reg.ReplaceRegistryPackageTags(ctx, &regB, []*database.RegistryPackageTag{
		{PackageID: "acme/login", Tag: "microsoft"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := names("microsoft"); len(got) != 2 {
		t.Fatalf("tag microsoft in both registries: got %v, want 2 pages", got)
	}
	if err := reg.ReplaceRegistryPackageTags(ctx, &regA, nil); err != nil {
		t.Fatal(err)
	}
	if got := names("microsoft"); len(got) != 1 || got[0] != "other registry" {
		t.Fatalf("after clearing one registry: got %v, want [other registry]", got)
	}
}
