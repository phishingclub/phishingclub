package repository

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TestRepeatOffenderWindowBoundary checks the repeat offender window starts at
// the given time, not at the start of its day. created_at is RFC3339 text, an
// event an hour before the window on the same day is outside it.
func TestRepeatOffenderWindowBoundary(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	clickID := ptrUUID()
	prev := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED]
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = clickID
	t.Cleanup(func() { cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = prev })
	since := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	inside, outside := ptrUUID(), ptrUUID()
	email := func(s string) *string { return &s }
	for id, address := range map[*uuid.UUID]string{inside: "in@example.com", outside: "out@example.com"} {
		if err := db.Create(&database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: email(address)}).Error; err != nil {
			t.Fatalf("recipient: %v", err)
		}
	}
	click := func(person *uuid.UUID, at time.Time) {
		camp := ptrUUID()
		if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + camp.String()}).Error; err != nil {
			t.Fatalf("campaign: %v", err)
		}
		id := ptrUUID()
		if err := db.Create(&database.CampaignEvent{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), CampaignID: camp, RecipientID: person, EventID: clickID}).Error; err != nil {
			t.Fatalf("event: %v", err)
		}
		// stored the way the app stores it
		db.Model(&database.CampaignEvent{}).Where("id = ?", id).Update("created_at", utils.RFC3339UTC(at))
	}
	click(inside, since.Add(time.Hour))
	click(inside, since.Add(2*time.Hour))
	click(outside, since.Add(time.Hour))
	click(outside, since.Add(-time.Hour))

	r := &Recipient{DB: db}
	var ids []string
	if err := r.repeatOffenderIDs(since).WithContext(ctx).Scan(&ids).Error; err != nil {
		t.Fatalf("repeat offenders: %v", err)
	}
	if len(ids) != 1 || ids[0] != inside.String() {
		t.Fatalf("repeat offenders %v, want only %s", ids, inside)
	}
	count := func(person *uuid.UUID) int64 {
		var n int64
		if err := db.Table(database.RECIPIENT_TABLE).
			Select("(?)", r.repeatOffenderCampaignCount(since)).
			Where("id = ?", person).Scan(&n).Error; err != nil {
			t.Fatalf("campaign count: %v", err)
		}
		return n
	}
	if got := count(inside); got != 2 {
		t.Fatalf("inside: %d campaigns, want 2", got)
	}
	if got := count(outside); got != 1 {
		t.Fatalf("outside: %d campaigns, want 1", got)
	}
}

// newOrphanedDB opens a test db with the tables the orphaned recipient read
// uses
func newOrphanedDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "orphaned.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Recipient{}, &database.RecipientGroup{}, &database.RecipientGroupRecipient{}); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestGetOrphanedSort checks the sort of the orphaned recipients on both
// engines: by the stored text in byte order, the nulls where sqlite puts
// them, and a column off the allowlist refused
func TestGetOrphanedSort(t *testing.T) {
	db := newOrphanedDB(t)
	now := time.Now().UTC()
	for _, name := range []string{"bob", "Bob", "alice", "Zed"} {
		id := uuid.New()
		email := name + "-" + id.String() + "@corp.com"
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email, FirstName: name}).Error; err != nil {
			t.Fatal(err)
		}
	}
	repo := &Recipient{DB: db}
	names := func(desc bool) []string {
		res, err := repo.GetOrphaned(context.Background(), nil, &RecipientOption{
			QueryArgs: &vo.QueryArgs{OrderBy: ColumnRef(database.RECIPIENT_TABLE, "first_name"), Desc: desc, Limit: 10},
		})
		if err != nil {
			t.Fatalf("orphaned: %v", err)
		}
		out := []string{}
		for _, r := range res.Rows {
			out = append(out, r.FirstName.MustGet().String())
		}
		return out
	}
	if got, want := names(false), []string{"Bob", "Zed", "alice", "bob"}; !reflect.DeepEqual(got, want) {
		t.Errorf("asc %v, want %v", got, want)
	}
	if got, want := names(true), []string{"bob", "alice", "Zed", "Bob"}; !reflect.DeepEqual(got, want) {
		t.Errorf("desc %v, want %v", got, want)
	}
	_, err := repo.GetOrphaned(context.Background(), nil, &RecipientOption{
		QueryArgs: &vo.QueryArgs{OrderBy: "first_name; DROP TABLE recipients"},
	})
	if err == nil {
		t.Fatalf("a sort off the allowlist must be refused")
	}
}

// TestGetRandomByCompanyID checks the random pick on both engines: only
// recipients of the company, or of no company, are picked, the excluded one
// never is, every one of them is picked over many calls, and a company
// without recipients gives an error
func TestGetRandomByCompanyID(t *testing.T) {
	db := newProgramTestDB(t)
	repo := &Recipient{DB: db}
	ctx := context.Background()
	now := time.Now().UTC()
	companyA, companyB := ptrUUID(), ptrUUID()
	byCompany := map[*uuid.UUID][]uuid.UUID{}
	// interleaved, so the rows of one company are spread over the table
	for i := 0; i < 12; i++ {
		var company *uuid.UUID
		switch i % 3 {
		case 0:
			company = companyA
		case 1:
			company = companyB
		}
		id := uuid.New()
		email := id.String() + "@example.com"
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email, CompanyID: company}).Error; err != nil {
			t.Fatalf("recipient: %v", err)
		}
		byCompany[company] = append(byCompany[company], id)
	}
	for _, company := range []*uuid.UUID{companyA, companyB, nil} {
		want := byCompany[company]
		excluded := want[0]
		seen := map[uuid.UUID]int{}
		for i := 0; i < 300; i++ {
			r, err := repo.GetRandomByCompanyID(ctx, company, &excluded)
			if err != nil {
				t.Fatalf("pick: %v", err)
			}
			seen[r.ID.MustGet()]++
		}
		if seen[excluded] != 0 {
			t.Fatal("the excluded recipient was picked")
		}
		for _, id := range want[1:] {
			if seen[id] == 0 {
				t.Fatalf("recipient %s of the company never picked: %v", id, seen)
			}
		}
		if len(seen) != len(want)-1 {
			t.Fatalf("picked %d recipients, want %d of the company", len(seen), len(want)-1)
		}
	}
	if _, err := repo.GetRandomByCompanyID(ctx, ptrUUID(), nil); err == nil {
		t.Fatal("a company without recipients must give an error")
	}
}

// TestRepeatOffenderCountsProgramSends checks that clicks in the hidden
// campaigns of a non anonymous program count toward a repeat offender like
// campaign clicks, that an anonymous program, a test campaign and clicks older
// than the window are left out, and that plain campaigns count as before. The
// per recipient stats behind the recipient page tiles count campaigns only.
func TestRepeatOffenderCountsProgramSends(t *testing.T) {
	db := newProgramTestDB(t)
	if err := db.AutoMigrate(&database.Recipient{}, &database.Option{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	if err := db.Create(&database.Option{ID: ptrUUID(), Key: data.OptionKeyRepeatOffenderMonths, Value: "12"}).Error; err != nil {
		t.Fatalf("create option: %v", err)
	}
	clickID := ptrUUID()
	prev := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED]
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = clickID
	t.Cleanup(func() { cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = prev })

	people := map[string]*uuid.UUID{}
	for _, name := range []string{"alice", "bob", "carol", "dave", "erin", "frank", "gina"} {
		id := ptrUUID()
		email := name + "@example.com"
		if err := db.Create(&database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: &email}).Error; err != nil {
			t.Fatalf("create recipient: %v", err)
		}
		people[name] = id
	}
	plain := func(isTest bool) *uuid.UUID {
		id := ptrUUID()
		if err := db.Create(&database.Campaign{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "plain " + id.String(), IsTest: isTest}).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
		return id
	}
	programID := createProgram(t, db, "p", nil)
	anonProgramID := createProgram(t, db, "anon", nil)
	if err := db.Model(&database.Program{}).Where("id = ?", anonProgramID).Update("is_anonymous", true).Error; err != nil {
		t.Fatalf("set anonymous: %v", err)
	}
	hidden := func(program *uuid.UUID) *uuid.UUID {
		id := ptrUUID()
		createHiddenCampaign(t, db, id, program)
		return id
	}

	// alice: two plain campaigns, bob: two program sends, carol: plain and
	// program, dave: two anonymous program sends, erin: two clicks in one
	// campaign, frank: two test campaigns, gina: one recent and one old click
	for i := 0; i < 2; i++ {
		addEvent(t, db, plain(false), people["alice"], nil, clickID)
		addEvent(t, db, hidden(programID), people["bob"], nil, clickID)
		addEvent(t, db, hidden(anonProgramID), people["dave"], nil, clickID)
		addEvent(t, db, plain(true), people["frank"], nil, clickID)
	}
	addEvent(t, db, plain(false), people["carol"], nil, clickID)
	addEvent(t, db, hidden(programID), people["carol"], nil, clickID)
	same := plain(false)
	addEvent(t, db, same, people["erin"], nil, clickID)
	addEvent(t, db, same, people["erin"], nil, clickID)
	addEvent(t, db, plain(false), people["gina"], nil, clickID)
	oldCampaign := plain(false)
	addEvent(t, db, oldCampaign, people["gina"], nil, clickID)
	old := time.Now().AddDate(-2, 0, 0)
	if err := db.Model(&database.CampaignEvent{}).Where("campaign_id = ?", oldCampaign).Update("created_at", old).Error; err != nil {
		t.Fatalf("age event: %v", err)
	}

	want := map[string]bool{"alice": true, "bob": true, "carol": true}
	repo := &Recipient{DB: db, OptionRepository: &Option{DB: db}}
	count, err := repo.GetRepeatOffenderCount(ctx, nil)
	if err != nil || count != int64(len(want)) {
		t.Fatalf("expected %d repeat offenders, got %d (%v)", len(want), count, err)
	}
	all, err := repo.GetAll(ctx, nil, &RecipientOption{})
	if err != nil {
		t.Fatalf("get all: %v", err)
	}
	if len(all.Rows) != len(people) {
		t.Fatalf("expected %d rows, got %d", len(people), len(all.Rows))
	}
	for name, id := range people {
		for _, r := range all.Rows {
			if r.ID.MustGet() == *id && r.IsRepeatOffender != want[name] {
				t.Fatalf("%s: repeat offender %v, want %v", name, r.IsRepeatOffender, want[name])
			}
		}
	}
	// the per recipient stats leave program sends out: bob has only program
	// clicks and carol one campaign click
	for name, wantClicks := range map[string]int64{"alice": 1, "bob": 0, "carol": 0, "dave": 0, "frank": 0} {
		stats, err := repo.GetStatsByID(ctx, people[name])
		if err != nil {
			t.Fatalf("stats %s: %v", name, err)
		}
		if stats.RepeatLinkClicks != wantClicks {
			t.Fatalf("%s: repeat link clicks %d, want %d", name, stats.RepeatLinkClicks, wantClicks)
		}
	}
	// repeat submissions follow the same rule
	submitID := ptrUUID()
	prevSubmit := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA]
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA] = submitID
	t.Cleanup(func() { cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA] = prevSubmit })
	for i := 0; i < 2; i++ {
		addEvent(t, db, plain(false), people["alice"], nil, submitID)
		addEvent(t, db, hidden(programID), people["bob"], nil, submitID)
	}
	for name, wantSubmits := range map[string]int64{"alice": 1, "bob": 0} {
		stats, err := repo.GetStatsByID(ctx, people[name])
		if err != nil {
			t.Fatalf("stats %s: %v", name, err)
		}
		if stats.RepeatSubmissions != wantSubmits {
			t.Fatalf("%s: repeat submissions %d, want %d", name, stats.RepeatSubmissions, wantSubmits)
		}
	}
	// sorting on the computed column still works
	sorted, err := repo.GetAll(ctx, nil, &RecipientOption{QueryArgs: &vo.QueryArgs{OrderBy: "is_repeat_offender", Desc: true}})
	if err != nil || len(sorted.Rows) == 0 || !sorted.Rows[0].IsRepeatOffender {
		t.Fatalf("sort on is_repeat_offender: %v", err)
	}
}

// TestRepeatOffenderCountScope checks the dashboard scope: a company counts
// only its own recipients, no company counts every company and the unowned
// recipients
func TestRepeatOffenderCountScope(t *testing.T) {
	db := newProgramTestDB(t)
	if err := db.AutoMigrate(&database.Recipient{}, &database.Option{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	if err := db.Create(&database.Option{ID: ptrUUID(), Key: data.OptionKeyRepeatOffenderMonths, Value: "12"}).Error; err != nil {
		t.Fatalf("create option: %v", err)
	}
	clickID := ptrUUID()
	prev := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED]
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = clickID
	t.Cleanup(func() { cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = prev })

	companyA := ptrUUID()
	companyB := ptrUUID()
	offender := func(name string, companyID *uuid.UUID) {
		id := ptrUUID()
		email := name + "@example.com"
		if err := db.Create(&database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: &email, CompanyID: companyID}).Error; err != nil {
			t.Fatalf("create recipient: %v", err)
		}
		for i := 0; i < 2; i++ {
			campaignID := ptrUUID()
			if err := db.Create(&database.Campaign{ID: campaignID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + campaignID.String()}).Error; err != nil {
				t.Fatalf("create campaign: %v", err)
			}
			addEvent(t, db, campaignID, id, nil, clickID)
		}
	}
	offender("a1", companyA)
	offender("b1", companyB)
	offender("b2", companyB)
	offender("unowned", nil)

	repo := &Recipient{DB: db, OptionRepository: &Option{DB: db}}
	for _, tc := range []struct {
		name      string
		companyID *uuid.UUID
		want      int64
	}{
		{"company A", companyA, 1},
		{"company B", companyB, 2},
		{"all companies", nil, 4},
	} {
		count, err := repo.GetRepeatOffenderCount(ctx, tc.companyID)
		if err != nil || count != tc.want {
			t.Fatalf("%s: expected %d repeat offenders, got %d (%v)", tc.name, tc.want, count, err)
		}
	}
}

// correlatedRepeatOffenderCount is the per row count the repeat offender
// subquery replaced, kept here to check the new query counts the same
func correlatedRepeatOffenderCount(r *Recipient, since time.Time) *gorm.DB {
	eventCol := func(name string) clause.Column {
		return clause.Column{Table: database.CAMPAIGN_EVENT_TABLE, Name: name}
	}
	return r.DB.Session(&gorm.Session{NewDB: true}).
		Table(database.CAMPAIGN_EVENT_TABLE).
		Select("COUNT(DISTINCT ?)", eventCol("campaign_id")).
		Where(clause.Eq{Column: eventCol("recipient_id"), Value: clause.Column{Table: database.RECIPIENT_TABLE, Name: "id"}}).
		Where(clause.Gte{Column: eventCol("created_at"), Value: since}).
		Where(clause.IN{Column: eventCol("event_id"), Values: []interface{}{
			cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED],
			cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED],
			cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED],
			cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA],
		}}).
		Where(r.repeatOffenderCampaigns())
}

// TestRepeatOffenderMatchesCorrelatedCount fills random campaigns, programs,
// companies and events and checks the repeat offender count and flags equal
// the per row count, per company and over every company
func TestRepeatOffenderMatchesCorrelatedCount(t *testing.T) {
	db := newProgramTestDB(t)
	if err := db.AutoMigrate(&database.Option{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	if err := db.Create(&database.Option{ID: ptrUUID(), Key: data.OptionKeyRepeatOffenderMonths, Value: "6"}).Error; err != nil {
		t.Fatalf("create option: %v", err)
	}
	names := []string{
		data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA,
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ,
	}
	ids := []*uuid.UUID{}
	for _, n := range names {
		prev := cache.EventIDByName[n]
		id := ptrUUID()
		cache.EventIDByName[n] = id
		ids = append(ids, id)
		t.Cleanup(func() { cache.EventIDByName[n] = prev })
	}
	rng := rand.New(rand.NewSource(3))
	companies := []*uuid.UUID{nil, ptrUUID(), ptrUUID()}
	recipients := []*uuid.UUID{}
	for i := 0; i < 120; i++ {
		id := ptrUUID()
		email := id.String() + "@example.com"
		row := &database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: &email, CompanyID: companies[i%3]}
		if i%17 == 0 {
			row.ScimSoftDeletedAt = ptrNow()
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create recipient: %v", err)
		}
		recipients = append(recipients, id)
	}
	program := createProgram(t, db, "named", nil)
	anon := createProgram(t, db, "anonymous", nil)
	if err := db.Model(&database.Program{}).Where("id = ?", anon).Update("is_anonymous", true).Error; err != nil {
		t.Fatalf("set anonymous: %v", err)
	}
	campaigns := []*uuid.UUID{}
	for i := 0; i < 30; i++ {
		id := ptrUUID()
		switch i % 5 {
		case 0:
			createHiddenCampaign(t, db, id, program)
		case 1:
			createHiddenCampaign(t, db, id, anon)
		default:
			row := &database.Campaign{
				ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + id.String(),
				IsTest: i%7 == 0, IsTraining: i%11 == 0,
			}
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("create campaign: %v", err)
			}
		}
		campaigns = append(campaigns, id)
	}
	for i := 0; i < 900; i++ {
		at := time.Now().AddDate(0, -rng.Intn(9), -rng.Intn(28))
		row := &database.CampaignEvent{
			ID: ptrUUID(), CreatedAt: &at, UpdatedAt: &at,
			CampaignID:  campaigns[rng.Intn(len(campaigns))],
			RecipientID: recipients[rng.Intn(len(recipients))],
			EventID:     ids[rng.Intn(len(ids))],
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("add event: %v", err)
		}
	}
	repo := &Recipient{DB: db, OptionRepository: &Option{DB: db}}
	since := time.Now().AddDate(0, -6, 0)
	// the expected flags from the per row count
	want := map[uuid.UUID]bool{}
	var rows []struct {
		ID    uuid.UUID
		Count int
	}
	if err := db.Table(database.RECIPIENT_TABLE).
		Select("?, (?) AS count", clause.Column{Table: database.RECIPIENT_TABLE, Name: "id"}, correlatedRepeatOffenderCount(repo, since)).
		Scan(&rows).Error; err != nil {
		t.Fatalf("reference: %v", err)
	}
	offenders := 0
	for _, r := range rows {
		want[r.ID] = r.Count > 1
	}
	wantCount := func(companyID *uuid.UUID) int64 {
		n := int64(0)
		for i, id := range recipients {
			if !want[*id] || i%17 == 0 {
				continue
			}
			if companyID != nil && (companies[i%3] == nil || *companies[i%3] != *companyID) {
				continue
			}
			n++
		}
		return n
	}
	for _, v := range want {
		if v {
			offenders++
		}
	}
	if offenders == 0 {
		t.Fatal("the data has no repeat offender to compare")
	}
	for _, companyID := range companies {
		got, err := repo.GetRepeatOffenderCount(ctx, companyID)
		if err != nil {
			t.Fatalf("count: %v", err)
		}
		if got != wantCount(companyID) {
			t.Fatalf("company %v: count %d, want %d", companyID, got, wantCount(companyID))
		}
	}
	all, err := repo.GetAll(ctx, nil, &RecipientOption{QueryArgs: &vo.QueryArgs{OrderBy: "is_repeat_offender", Desc: true}})
	if err != nil {
		t.Fatalf("get all: %v", err)
	}
	seenFalse := false
	for _, r := range all.Rows {
		id := r.ID.MustGet()
		if r.IsRepeatOffender != want[id] {
			t.Fatalf("recipient %s flag %v, want %v", id, r.IsRepeatOffender, want[id])
		}
		if !r.IsRepeatOffender {
			seenFalse = true
		} else if seenFalse {
			t.Fatal("not sorted by the repeat offender flag")
		}
	}
}

// TestGetOrphanedPageWalk checks that walking the orphaned recipients page
// by page with equal sort values returns each row once on both engines, and
// that only postgres adds the id as a tie break
func TestGetOrphanedPageWalk(t *testing.T) {
	db := newOrphanedDB(t)
	var sqls []string
	if err := db.Callback().Query().After("gorm:query").Register("test:orphan", func(tx *gorm.DB) {
		sqls = append(sqls, tx.Statement.SQL.String())
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	all := []string{}
	for i := 0; i < 25; i++ {
		id := uuid.New()
		email := fmt.Sprintf("r%02d-%s@corp.com", i, id)
		// a few names and one creation time, so most sort values are equal
		name := []string{"same", "Same", "other"}[i%3]
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email, FirstName: name}).Error; err != nil {
			t.Fatal(err)
		}
		all = append(all, id.String())
	}
	slices.Sort(all)
	repo := &Recipient{DB: db}
	for _, sort := range []string{"first_name", "created_at", ""} {
		for _, limit := range []int{1, 2, 7} {
			for _, desc := range []bool{false, true} {
				seen := []string{}
				orderBy := ""
				if sort != "" {
					orderBy = ColumnRef(database.RECIPIENT_TABLE, sort)
				}
				for offset := 0; ; offset += limit {
					res, err := repo.GetOrphaned(context.Background(), nil, &RecipientOption{
						QueryArgs: &vo.QueryArgs{OrderBy: orderBy, Desc: desc, Limit: limit, Offset: offset},
					})
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range res.Rows {
						seen = append(seen, r.ID.MustGet().String())
					}
					if !res.HasNextPage {
						break
					}
				}
				slices.Sort(seen)
				if !slices.Equal(seen, all) {
					t.Fatalf("sort %q limit %d desc %v: %d rows, want each of %d once", sort, limit, desc, len(seen), len(all))
				}
			}
		}
	}
	var page string
	for _, sql := range sqls {
		if strings.Contains(sql, "ORDER BY") && strings.Contains(sql, "first_name") {
			page = sql
			break
		}
	}
	if testdb.IsPostgres() {
		if !strings.Contains(page, `ASC NULLS FIRST,"recipients"."id" LIMIT`) {
			t.Fatalf("postgres page without the id tie break: %s", page)
		}
	} else if !strings.Contains(page, "ORDER BY `recipients`.`first_name` ASC LIMIT") {
		t.Fatalf("sqlite page changed: %s", page)
	}
}

// TestRecipientGroupAddRecipients checks recipients are added to a group once,
// whether they are already members, listed twice or more than one batch, that
// adding the same list again changes nothing, and that other groups are left
// alone
func TestRecipientGroupAddRecipients(t *testing.T) {
	db := newOrphanedDB(t)
	ctx := context.Background()
	repo := &RecipientGroup{DB: db}

	newGroup := func(name string) *uuid.UUID {
		id := ptrUUID()
		if err := db.Create(&database.RecipientGroup{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: name}).Error; err != nil {
			t.Fatalf("group: %v", err)
		}
		return id
	}
	group, other := newGroup("target"), newGroup("other")

	const total = 1250
	people := make([]*uuid.UUID, 0, total)
	for i := 0; i < total; i++ {
		id := ptrUUID()
		email := fmt.Sprintf("p%d@example.test", i)
		if err := db.Create(&database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: &email}).Error; err != nil {
			t.Fatalf("recipient: %v", err)
		}
		people = append(people, id)
	}
	members := func(g *uuid.UUID) int64 {
		t.Helper()
		var n int64
		if err := db.Model(&database.RecipientGroupRecipient{}).Where("recipient_group_id = ?", g).Count(&n).Error; err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	// an empty list adds nothing
	if err := repo.AddRecipients(ctx, group, nil); err != nil || members(group) != 0 {
		t.Fatalf("empty list: err %v, members %d", err, members(group))
	}
	// some members already, one of them in another group too
	if err := repo.AddRecipients(ctx, group, people[:10]); err != nil {
		t.Fatalf("first add: %v", err)
	}
	if err := repo.AddRecipients(ctx, other, people[:3]); err != nil {
		t.Fatalf("other add: %v", err)
	}
	// the whole list, with the first ten again and five listed twice
	all := append(append([]*uuid.UUID{}, people...), people[100:105]...)
	if err := repo.AddRecipients(ctx, group, all); err != nil {
		t.Fatalf("add all: %v", err)
	}
	if got := members(group); got != total {
		t.Fatalf("group has %d members, want %d", got, total)
	}
	// the same list again changes nothing
	if err := repo.AddRecipients(ctx, group, all); err != nil {
		t.Fatalf("add again: %v", err)
	}
	if got := members(group); got != total {
		t.Fatalf("group has %d members after a repeat, want %d", got, total)
	}
	// every recipient is in the group exactly once
	var dup int64
	if err := db.Raw(
		`SELECT COUNT(*) FROM (SELECT recipient_id FROM recipient_group_recipients WHERE recipient_group_id = ? GROUP BY recipient_id HAVING COUNT(*) > 1) d`,
		group,
	).Scan(&dup).Error; err != nil || dup != 0 {
		t.Fatalf("recipients in the group twice: %d, err %v", dup, err)
	}
	// the other group keeps only what it had
	if got := members(other); got != 3 {
		t.Fatalf("other group has %d members, want 3", got)
	}
}
