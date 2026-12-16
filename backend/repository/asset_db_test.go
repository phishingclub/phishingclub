package repository

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// list inserts an allow deny list with one IP range
func (f *assetServeFixture) list(name string, allowed bool, companyID *uuid.UUID) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	if err := f.db.Create(&database.AllowDeny{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: companyID,
		Name: name, Cidrs: "10.0.0.0/8", Allowed: allowed,
	}).Error; err != nil {
		f.t.Fatalf("insert list: %v", err)
	}
	return id
}

func (f *assetServeFixture) link(assetID uuid.UUID, listIDs ...uuid.UUID) {
	f.t.Helper()
	ids := []*uuid.UUID{}
	for i := range listIDs {
		ids = append(ids, &listIDs[i])
	}
	if err := f.repo.ReplaceAllowDeny(context.Background(), &assetID, ids); err != nil {
		f.t.Fatalf("link: %v", err)
	}
}

func (f *assetServeFixture) linkCount(where string, arg any) int64 {
	f.t.Helper()
	var n int64
	f.db.Model(&database.AssetAllowDeny{}).Where(where, arg).Count(&n)
	return n
}

// TestAssetServeFilterFlagDomain checks the domain lookup tells which rows
// have lists without changing the headers it returns
func TestAssetServeFilterFlagDomain(t *testing.T) {
	f := newAssetServeFixture(t)
	ctx := context.Background()
	a := f.domain("a.test", nil)
	plain := f.asset(&a, nil, "plain.txt", "")
	f.header(plain, "X-Plain", "p")
	filtered := f.asset(&a, nil, "secret.txt", "text/x-secret")
	f.header(filtered, "X-One", "1")
	f.header(filtered, "X-Two", "2")
	l1 := f.list("one", false, nil)
	l2 := f.list("two", false, nil)
	f.link(filtered, l1, l2)

	got, err := f.repo.GetServeSettingsForDomainAsset(ctx, &a, "plain.txt")
	if err != nil || got == nil || len(got.FilteredAssetIDs) != 0 || len(got.Headers) != 1 {
		t.Fatalf("plain = %+v, %v", got, err)
	}
	got, err = f.repo.GetServeSettingsForDomainAsset(ctx, &a, "secret.txt")
	if err != nil || got == nil {
		t.Fatalf("secret: %v", err)
	}
	if !slices.Equal(got.FilteredAssetIDs, []uuid.UUID{filtered}) {
		t.Fatalf("filtered ids = %v", got.FilteredAssetIDs)
	}
	// two lists must not double the header rows
	if len(got.Headers) != 2 || got.ContentType != "text/x-secret" {
		t.Fatalf("secret settings = %+v", got)
	}

	ids, err := f.repo.GetFilteredAssetIDsForDomainAsset(ctx, &a, "secret.txt")
	if err != nil || !slices.Equal(ids, []uuid.UUID{filtered}) {
		t.Fatalf("filtered only = %v, %v", ids, err)
	}
	ids, err = f.repo.GetFilteredAssetIDsForDomainAsset(ctx, &a, "plain.txt")
	if err != nil || len(ids) != 0 {
		t.Fatalf("filtered only plain = %v, %v", ids, err)
	}
	// path variants never match the stored row
	for _, p := range []string{"/secret.txt", "SECRET.txt", "./secret.txt", "x/../secret.txt"} {
		got, err := f.repo.GetServeSettingsForDomainAsset(ctx, &a, p)
		if err != nil || got != nil {
			t.Fatalf("variant %q = %+v, %v", p, got, err)
		}
	}
}

// TestAssetServeFilterFlagSharedCollision checks that the lists of every row
// stored for a shared file are returned, while the company row still gives
// the headers
func TestAssetServeFilterFlagSharedCollision(t *testing.T) {
	f := newAssetServeFixture(t)
	ctx := context.Background()
	companyID := f.company("ck1")
	companyAsset := f.asset(nil, &companyID, "doc.pdf", "application/x-company")
	f.header(companyAsset, "X-Company", "c")
	global := f.asset(nil, nil, "ck1/doc.pdf", "application/x-global")
	f.link(global, f.list("global deny", false, nil))

	got, err := f.repo.GetServeSettingsForSharedAsset(ctx, "ck1/doc.pdf")
	if err != nil || got == nil {
		t.Fatalf("lookup: %v", err)
	}
	if got.AssetID != companyAsset || got.ContentType != "application/x-company" {
		t.Fatalf("picked %v %q", got.AssetID, got.ContentType)
	}
	if !slices.Equal(got.FilteredAssetIDs, []uuid.UUID{global}) {
		t.Fatalf("filtered ids = %v, want global row", got.FilteredAssetIDs)
	}

	f.link(companyAsset, f.list("company deny", false, &companyID))
	got, err = f.repo.GetServeSettingsForSharedAsset(ctx, "ck1/doc.pdf")
	if err != nil || got == nil || len(got.FilteredAssetIDs) != 2 ||
		!slices.Contains(got.FilteredAssetIDs, global) || !slices.Contains(got.FilteredAssetIDs, companyAsset) {
		t.Fatalf("both filtered = %+v, %v", got, err)
	}
	ids, err := f.repo.GetFilteredAssetIDsForSharedAsset(ctx, "ck1/doc.pdf")
	if err != nil || len(ids) != 2 {
		t.Fatalf("filtered only = %v, %v", ids, err)
	}
	lists, err := f.repo.GetAllowDenyByAssetIDs(ctx, ids)
	if err != nil || len(lists[global]) != 1 || len(lists[companyAsset]) != 1 {
		t.Fatalf("lists = %v, %v", lists, err)
	}
	if lists[global][0].Name.MustGet().String() != "global deny" {
		t.Fatalf("lists mixed between assets: %v", lists)
	}
	// a global row at another path is not part of the file
	ids, err = f.repo.GetFilteredAssetIDsForSharedAsset(ctx, "doc.pdf")
	if err != nil || len(ids) != 0 {
		t.Fatalf("other path = %v, %v", ids, err)
	}
}

// TestAssetAllowDenyLinks checks replacing, removing and deleting links
func TestAssetAllowDenyLinks(t *testing.T) {
	f := newAssetServeFixture(t)
	ctx := context.Background()
	one := f.asset(nil, nil, "one.txt", "")
	two := f.asset(nil, nil, "two.txt", "")
	l1 := f.list("l1", true, nil)
	l2 := f.list("l2", true, nil)
	l3 := f.list("l3", true, nil)

	f.link(one, l1, l2)
	f.link(two, l2)
	lists, err := f.repo.GetAllowDenyByAssetID(ctx, &one)
	if err != nil || len(lists) != 2 {
		t.Fatalf("one lists = %v, %v", lists, err)
	}
	// replacing sets exactly the new lists
	f.link(one, l3)
	lists, _ = f.repo.GetAllowDenyByAssetID(ctx, &one)
	if len(lists) != 1 || lists[0].ID.MustGet() != l3 {
		t.Fatalf("replaced lists = %v", lists)
	}
	// the same pair can not be stored twice
	if err := f.db.Create(&database.AssetAllowDeny{AssetID: &one, AllowDenyID: &l3}).Error; err == nil {
		t.Fatalf("duplicate link was stored")
	}
	// an empty replace removes all lists
	f.link(one)
	lists, err = f.repo.GetAllowDenyByAssetID(ctx, &one)
	if err != nil || len(lists) != 0 || lists == nil {
		t.Fatalf("cleared lists = %v, %v", lists, err)
	}

	// removing a list removes it from every asset
	f.link(one, l2)
	if err := f.repo.RemoveAllowDenyByAllowDenyID(ctx, &l2); err != nil {
		t.Fatalf("remove list: %v", err)
	}
	if n := f.linkCount("allow_deny_id = ?", l2); n != 0 {
		t.Fatalf("links left for removed list: %d", n)
	}

	// deleting an asset removes its links and keeps the others
	f.link(one, l1)
	f.link(two, l1)
	if err := f.repo.DeleteByID(ctx, &one); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := f.linkCount("asset_id = ?", one); n != 0 {
		t.Fatalf("links left for deleted asset: %d", n)
	}
	if n := f.linkCount("asset_id = ?", two); n != 1 {
		t.Fatalf("links of other asset = %d", n)
	}
}

// TestAssetListHasAllowDeny checks the asset listings mark the assets that
// have allow deny lists and leave the others unmarked
func TestAssetListHasAllowDeny(t *testing.T) {
	f := newAssetServeFixture(t)
	ctx := context.Background()
	c := f.company("acme")
	d := f.domain("a.test", &c)
	domainPlain := f.asset(&d, &c, "plain.txt", "")
	domainFiltered := f.asset(&d, &c, "secret.txt", "")
	globalPlain := f.asset(nil, nil, "g-plain.txt", "")
	globalFiltered := f.asset(nil, nil, "g-secret.txt", "")
	companyFiltered := f.asset(nil, &c, "c-secret.txt", "")
	l1 := f.list("one", true, nil)
	l2 := f.list("two", true, nil)
	// two lists on one asset must not list the asset twice
	f.link(domainFiltered, l1, l2)
	f.link(globalFiltered, l1)
	f.link(companyFiltered, l2)

	want := map[uuid.UUID]bool{
		domainPlain: false, domainFiltered: true,
		globalPlain: false, globalFiltered: true,
		companyFiltered: true,
	}
	check := func(name string, rows int) func(res []*model.Asset, err error) {
		return func(res []*model.Asset, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if len(res) != rows {
				t.Fatalf("%s: got %d rows, want %d", name, len(res), rows)
			}
			for _, a := range res {
				id := a.ID.MustGet()
				if a.HasAllowDeny != want[id] {
					t.Fatalf("%s: asset %s HasAllowDeny = %v", name, a.Path.MustGet().String(), a.HasAllowDeny)
				}
			}
		}
	}
	rows := func(r *model.Result[model.Asset], err error) ([]*model.Asset, error) {
		if err != nil {
			return nil, err
		}
		return r.Rows, nil
	}
	check("domain", 2)(rows(f.repo.GetAllByDomainAndContext(ctx, &d, &c, nil)))
	// without a domain the listing is refused, it is never an unfiltered list
	if _, err := f.repo.GetAllByDomainAndContext(ctx, nil, &c, nil); err == nil {
		t.Fatal("a listing without a domain id must fail")
	}
	check("global", 2)(rows(f.repo.GetAllByGlobalContext(ctx, nil)))
	check("company", 1)(rows(f.repo.GetAllByCompanyContext(ctx, &c, nil)))
}

type assetServeFixture struct {
	t    *testing.T
	db   *gorm.DB
	repo *Asset
	now  time.Time
}

func newAssetServeFixture(t *testing.T) *assetServeFixture {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "assetserve.db") + "?_foreign_keys=ON&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Company{},
		&database.Domain{},
		&database.Asset{},
		&database.AssetHeader{},
		&database.AllowDeny{},
		&database.AssetAllowDeny{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &assetServeFixture{t: t, db: db, repo: &Asset{DB: db}, now: time.Now()}
}

func (f *assetServeFixture) company(key string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	if err := f.db.Create(&database.Company{
		ID: id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "company " + key, AssetsKey: key,
	}).Error; err != nil {
		f.t.Fatalf("insert company: %v", err)
	}
	return id
}

func (f *assetServeFixture) domain(name string, companyID *uuid.UUID) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	if err := f.db.Create(&database.Domain{
		ID: id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: name, CompanyID: companyID,
	}).Error; err != nil {
		f.t.Fatalf("insert domain: %v", err)
	}
	return id
}

// asset inserts an asset row. Each row is created a little later than the
// one before so the order between rows is fixed.
func (f *assetServeFixture) asset(domainID, companyID *uuid.UUID, path, contentType string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.now = f.now.Add(time.Millisecond)
	created := f.now
	if err := f.db.Create(&database.Asset{
		ID: &id, CreatedAt: &created, UpdatedAt: &created,
		DomainID: domainID, CompanyID: companyID,
		Name: path, Path: path, ContentType: contentType,
	}).Error; err != nil {
		f.t.Fatalf("insert asset: %v", err)
	}
	return id
}

func (f *assetServeFixture) header(assetID uuid.UUID, key, value string) {
	f.t.Helper()
	id := uuid.New()
	f.now = f.now.Add(time.Millisecond)
	created := f.now
	if err := f.db.Create(&database.AssetHeader{
		ID: &id, CreatedAt: &created, UpdatedAt: &created,
		AssetID: &assetID, Key: key, Value: value,
	}).Error; err != nil {
		f.t.Fatalf("insert header: %v", err)
	}
}

// TestAssetServeSettingsDomainLookup checks that a domain request maps only to
// the asset of that domain at the exact path
func TestAssetServeSettingsDomainLookup(t *testing.T) {
	f := newAssetServeFixture(t)
	ctx := context.Background()
	companyID := f.company("ck1")
	a := f.domain("a.test", nil)
	b := f.domain("b.test", &companyID)
	onA := f.asset(&a, nil, "img/logo.png", "image/x-a")
	f.header(onA, "X-First", "1")
	f.header(onA, "Set-Cookie", "a=1")
	f.header(onA, "Set-Cookie", "b=2")
	onB := f.asset(&b, &companyID, "img/logo.png", "image/x-b")
	f.header(onB, "X-B", "b")
	// a shared asset at the same path must never apply to a domain asset
	f.asset(nil, nil, "img/logo.png", "image/x-shared")

	got, err := f.repo.GetServeSettingsForDomainAsset(ctx, &a, "img/logo.png")
	if err != nil || got == nil {
		t.Fatalf("lookup a: %v %v", got, err)
	}
	if got.AssetID != onA || got.ContentType != "image/x-a" {
		t.Fatalf("lookup a picked %v %q", got.AssetID, got.ContentType)
	}
	if len(got.Headers) != 3 ||
		got.Headers[0].Key != "X-First" ||
		got.Headers[1].Value != "a=1" ||
		got.Headers[2].Value != "b=2" {
		t.Fatalf("headers of a = %+v", got.Headers)
	}

	got, err = f.repo.GetServeSettingsForDomainAsset(ctx, &b, "img/logo.png")
	if err != nil || got == nil || got.AssetID != onB || len(got.Headers) != 1 {
		t.Fatalf("lookup b = %+v, %v", got, err)
	}

	// other path, other case, and a path with a leading slash do not match
	for _, p := range []string{"img/other.png", "IMG/logo.png", "/img/logo.png", "logo.png"} {
		got, err = f.repo.GetServeSettingsForDomainAsset(ctx, &a, p)
		if err != nil || got != nil {
			t.Fatalf("lookup %q = %+v, %v, want nothing", p, got, err)
		}
	}

	// an asset with no headers still gives its content type
	plain := f.asset(&a, nil, "plain.txt", "")
	got, err = f.repo.GetServeSettingsForDomainAsset(ctx, &a, "plain.txt")
	if err != nil || got == nil || got.AssetID != plain || got.ContentType != "" || len(got.Headers) != 0 {
		t.Fatalf("lookup plain = %+v, %v", got, err)
	}
}

// TestAssetServeSettingsSharedLookup checks how a path in the shared folder
// maps to global assets and company folder assets
func TestAssetServeSettingsSharedLookup(t *testing.T) {
	f := newAssetServeFixture(t)
	ctx := context.Background()
	companyID := f.company("ck1")
	f.company("ck2")
	a := f.domain("a.test", nil)

	global := f.asset(nil, nil, "css/site.css", "text/x-global")
	f.header(global, "X-Global", "g")
	// company folder asset, stored without the folder name
	companyAsset := f.asset(nil, &companyID, "doc.pdf", "application/x-company")
	f.header(companyAsset, "X-Company", "c")
	// a global asset at the same path as the company asset name
	rootDoc := f.asset(nil, nil, "doc.pdf", "application/x-root")
	// a domain asset at the shared path must not be used for shared files
	f.asset(&a, nil, "css/site.css", "text/x-domain")

	tests := []struct {
		path string
		want *uuid.UUID
		ct   string
	}{
		{"css/site.css", &global, "text/x-global"},
		{"ck1/doc.pdf", &companyAsset, "application/x-company"},
		{"doc.pdf", &rootDoc, "application/x-root"},
		// the company folder of another company has no such asset
		{"ck2/doc.pdf", nil, ""},
		// an unknown folder name is not a company folder
		{"nope/doc.pdf", nil, ""},
		{"ck1/missing.pdf", nil, ""},
	}
	for _, tt := range tests {
		got, err := f.repo.GetServeSettingsForSharedAsset(ctx, tt.path)
		if err != nil {
			t.Fatalf("lookup %q: %v", tt.path, err)
		}
		if tt.want == nil {
			if got != nil {
				t.Fatalf("lookup %q = %+v, want nothing", tt.path, got)
			}
			continue
		}
		if got == nil || got.AssetID != *tt.want || got.ContentType != tt.ct {
			t.Fatalf("lookup %q = %+v, want %v %q", tt.path, got, *tt.want, tt.ct)
		}
	}

	// a global asset stored under a company folder name points at the same
	// file as the company asset, the company asset is used
	f.asset(nil, nil, "ck1/doc.pdf", "application/x-collide")
	got, err := f.repo.GetServeSettingsForSharedAsset(ctx, "ck1/doc.pdf")
	if err != nil || got == nil || got.AssetID != companyAsset {
		t.Fatalf("collision lookup = %+v, %v", got, err)
	}
	if len(got.Headers) != 1 || got.Headers[0].Key != "X-Company" {
		t.Fatalf("collision headers = %+v", got.Headers)
	}
}

// TestAssetHeaderRemoveScopedToAsset checks a header can only be removed
// through the asset it belongs to, and that deleting an asset removes its
// headers
func TestAssetHeaderRemoveScopedToAsset(t *testing.T) {
	f := newAssetServeFixture(t)
	ctx := context.Background()
	one := f.asset(nil, nil, "one.txt", "")
	two := f.asset(nil, nil, "two.txt", "")
	f.header(one, "X-One", "1")
	headers, err := f.repo.GetHeadersByAssetID(ctx, &one)
	if err != nil || len(headers) != 1 {
		t.Fatalf("headers = %v, %v", headers, err)
	}
	headerID := headers[0].ID
	if err := f.repo.RemoveHeader(ctx, &two, &headerID); err != gorm.ErrRecordNotFound {
		t.Fatalf("remove through other asset err = %v, want not found", err)
	}
	if headers, _ := f.repo.GetHeadersByAssetID(ctx, &one); len(headers) != 1 {
		t.Fatalf("header was removed through another asset")
	}
	if err := f.repo.RemoveHeader(ctx, &one, &headerID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	f.header(two, "X-Two", "2")
	if err := f.repo.DeleteByID(ctx, &two); err != nil {
		t.Fatalf("delete asset: %v", err)
	}
	var n int64
	f.db.Model(&database.AssetHeader{}).Where("asset_id = ?", two).Count(&n)
	if n != 0 {
		t.Fatalf("headers left after asset delete: %d", n)
	}
}

// TestAssetDeleteWhileReplaceOpen deletes an asset while a replace of its
// lists is open: the delete waits and removes the asset with every link
func TestAssetDeleteWhileReplaceOpen(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newWriteLockDB(t)
	ctx := context.Background()
	assetID := ptrUUID()
	if err := db.Create(&database.Asset{ID: assetID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "a", Path: "a.png"}).Error; err != nil {
		t.Fatalf("asset: %v", err)
	}
	list := addAllowDeny(t, db)
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Asset{DB: tx}).ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{list})
	}, func() error {
		return (&Asset{DB: db}).DeleteByID(ctx, assetID)
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := countWhere(t, db, &database.Asset{}, "id", assetID); n != 0 {
		t.Fatalf("asset left: %d", n)
	}
	if n := countWhere(t, db, &database.AssetAllowDeny{}, "asset_id", assetID); n != 0 {
		t.Fatalf("links left: %d", n)
	}
}

func assetLists(t *testing.T, db *gorm.DB, assetID *uuid.UUID) []string {
	t.Helper()
	var ids []string
	if err := db.Model(&database.AssetAllowDeny{}).Where("asset_id = ?", assetID).Pluck("allow_deny_id", &ids).Error; err != nil {
		t.Fatalf("lists: %v", err)
	}
	sort.Strings(ids)
	return ids
}

// TestAssetReplaceAllowDenyConcurrent replaces the lists of an asset while
// another replace of the same asset is open: the later one wins as a whole,
// no union of both and no duplicate key
func TestAssetReplaceAllowDenyConcurrent(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newWriteLockDB(t)
	ctx := context.Background()
	repo := &Asset{DB: db}
	assetID := ptrUUID()
	if err := db.Create(&database.Asset{ID: assetID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "a", Path: "a.png"}).Error; err != nil {
		t.Fatalf("asset: %v", err)
	}
	old, first, shared, second := addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db)
	if err := repo.ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{old}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		// the first replace, as ReplaceAllowDeny runs it, not committed yet
		return (&Asset{DB: tx}).ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{first, shared})
	}, func() error {
		return repo.ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{shared, second})
	})
	if err != nil {
		t.Fatalf("second replace: %v", err)
	}
	if got, want := assetLists(t, db, assetID), sortedIDs(shared, second); !equalStrings(got, want) {
		t.Fatalf("lists %v, want %v", got, want)
	}
}

// TestAssetReplaceHeadersConcurrent is the same for the headers of an asset,
// which have no unique index, so both sets would be kept
func TestAssetReplaceHeadersConcurrent(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newWriteLockDB(t)
	ctx := context.Background()
	repo := &Asset{DB: db}
	assetID := ptrUUID()
	if err := db.Create(&database.Asset{ID: assetID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "a", Path: "a.png"}).Error; err != nil {
		t.Fatalf("asset: %v", err)
	}
	header := func(key string) *model.AssetHeader {
		return &model.AssetHeader{
			Key:   nullable.NewNullableWithValue(*vo.NewString127Must(key)),
			Value: nullable.NewNullableWithValue(*vo.NewString2048Must("v")),
		}
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Asset{DB: tx}).ReplaceHeaders(ctx, assetID, []*model.AssetHeader{header("X-First")})
	}, func() error {
		return repo.ReplaceHeaders(ctx, assetID, []*model.AssetHeader{header("X-Second")})
	})
	if err != nil {
		t.Fatalf("second replace: %v", err)
	}
	var keys []string
	if err := db.Model(&database.AssetHeader{}).Where("asset_id = ?", assetID).Pluck("key", &keys).Error; err != nil {
		t.Fatalf("headers: %v", err)
	}
	if len(keys) != 1 || keys[0] != "X-Second" {
		t.Fatalf("headers %v, want [X-Second]", keys)
	}
}
