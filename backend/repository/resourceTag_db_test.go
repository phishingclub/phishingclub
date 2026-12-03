package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/vo"
)

// TestResourceTags checks the tags an admin gives an entity: the list filter
// finds the entity by them next to the tags of its package, inside the company
// scope of the list, and the tag names of a list leave out other companies,
// other resource types and deleted entities.
func TestResourceTags(t *testing.T) {
	db, captured := newBuilderDB(t,
		&database.Page{}, &database.Company{}, &database.InstalledPackage{},
		&database.InstalledResource{}, &database.RegistryPackageTag{}, &database.ResourceTag{}, &database.TagColor{},
	)
	ctx := context.Background()
	tags := &ResourceTag{DB: db}
	reg := &Registry{DB: db}
	pages := &Page{DB: db}
	companyA, companyB := uuid.New(), uuid.New()

	page := func(name string, companyID *uuid.UUID) *uuid.UUID {
		id := uuid.New()
		row := &database.Page{ID: &id, CreatedAt: now(), UpdatedAt: now(), Name: name, Content: "x", CompanyID: companyID}
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		return &id
	}
	set := func(resourceType string, id *uuid.UUID, names ...string) {
		t.Helper()
		if err := tags.Replace(ctx, resourceType, id, names); err != nil {
			t.Fatal(err)
		}
	}
	global := page("global", nil)
	inA := page("in a", &companyA)
	inB := page("in b", &companyB)
	installed := page("installed", nil)
	gone := uuid.New()
	set(TagResourcePage, global, "hr", "finance")
	set(TagResourcePage, inA, "hr")
	set(TagResourcePage, inB, "hr", "only-b")
	set(TagResourcePage, &gone, "deleted")
	// an email with the id of a page does not tag the page
	set(TagResourceEmail, inA, "mail-only")
	regID := uuid.New()
	ip, err := reg.InsertInstalledPackage(ctx, &database.InstalledPackage{
		RegistryID: &regID, PackageID: "acme/login", PackageType: "page", Version: "1.0.0", ContentHash: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.InsertInstalledResource(ctx, &database.InstalledResource{
		InstalledPackageID: ip, ResourceType: "page", ResourceID: installed, InstalledContentHash: "h",
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.ReplaceRegistryPackageTags(ctx, &regID, []*database.RegistryPackageTag{
		{PackageID: "acme/login", Tag: "hr"},
	}); err != nil {
		t.Fatal(err)
	}

	list := func(tag string, companyID *uuid.UUID) string {
		t.Helper()
		res, err := pages.GetAll(ctx, companyID, &PageOption{QueryArgs: &vo.QueryArgs{Tag: tag, OrderBy: "name"}})
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, p := range res.Rows {
			out = append(out, p.Name.MustGet().String())
		}
		return strings.Join(out, ",")
	}
	if got := list("hr", &companyA); got != "global,in a,installed" {
		t.Fatalf("tag hr in company a: got %q", got)
	}
	checkPlaceholders(t, lastQuery(t, captured))
	if got := list("hr", nil); got != "global,installed" {
		t.Fatalf("tag hr without a company: got %q", got)
	}
	if got := list("only-b", &companyA); got != "" {
		t.Fatalf("a tag of another company must list nothing: got %q", got)
	}
	if got := list("mail-only", &companyA); got != "" {
		t.Fatalf("a tag of an email must not list a page: got %q", got)
	}
	res, err := pages.GetAllByCompanyID(ctx, &companyB, &PageOption{QueryArgs: &vo.QueryArgs{Tag: "hr"}})
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("tag hr of company b only: got %d rows, err %v", len(res.Rows), err)
	}

	names := func(companyID *uuid.UUID) string {
		t.Helper()
		got, err := tags.Names(ctx, TagResourcePage, companyID, 10)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, ",")
	}
	if got := names(&companyA); got != "finance,hr" {
		t.Fatalf("names in company a: got %q", got)
	}
	if got := names(&companyB); got != "finance,hr,only-b" {
		t.Fatalf("names in company b: got %q", got)
	}
	if got, _ := tags.Names(ctx, TagResourcePage, &companyB, 2); len(got) != 2 {
		t.Fatalf("names are capped: got %v", got)
	}
	if got, _ := tags.Names(ctx, "users", nil, 10); len(got) != 0 {
		t.Fatalf("an unknown type has no names: got %v", got)
	}

	// replacing changes one entity of one type only
	set(TagResourcePage, inA, "new")
	rows, err := tags.GetByResources(ctx, TagResourcePage, []*uuid.UUID{inA, global})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, r := range rows {
		got = append(got, r.Tag)
	}
	if strings.Join(got, ",") != "finance,hr,new" {
		t.Fatalf("tags after replace: got %v", got)
	}
	if rows, _ := tags.GetByResources(ctx, TagResourceEmail, []*uuid.UUID{inA}); len(rows) != 1 {
		t.Fatalf("the email tags must be untouched: got %d", len(rows))
	}
	set(TagResourcePage, inA)
	if rows, _ := tags.GetByResources(ctx, TagResourcePage, []*uuid.UUID{inA}); len(rows) != 0 {
		t.Fatalf("an empty set clears the tags: got %d", len(rows))
	}
	// a tag has one color, a new one replaces it and an empty one removes it
	for _, c := range []string{"blue", "#1a2b3c"} {
		if err := tags.SetColor(ctx, "hr", c); err != nil {
			t.Fatal(err)
		}
	}
	if err := tags.SetColor(ctx, "finance", "red"); err != nil {
		t.Fatal(err)
	}
	if colors, _ := tags.GetColors(ctx, 10); len(colors) != 2 || colors[1].Tag != "hr" || colors[1].Color != "#1a2b3c" {
		t.Fatalf("colors: got %d rows", len(colors))
	}
	if err := tags.SetColor(ctx, "hr", ""); err != nil {
		t.Fatal(err)
	}
	if colors, _ := tags.GetColors(ctx, 10); len(colors) != 1 || colors[0].Tag != "finance" {
		t.Fatalf("colors after removing one: got %d rows", len(colors))
	}

	// deleting an entity deletes its tags and no others
	set(TagResourcePage, inB, "hr", "only-b")
	if err := pages.DeleteByID(ctx, inB); err != nil {
		t.Fatal(err)
	}
	var left []database.ResourceTag
	if err := db.Find(&left).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range left {
		if row.ResourceID.String() == inB.String() {
			t.Fatalf("tag %q of the deleted page is left", row.Tag)
		}
	}
	if rows, _ := tags.GetByResources(ctx, TagResourcePage, []*uuid.UUID{global}); len(rows) != 2 {
		t.Fatalf("the tags of another page must stay: got %d", len(rows))
	}
	if ok, _ := tags.Exists(ctx, TagResourcePage, global); !ok {
		t.Fatal("an existing page must exist")
	}
	if ok, _ := tags.Exists(ctx, TagResourcePage, &gone); ok {
		t.Fatal("a missing page must not exist")
	}
	if ok, _ := tags.Exists(ctx, "users", global); ok {
		t.Fatal("an unknown type has no entities")
	}
}
