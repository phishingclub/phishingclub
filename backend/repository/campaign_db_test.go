package repository

import (
	"context"
	"errors"
	"fmt"
	"github.com/phishingclub/phishingclub/ratelimit"
	"golang.org/x/time/rate"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// TestCampaignDeletesInBatches checks the batched deletes of events, sends
// and enrollments remove every row of the campaign or program over several
// batches and leave the rows of others alone
func TestCampaignDeletesInBatches(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, other, eventID := ptrUUID(), ptrUUID(), ptrUUID()
	n := deleteBatch*2 + 7
	addEvents(t, db, camp, eventID, n)
	addEvents(t, db, other, eventID, 3)
	addSends(t, db, camp, n)
	addSends(t, db, other, 3)

	campaigns := &Campaign{DB: db}
	if err := campaigns.DeleteEventsByCampaignID(ctx, camp); err != nil {
		t.Fatalf("delete events: %v", err)
	}
	if err := (&CampaignRecipient{DB: db}).DeleteByCampaigID(ctx, camp); err != nil {
		t.Fatalf("delete sends: %v", err)
	}
	if got := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", camp); got != 0 {
		t.Fatalf("%d events left", got)
	}
	if got := countWhere(t, db, &database.CampaignRecipient{}, "campaign_id", camp); got != 0 {
		t.Fatalf("%d sends left", got)
	}
	if countWhere(t, db, &database.CampaignEvent{}, "campaign_id", other) != 3 ||
		countWhere(t, db, &database.CampaignRecipient{}, "campaign_id", other) != 3 {
		t.Fatal("the rows of another campaign must stay")
	}

	// a program with more enrollments than one batch
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	keep := createProgram(t, db, "keep", nil)
	enrollments := []*database.ProgramEnrollment{}
	for i := 0; i < deleteBatch+5; i++ {
		enrollments = append(enrollments, &database.ProgramEnrollment{ProgramID: programID, RecipientID: ptrUUID(), Status: model.ProgramEnrollmentActive})
	}
	enrollments = append(enrollments, &database.ProgramEnrollment{ProgramID: keep, RecipientID: ptrUUID(), Status: model.ProgramEnrollmentActive})
	if err := r.InsertEnrollments(ctx, enrollments); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if err := r.DeleteByID(ctx, programID); err != nil {
		t.Fatalf("delete program: %v", err)
	}
	if got := countWhere(t, db, &database.ProgramEnrollment{}, "program_id", programID); got != 0 {
		t.Fatalf("%d enrollments left", got)
	}
	if countWhere(t, db, &database.ProgramEnrollment{}, "program_id", keep) != 1 {
		t.Fatal("the enrollment of another program must stay")
	}
}

// TestCampaignDeleteAfterLateEvent checks a campaign delete goes through when
// a tracking event was saved after its events were deleted, with foreign keys
// enforced as the app runs
func TestCampaignDeleteAfterLateEvent(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "fk.db") + "?_foreign_keys=ON&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(&database.Campaign{}, &database.CampaignEvent{}, &database.CampaignRecipient{},
		&database.CampaignTemplatePool{}, &database.CampaignLanguageRoute{}, &database.CampaignStats{}, &database.Recipient{}, &database.Event{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	eventID := ptrUUID()
	if err := db.Create(&database.Event{ID: eventID, CreatedAt: ptrNow(), Name: "clicked"}).Error; err != nil {
		t.Fatalf("event type: %v", err)
	}
	camp := ptrUUID()
	if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	add := func() {
		if err := db.Create(&database.CampaignEvent{ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(), CampaignID: camp, EventID: eventID}).Error; err != nil {
			t.Fatalf("add event: %v", err)
		}
	}
	add()
	r := &Campaign{DB: db}
	if err := r.DeleteEventsByCampaignID(ctx, camp); err != nil {
		t.Fatalf("delete events: %v", err)
	}
	// the late event
	add()
	if err := db.Where("id = ?", camp).Delete(&database.Campaign{}).Error; err == nil {
		t.Fatal("foreign keys must be enforced for this test")
	}
	if err := r.DeleteByID(ctx, camp); err != nil {
		t.Fatalf("delete campaign: %v", err)
	}
	if countWhere(t, db, &database.Campaign{}, "id", camp) != 0 || countWhere(t, db, &database.CampaignEvent{}, "campaign_id", camp) != 0 {
		t.Fatal("the campaign and its events must be gone")
	}
}

// TestGetEventsByCampaignID checks the campaign event reader: only the
// campaign's events, sorted on a joined recipient column, searched, filtered by
// type and time, paged
func TestGetEventsByCampaignID(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	sentID, clickID := ptrUUID(), ptrUUID()
	for id, name := range map[*uuid.UUID]string{sentID: "campaign_recipient_message_sent", clickID: "campaign_recipient_page_visited"} {
		if err := db.Create(&database.Event{ID: id, CreatedAt: ptrNow(), Name: name}).Error; err != nil {
			t.Fatalf("create event type: %v", err)
		}
	}
	alice, bob := ptrUUID(), ptrUUID()
	for id, address := range map[*uuid.UUID]string{alice: "alice@example.com", bob: "bob@example.com"} {
		email := address
		if err := db.Create(&database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: &email}).Error; err != nil {
			t.Fatalf("create recipient: %v", err)
		}
	}
	camp, other := ptrUUID(), ptrUUID()
	addEvent(t, db, camp, alice, nil, sentID)
	addEvent(t, db, camp, bob, nil, sentID)
	addEvent(t, db, camp, bob, nil, clickID)
	addEvent(t, db, other, alice, nil, clickID)

	r := &Campaign{DB: db}
	all, err := r.GetEventsByCampaignID(ctx, camp, &CampaignEventOption{WithUser: true}, nil)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	if len(all.Rows) != 3 {
		t.Fatalf("events = %d, want 3", len(all.Rows))
	}
	for _, e := range all.Rows {
		if *e.CampaignID != *camp {
			t.Fatalf("an event of another campaign was listed")
		}
	}
	// sorted by recipient email descending, first page of two
	page, err := r.GetEventsByCampaignID(ctx, camp, &CampaignEventOption{
		QueryArgs: &vo.QueryArgs{OrderBy: ColumnRef(database.RECIPIENT_TABLE, "email"), Desc: true, Limit: 2},
	}, nil)
	if err != nil {
		t.Fatalf("sorted events: %v", err)
	}
	if len(page.Rows) != 2 || !page.HasNextPage || *page.Rows[0].RecipientID != *bob {
		t.Fatalf("sorted page wrong: %d rows, next %v", len(page.Rows), page.HasNextPage)
	}
	// a column outside the allowlist is refused
	if _, err := r.GetEventsByCampaignID(ctx, camp, &CampaignEventOption{
		QueryArgs: &vo.QueryArgs{OrderBy: "password"},
	}, nil); err == nil {
		t.Fatal("expected a non allowlisted sort column to be refused")
	}
	// search on the joined event name
	found, err := r.GetEventsByCampaignID(ctx, camp, &CampaignEventOption{
		QueryArgs: &vo.QueryArgs{Search: "visited"},
	}, nil)
	if err != nil || len(found.Rows) != 1 {
		t.Fatalf("search: %v rows %d", err, len(found.Rows))
	}
	// event types
	clicks, err := r.GetEventsByCampaignID(ctx, camp, &CampaignEventOption{EventTypeIDs: []string{clickID.String()}}, nil)
	if err != nil || len(clicks.Rows) != 1 {
		t.Fatalf("event types: %v rows %d", err, len(clicks.Rows))
	}
	// since in the future leaves nothing
	future := time.Now().Add(time.Hour)
	none, err := r.GetEventsByCampaignID(ctx, camp, &CampaignEventOption{}, &future)
	if err != nil || len(none.Rows) != 0 {
		t.Fatalf("since: %v rows %d", err, len(none.Rows))
	}
}

// dashboardPlanSeed is the data of the dashboard event plan tests
type dashboardPlanSeed struct {
	companyA, companyB, companyEmpty *uuid.UUID
	sent, failed, closed             *uuid.UUID
	programTypes                     []string
}

// seedDashboardPlan stores events of two companies, a company with no events
// and a global campaign, with test campaigns, a program and an anonymous
// program. Many events share a time, so the order of ties is tested.
func seedDashboardPlan(t *testing.T, db *gorm.DB) *dashboardPlanSeed {
	t.Helper()
	if err := (database.CampaignEvent{}).Migrate(db); err != nil {
		t.Fatalf("event indexes: %v", err)
	}
	s := &dashboardPlanSeed{
		companyA: ptrUUID(), companyB: ptrUUID(), companyEmpty: ptrUUID(),
		sent: ptrUUID(), failed: ptrUUID(), closed: ptrUUID(),
	}
	s.programTypes = []string{s.sent.String(), s.failed.String()}
	campaign := func(companyID *uuid.UUID, isTest bool, programID *uuid.UUID) *uuid.UUID {
		id := ptrUUID()
		row := &database.Campaign{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + id.String(), CompanyID: companyID, IsTest: isTest, ProgramID: programID}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
		return id
	}
	program := createProgram(t, db, "p", s.companyA)
	anonProgram := createProgram(t, db, "anon", s.companyA)
	if err := db.Model(&database.Program{}).Where("id = ?", anonProgram).Update("is_anonymous", true).Error; err != nil {
		t.Fatalf("set anonymous: %v", err)
	}
	recipients := []*uuid.UUID{}
	for i := 0; i < 5; i++ {
		id := ptrUUID()
		// each recipient has many events, so the email sort has ties
		email := fmt.Sprintf("r%d@example.com", i)
		if err := db.Create(&database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: &email}).Error; err != nil {
			t.Fatalf("create recipient: %v", err)
		}
		recipients = append(recipients, id)
	}
	campaigns := []*uuid.UUID{
		campaign(s.companyA, false, nil),
		campaign(s.companyA, true, nil),
		campaign(s.companyA, false, program),
		campaign(s.companyA, false, anonProgram),
		campaign(s.companyB, false, nil),
		campaign(nil, false, nil),
	}
	campaign(s.companyEmpty, false, nil)
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	add := func(campaignID, recipientID, eventID *uuid.UUID, at time.Time) {
		row := map[string]any{
			"id": ptrUUID().String(), "created_at": utils.RFC3339UTC(at), "updated_at": utils.RFC3339UTC(at),
			"data": "", "campaign_id": campaignID.String(), "event_id": eventID.String(),
		}
		if recipientID != nil {
			row["recipient_id"] = recipientID.String()
		}
		if err := db.Model(&database.CampaignEvent{}).Create(row).Error; err != nil {
			t.Fatalf("add event: %v", err)
		}
	}
	types := []*uuid.UUID{s.sent, s.sent, s.failed, s.closed}
	for i := 0; i < 60; i++ {
		// every four events share a time
		at := base.Add(time.Duration(i/4) * time.Minute)
		add(campaigns[i%len(campaigns)], recipients[i%len(recipients)], types[i%len(types)], at)
	}
	return s
}

// dashboardPages reads every page of dashboard events with the given sort
// limit, which picks the plan, and returns the event ids in order
func dashboardPages(
	t *testing.T,
	r *Campaign,
	companyID *uuid.UUID,
	options func() *CampaignEventAllOption,
	limit int,
) []uuid.UUID {
	t.Helper()
	dashboardEventsSortLimit = limit
	out := []uuid.UUID{}
	for offset := 0; ; offset += 4 {
		o := options()
		o.QueryArgs.Limit, o.QueryArgs.Offset = 4, offset
		res, err := r.GetAllEvents(context.Background(), companyID, o)
		if err != nil {
			t.Fatalf("page: %v", err)
		}
		for _, e := range res.Rows {
			out = append(out, *e.ID)
		}
		if !res.HasNextPage {
			return out
		}
	}
}

// TestDashboardEventsBothPlans checks a page of dashboard events sorted by
// time is the same whether the events of the scope are read campaign by
// campaign and sorted or found by a walk of the created_at index, for one
// company, a company with no events and all companies, with and without an
// event type, newest and oldest first, over every page
func TestDashboardEventsBothPlans(t *testing.T) {
	db := newProgramTestDB(t)
	r := &Campaign{DB: db}
	s := seedDashboardPlan(t, db)
	defer func(v int) { dashboardEventsSortLimit = v }(dashboardEventsSortLimit)

	for _, company := range []*uuid.UUID{s.companyA, s.companyB, s.companyEmpty, nil} {
		for _, eventType := range []*uuid.UUID{nil, s.failed, s.closed} {
			for _, desc := range []bool{true, false} {
				options := func() *CampaignEventAllOption {
					o := &CampaignEventAllOption{
						QueryArgs: &vo.QueryArgs{
							OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"),
							Desc:    desc,
						},
						WithUser:            true,
						ProgramEventTypeIDs: s.programTypes,
					}
					if eventType != nil {
						o.EventTypeIDs = []string{eventType.String()}
					}
					return o
				}
				name := fmt.Sprintf("company %v type %v desc %v", company, eventType, desc)
				sorted, walked := dashboardPages(t, r, company, options, 1000), dashboardPages(t, r, company, options, -1)
				if len(sorted) != len(walked) {
					t.Fatalf("%s: %d rows sorted, %d walked", name, len(sorted), len(walked))
				}
				for i := range sorted {
					if sorted[i] != walked[i] {
						t.Fatalf("%s: row %d differs", name, i)
					}
				}
				if company == s.companyEmpty && len(sorted) != 0 {
					t.Fatalf("%s: a company with no events listed %d", name, len(sorted))
				}
				if company == s.companyA && eventType == nil && len(sorted) == 0 {
					t.Fatalf("%s: no events", name)
				}
			}
		}
	}

	// the count stops at the limit and keeps the scope: company A lists its
	// plain campaign and its program events of the program types
	all := dashboardPages(t, r, s.companyA, func() *CampaignEventAllOption {
		return &CampaignEventAllOption{
			QueryArgs:           &vo.QueryArgs{OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"), Desc: true},
			ProgramEventTypeIDs: s.programTypes,
		}
	}, 1000)
	n := len(all)
	for _, tc := range []struct {
		limit int
		few   bool
	}{{n - 1, false}, {n, true}} {
		dashboardEventsSortLimit = tc.limit
		few, err := r.dashboardHasFewEvents(context.Background(), s.companyA, &CampaignEventAllOption{ProgramEventTypeIDs: s.programTypes})
		if err != nil || few != tc.few {
			t.Fatalf("%d events under a limit of %d: few %v (%v)", n, tc.limit, few, err)
		}
	}
}

// TestDashboardEventsSortedByEmail checks a page sorted by something other
// than time lists the same events as the time sort, in email order
func TestDashboardEventsSortedByEmail(t *testing.T) {
	db := newProgramTestDB(t)
	r := &Campaign{DB: db}
	s := seedDashboardPlan(t, db)
	for _, company := range []*uuid.UUID{s.companyA, nil} {
		byTime := dashboardPages(t, r, company, func() *CampaignEventAllOption {
			return &CampaignEventAllOption{
				QueryArgs:           &vo.QueryArgs{OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"), Desc: true},
				WithUser:            true,
				ProgramEventTypeIDs: s.programTypes,
			}
		}, dashboardEventsSortLimit)
		res, err := r.GetAllEvents(context.Background(), company, &CampaignEventAllOption{
			QueryArgs:           &vo.QueryArgs{OrderBy: ColumnRef(database.RECIPIENT_TABLE, "email"), Limit: 1000},
			WithUser:            true,
			ProgramEventTypeIDs: s.programTypes,
		})
		if err != nil {
			t.Fatalf("email sort: %v", err)
		}
		byEmail := []uuid.UUID{}
		emails := []string{}
		for _, e := range res.Rows {
			byEmail = append(byEmail, *e.ID)
			emails = append(emails, utils.NullableToString(e.Recipient.Email))
		}
		if !sort.StringsAreSorted(emails) {
			t.Fatalf("company %v: not sorted by email: %v", company, emails)
		}
		if len(byEmail) == 0 || len(byEmail) != len(byTime) {
			t.Fatalf("company %v: %d events by email, %d by time", company, len(byEmail), len(byTime))
		}
		ids := func(in []uuid.UUID) []string {
			out := []string{}
			for _, id := range in {
				out = append(out, id.String())
			}
			sort.Strings(out)
			return out
		}
		a, b := ids(byTime), ids(byEmail)
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("company %v: the email sort lists other events", company)
			}
		}
	}
}

// TestDashboardEventScope checks the dashboard event scope: company scope, test
// campaigns only when asked, program events only of the given types and never
// from an anonymous program, the event type filter and the since cutoff
func TestDashboardEventScope(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db}
	failedID, closedID := ptrUUID(), ptrUUID()
	companyA, companyB := ptrUUID(), ptrUUID()
	campaign := func(companyID *uuid.UUID, isTest bool, programID *uuid.UUID) *uuid.UUID {
		id := ptrUUID()
		row := &database.Campaign{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + id.String(), CompanyID: companyID, IsTest: isTest, ProgramID: programID}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
		return id
	}
	program := createProgram(t, db, "p", companyA)
	anonProgram := createProgram(t, db, "anon", companyA)
	if err := db.Model(&database.Program{}).Where("id = ?", anonProgram).Update("is_anonymous", true).Error; err != nil {
		t.Fatalf("set anonymous: %v", err)
	}
	recipient := ptrUUID()
	addEvent(t, db, campaign(companyA, false, nil), recipient, nil, failedID)
	addEvent(t, db, campaign(companyA, true, nil), recipient, nil, failedID)
	addEvent(t, db, campaign(companyB, false, nil), recipient, nil, failedID)
	addEvent(t, db, campaign(nil, false, nil), recipient, nil, failedID)
	hidden := campaign(companyA, false, program)
	addEvent(t, db, hidden, recipient, nil, failedID)
	// the hidden campaign's own event type is not a program event type
	addEvent(t, db, hidden, nil, nil, closedID)
	addEvent(t, db, campaign(companyA, false, anonProgram), recipient, nil, failedID)
	old := campaign(companyA, false, nil)
	addEvent(t, db, old, recipient, nil, failedID)
	if err := db.Model(&database.CampaignEvent{}).Where("campaign_id = ?", old).Update("created_at", time.Now().AddDate(0, 0, -30)).Error; err != nil {
		t.Fatalf("age event: %v", err)
	}

	since := time.Now().AddDate(0, 0, -7)
	programTypes := []string{failedID.String()}
	for _, tc := range []struct {
		name      string
		companyID *uuid.UUID
		options   CampaignEventAllOption
		want      int64
	}{
		{"all companies", nil, CampaignEventAllOption{ProgramEventTypeIDs: programTypes}, 4},
		{"all companies with test", nil, CampaignEventAllOption{IncludeTestCampaigns: true, ProgramEventTypeIDs: programTypes}, 5},
		{"company A", companyA, CampaignEventAllOption{ProgramEventTypeIDs: programTypes}, 2},
		{"company B", companyB, CampaignEventAllOption{ProgramEventTypeIDs: programTypes}, 1},
		{"without program events", companyA, CampaignEventAllOption{}, 1},
		{"type filter", companyA, CampaignEventAllOption{ProgramEventTypeIDs: programTypes, EventTypeIDs: []string{closedID.String()}}, 0},
	} {
		options := tc.options
		count, err := repo.CountDashboardEvents(ctx, tc.companyID, since, &options)
		if err != nil || count != tc.want {
			t.Fatalf("%s: expected %d events, got %d (%v)", tc.name, tc.want, count, err)
		}
	}

	// the event list uses the same scope
	page, err := repo.GetAllEvents(ctx, companyA, &CampaignEventAllOption{
		QueryArgs:           &vo.QueryArgs{Limit: 50, OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at")},
		WithCampaign:        true,
		ProgramEventTypeIDs: programTypes,
	})
	if err != nil {
		t.Fatalf("get all events: %v", err)
	}
	// the two recent events and the old one of company A, no anonymous program event
	if len(page.Rows) != 3 {
		t.Fatalf("expected 3 listed events, got %d", len(page.Rows))
	}
	for _, ev := range page.Rows {
		if ev.Campaign != nil && ev.Campaign.IsProgramManaged() && ev.Campaign.ProgramID.MustGet() != *program {
			t.Fatalf("an anonymous program event was listed")
		}
	}
	// newest first gives the same events in the reverse order
	newest, err := repo.GetAllEvents(ctx, companyA, &CampaignEventAllOption{
		QueryArgs:           &vo.QueryArgs{Limit: 50, OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"), Desc: true},
		WithCampaign:        true,
		ProgramEventTypeIDs: programTypes,
	})
	if err != nil || len(newest.Rows) != len(page.Rows) {
		t.Fatalf("newest first: %v", err)
	}
	for i, ev := range newest.Rows {
		if *ev.ID != *page.Rows[len(page.Rows)-1-i].ID {
			t.Fatalf("newest first row %d is not the oldest first row from the end", i)
		}
		if i > 0 && ev.CreatedAt.After(*newest.Rows[i-1].CreatedAt) {
			t.Fatalf("newest first row %d is newer than the row before it", i)
		}
	}
}

// TestGetActiveCounts checks paused campaigns are counted apart from active
// ones, self managed is part of active, and closed, upcoming and program
// campaigns stay out
func TestGetActiveCounts(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db}
	companyA := ptrUUID()
	// days apart, so the stored time format does not change the order
	past := time.Now().AddDate(0, 0, -2)
	future := time.Now().AddDate(0, 0, 2)
	create := func(companyID *uuid.UUID, start *time.Time, paused, closed bool, programID *uuid.UUID) {
		id := ptrUUID()
		row := &database.Campaign{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + id.String(), CompanyID: companyID, SendStartAt: start, ProgramID: programID}
		if paused {
			row.PausedAt = ptrNow()
		}
		if closed {
			row.ClosedAt = ptrNow()
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
	}
	create(companyA, &past, false, false, nil)
	create(companyA, nil, false, false, nil)
	create(companyA, &past, true, false, nil)
	create(companyA, &past, false, true, nil)
	create(companyA, &future, false, false, nil)
	create(nil, &past, false, false, nil)
	create(companyA, &past, false, false, createProgram(t, db, "p", companyA))
	// paused before its delivery started: paused wins over scheduled
	create(companyA, &future, true, false, nil)

	got, err := repo.GetActiveCounts(ctx, companyA, true)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if got.Active != 2 || got.SelfManaged != 1 || got.Paused != 2 {
		t.Fatalf("company A counts %+v", got)
	}
	all, err := repo.GetActiveCounts(ctx, nil, true)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if all.Active != 3 || all.Paused != 2 {
		t.Fatalf("all companies counts %+v", all)
	}
	upcoming, err := repo.GetUpcomingCount(ctx, companyA, true)
	if err != nil {
		t.Fatalf("upcoming: %v", err)
	}
	if upcoming != 1 {
		t.Fatalf("upcoming must leave out the paused campaign, got %d", upcoming)
	}

	// the Campaigns tab tables put each campaign in the same bucket as the tiles
	options := func() *CampaignOption {
		return &CampaignOption{QueryArgs: &vo.QueryArgs{Limit: 100, OrderBy: "name"}, IncludeTestCampaigns: true}
	}
	activeList, err := repo.GetAllActive(ctx, companyA, options())
	if err != nil {
		t.Fatalf("active list: %v", err)
	}
	pausedRows := 0
	for _, c := range activeList.Rows {
		if c.PausedAt.IsSpecified() && !c.PausedAt.IsNull() {
			pausedRows++
		}
	}
	if int64(len(activeList.Rows)) != got.Active+got.Paused || int64(pausedRows) != got.Paused {
		t.Fatalf("active list has %d rows, %d paused, tiles %+v", len(activeList.Rows), pausedRows, got)
	}
	upcomingList, err := repo.GetAllUpcoming(ctx, companyA, options())
	if err != nil {
		t.Fatalf("upcoming list: %v", err)
	}
	if int64(len(upcomingList.Rows)) != upcoming {
		t.Fatalf("upcoming list has %d rows, tile %d", len(upcomingList.Rows), upcoming)
	}
}

// filterHolder is a campaign or program with its filter fields. open is a
// campaign or program that is not closed.
type filterHolder struct {
	deny, evasion *uuid.UUID
	lists         []*uuid.UUID
	open          bool
}

// TestFilterCleanupOnDelete checks a deleted page or list leaves campaigns and
// programs the same, valid way: a deny page goes with the lists and the
// evasion page that need it, an evasion page goes alone, and a list delete
// clears the deny page only when no list or evasion page needs it. A page is
// cleared from closed campaigns and programs only, one that is not closed
// keeps it, as the delete is refused while it uses the page.
func TestFilterCleanupOnDelete(t *testing.T) {
	db := newProgramTestDB(t)
	if err := db.AutoMigrate(&database.CampaignAllowDeny{}, &database.ProgramAllowDeny{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	campaigns := &Campaign{DB: db}
	programs := &Program{DB: db}

	page, evasion, keep := ptrUUID(), ptrUUID(), ptrUUID()
	listA, listB := ptrUUID(), ptrUUID()
	setups := map[string]filterHolder{
		// uses the deleted page as deny page with lists and an evasion page
		"denyUser": {deny: page, evasion: evasion, lists: []*uuid.UUID{listA}},
		// uses the deleted page as evasion page
		"evasionUser": {deny: keep, evasion: page},
		// only list A, so its deny page goes with it
		"onlyListA": {deny: keep, lists: []*uuid.UUID{listA}},
		// list A and B, the deny page stays for B
		"listsAB": {deny: keep, lists: []*uuid.UUID{listA, listB}},
		// list A and an evasion page, the deny page stays for the evasion page
		"listAEvasion": {deny: keep, evasion: evasion, lists: []*uuid.UUID{listA}},
		// not closed, keeps the page as deny page or as evasion page
		"openDenyUser":    {deny: page, open: true},
		"openEvasionUser": {deny: keep, evasion: page, open: true},
	}
	campaignIDs := map[string]*uuid.UUID{}
	programIDs := map[string]*uuid.UUID{}
	for name, h := range setups {
		cid, pid := ptrUUID(), ptrUUID()
		campaignIDs[name], programIDs[name] = cid, pid
		var closedAt *time.Time
		if !h.open {
			closedAt = ptrNow()
		}
		if err := db.Create(&database.Campaign{
			ID: cid, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: name,
			DenyPageID: h.deny, EvasionPageID: h.evasion, ClosedAt: closedAt,
		}).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
		if err := db.Create(&database.Program{
			ID: pid, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: name,
			DenyPageID: h.deny, EvasionPageID: h.evasion, ClosedAt: closedAt,
		}).Error; err != nil {
			t.Fatalf("create program: %v", err)
		}
		for _, l := range h.lists {
			if err := db.Create(&database.CampaignAllowDeny{CampaignID: cid, AllowDenyID: l}).Error; err != nil {
				t.Fatalf("link campaign list: %v", err)
			}
			if err := db.Create(&database.ProgramAllowDeny{ProgramID: pid, AllowDenyID: l}).Error; err != nil {
				t.Fatalf("link program list: %v", err)
			}
		}
	}

	if err := campaigns.RemovePageFromFilters(ctx, page); err != nil {
		t.Fatalf("campaign page cleanup: %v", err)
	}
	if err := programs.RemovePageFromProgramFilters(ctx, page); err != nil {
		t.Fatalf("program page cleanup: %v", err)
	}
	if err := campaigns.RemoveAllowDenyFromFilters(ctx, listA); err != nil {
		t.Fatalf("campaign list cleanup: %v", err)
	}
	if err := programs.RemoveAllowDenyFromProgramFilters(ctx, listA); err != nil {
		t.Fatalf("program list cleanup: %v", err)
	}

	want := map[string]filterHolder{
		"denyUser":        {},
		"evasionUser":     {deny: keep},
		"onlyListA":       {},
		"listsAB":         {deny: keep, lists: []*uuid.UUID{listB}},
		"listAEvasion":    {deny: keep, evasion: evasion},
		"openDenyUser":    {deny: page},
		"openEvasionUser": {deny: keep, evasion: page},
	}
	sameID := func(a, b *uuid.UUID) bool {
		if a == nil || b == nil {
			return a == nil && b == nil
		}
		return *a == *b
	}
	for name, w := range want {
		var c database.Campaign
		if err := db.Where("id = ?", campaignIDs[name]).First(&c).Error; err != nil {
			t.Fatalf("read campaign: %v", err)
		}
		var p database.Program
		if err := db.Where("id = ?", programIDs[name]).First(&p).Error; err != nil {
			t.Fatalf("read program: %v", err)
		}
		if !sameID(c.DenyPageID, w.deny) || !sameID(c.EvasionPageID, w.evasion) {
			t.Fatalf("campaign %s: deny %v evasion %v", name, c.DenyPageID, c.EvasionPageID)
		}
		if !sameID(p.DenyPageID, w.deny) || !sameID(p.EvasionPageID, w.evasion) {
			t.Fatalf("program %s: deny %v evasion %v", name, p.DenyPageID, p.EvasionPageID)
		}
		var campaignLists []database.CampaignAllowDeny
		db.Where("campaign_id = ?", campaignIDs[name]).Find(&campaignLists)
		var programLists []database.ProgramAllowDeny
		db.Where("program_id = ?", programIDs[name]).Find(&programLists)
		if len(campaignLists) != len(w.lists) || len(programLists) != len(w.lists) {
			t.Fatalf("%s: lists campaign %d program %d, want %d", name, len(campaignLists), len(programLists), len(w.lists))
		}
		for i := range w.lists {
			if *campaignLists[i].AllowDenyID != *w.lists[i] || *programLists[i].AllowDenyID != *w.lists[i] {
				t.Fatalf("%s: wrong list kept", name)
			}
		}
	}
}

// TestOpenNamesByFilterPage checks the campaigns and programs that are not
// closed and use a page as deny or evasion page are named, sorted and
// limited with the full count, while closed ones and the hidden campaigns of
// a program are not named
func TestOpenNamesByFilterPage(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	campaigns := &Campaign{DB: db}
	programs := &Program{DB: db}
	page, other := ptrUUID(), ptrUUID()
	programID := ptrUUID()
	add := func(name string, deny, evasion *uuid.UUID, closed bool, program *uuid.UUID) {
		var closedAt *time.Time
		if closed {
			closedAt = ptrNow()
		}
		if err := db.Create(&database.Campaign{
			ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: name,
			DenyPageID: deny, EvasionPageID: evasion, ClosedAt: closedAt, ProgramID: program,
		}).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
		if program == nil {
			if err := db.Create(&database.Program{
				ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "p " + name,
				DenyPageID: deny, EvasionPageID: evasion, ClosedAt: closedAt,
			}).Error; err != nil {
				t.Fatalf("create program: %v", err)
			}
		}
	}
	add("c", page, nil, false, nil)
	add("a", other, page, false, nil)
	add("b", page, nil, false, nil)
	add("closed", page, nil, true, nil)
	add("unrelated", other, nil, false, nil)
	add("hidden", page, nil, false, programID)

	names, count, err := campaigns.GetOpenNamesByFilterPage(ctx, page, 2)
	if err != nil {
		t.Fatalf("campaign names: %v", err)
	}
	if count != 3 || len(names) != 2 || names[0] != "a" || names[1] != "b" {
		t.Fatalf("campaign names %v count %d", names, count)
	}
	names, count, err = programs.GetOpenNamesByFilterPage(ctx, page, 5)
	if err != nil {
		t.Fatalf("program names: %v", err)
	}
	if count != 3 || len(names) != 3 || names[0] != "p a" || names[2] != "p c" {
		t.Fatalf("program names %v count %d", names, count)
	}
	if names, count, err := campaigns.GetOpenNamesByFilterPage(ctx, ptrUUID(), 5); err != nil || count != 0 || len(names) != 0 {
		t.Fatalf("an unused page names nothing: %v %d %v", names, count, err)
	}
}

// addEventFor stores a committed event of a person in a campaign with an IP
// address and data, the values an anonymize removes
func addEventFor(t *testing.T, db *gorm.DB, campaignID, recipientID, eventID *uuid.UUID) *uuid.UUID {
	t.Helper()
	id := ptrUUID()
	row := map[string]any{
		"id": id.String(), "created_at": utils.NowRFC3339UTC(), "updated_at": utils.NowRFC3339UTC(),
		"campaign_id": campaignID.String(), "event_id": eventID.String(),
		"recipient_id": recipientID.String(), "ip_address": "198.51.100.9",
		"user_agent": "agent", "data": "secret", "metadata": "{}",
	}
	if err := db.Model(&database.CampaignEvent{}).Create(row).Error; err != nil {
		t.Fatalf("event: %v", err)
	}
	return id
}

// eventsLeftWith counts the events of a campaign that still hold a person or
// an IP address
func eventsLeftWith(t *testing.T, db *gorm.DB, campaignID *uuid.UUID, column string) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND "+column+" IS NOT NULL", campaignID).
		Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// TestAnonymizeRowsWaitsForOpenEventInsert closes a campaign and anonymizes
// it while a tracking event that checked the campaign before the close is
// still open: the anonymize waits for it and moves it off the person
func TestAnonymizeRowsWaitsForOpenEventInsert(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, recipient, eventID := ptrUUID(), ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	addCampaignRecipient(t, db, camp, recipient, nil, true)
	event := func(tx *gorm.DB) error {
		id := uuid.New()
		return (&Campaign{DB: tx}).SaveEventIfOpen(ctx, &model.CampaignEvent{
			ID: &id, CampaignID: camp, RecipientID: recipient, EventID: eventID,
			IP: vo.NewOptionalString64Must("198.51.100.9"), UserAgent: vo.NewOptionalString255Must("agent"),
			Data: vo.NewOptionalString1MBMust("secret"), Metadata: vo.NewEmptyOptionalString1MB(),
		})
	}
	err := whileHeld(t, db, event, func() error {
		if err := (&Campaign{DB: db}).SetClosedAtByID(ctx, camp, time.Now()); err != nil {
			return err
		}
		return (&CampaignRecipient{DB: db}).AnonymizeRowsOfCampaign(ctx, camp)
	})
	if err != nil {
		t.Fatalf("close and anonymize: %v", err)
	}
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != 0 {
		t.Fatalf("%d events still name a person", n)
	}
}

// TestSaveEventIfOpen saves a tracking event of an open campaign and refuses
// one of a closed or anonymized campaign, which then has no event
func TestSaveEventIfOpen(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db}
	save := func(camp *uuid.UUID) error {
		id := uuid.New()
		return repo.SaveEventIfOpen(ctx, &model.CampaignEvent{
			ID: &id, CampaignID: camp, RecipientID: ptrUUID(), EventID: ptrUUID(),
			IP: vo.NewOptionalString64Must(""), UserAgent: vo.NewOptionalString255Must(""),
			Data: vo.NewEmptyOptionalString1MB(),
		})
	}
	open, closed, anonymized := ptrUUID(), ptrUUID(), ptrUUID()
	for _, id := range []*uuid.UUID{open, closed, anonymized} {
		createHiddenCampaign(t, db, id, nil)
	}
	if err := repo.SetClosedAtByID(ctx, closed, time.Now()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := repo.AddAnonymizedAt(ctx, anonymized); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	if err := save(open); err != nil {
		t.Fatalf("open campaign: %v", err)
	}
	for _, id := range []*uuid.UUID{closed, anonymized} {
		if err := save(id); !errors.Is(err, ErrEventCampaignClosed) {
			t.Fatalf("closed campaign: %v", err)
		}
		if n := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", id); n != 0 {
			t.Fatalf("a refused event was kept: %d", n)
		}
	}
	if n := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", open); n != 1 {
		t.Fatalf("open campaign events %d, want 1", n)
	}
}

// TestSaveEventIfOpenLimitsOneRecipient: one recipient of a campaign can add
// only so many tracking events of one kind in a row. An event over the cap is
// left out without an error, so the caller still serves the page and keeps
// the session. Another kind of event, another recipient and another campaign
// are not held back.
func TestSaveEventIfOpenLimitsOneRecipient(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db, EventLimiter: ratelimit.NewKeyRateLimiter(rate.Every(time.Hour), 3, time.Hour)}
	save := func(camp, recipient, pseudonym, kind *uuid.UUID) {
		t.Helper()
		id := uuid.New()
		if err := repo.SaveEventIfOpen(ctx, &model.CampaignEvent{
			ID: &id, CampaignID: camp, RecipientID: recipient, AnonymizedID: pseudonym, EventID: kind,
			IP: vo.NewOptionalString64Must(""), UserAgent: vo.NewOptionalString255Must(""),
			Data: vo.NewEmptyOptionalString1MB(),
		}); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	camp, other := ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	createHiddenCampaign(t, db, other, nil)
	flooder, quiet, pseudonym := ptrUUID(), ptrUUID(), ptrUUID()
	visit, submit := ptrUUID(), ptrUUID()
	for i := 0; i < 8; i++ {
		save(camp, flooder, nil, visit)
	}
	if n := countWhere(t, db, &database.CampaignEvent{}, "recipient_id", flooder); n != 3 {
		t.Fatalf("events of the flooding recipient %d, want 3", n)
	}
	save(camp, flooder, nil, submit)
	save(other, flooder, nil, visit)
	if n := countWhere(t, db, &database.CampaignEvent{}, "recipient_id", flooder); n != 5 {
		t.Fatalf("another kind of event or another campaign was held back: %d events, want 5", n)
	}
	save(camp, quiet, nil, visit)
	if n := countWhere(t, db, &database.CampaignEvent{}, "recipient_id", quiet); n != 1 {
		t.Fatalf("another recipient was held back: %d", n)
	}
	// an anonymous event is counted on its pseudonym
	for i := 0; i < 5; i++ {
		save(camp, nil, pseudonym, visit)
	}
	if n := countWhere(t, db, &database.CampaignEvent{}, "anonymized_id", pseudonym); n != 3 {
		t.Fatalf("anonymous events %d, want 3", n)
	}
}

// TestSetClosedAtByIDOnce closes a campaign twice: the second close writes
// nothing and says the campaign is closed, also when it waited for the first
func TestSetClosedAtByIDOnce(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db}
	camp := ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	if err := repo.SetClosedAtByID(ctx, camp, time.Now()); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := repo.SetClosedAtByID(ctx, camp, time.Now()); !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
		t.Fatalf("second close: %v", err)
	}
	if testdb.IsPostgres() {
		other := ptrUUID()
		createHiddenCampaign(t, db, other, nil)
		err := whileHeld(t, db, func(tx *gorm.DB) error {
			return (&Campaign{DB: tx}).SetClosedAtByID(ctx, other, time.Now())
		}, func() error {
			return repo.SetClosedAtByID(ctx, other, time.Now())
		})
		if !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
			t.Fatalf("close that waited: %v", err)
		}
	}
}

// TestRecipientEventsWaitForOpenEventInsert anonymizes the events of a person
// while an event insert of that person is open: the anonymize waits for it
// on postgres and the event no longer names the person
func TestRecipientEventsWaitForOpenEventInsert(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, recipient, eventID := ptrUUID(), ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	addCampaignRecipient(t, db, camp, recipient, nil, true)
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		addEventFor(t, tx, camp, recipient, eventID)
		return nil
	}, func() error {
		return (&Campaign{DB: db}).AnonymizeCampaignEventsByRecipientID(ctx, recipient, ptrUUID())
	})
	if err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != 0 {
		t.Fatalf("%d events still name the person", n)
	}
}

// TestAnonymizeLateEventsOfRecipient adds an event of a person after the
// event anonymize of a recipient delete: the late pass moves it off the
// person on postgres and sends no statement on sqlite
func TestAnonymizeLateEventsOfRecipient(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, recipient, eventID := ptrUUID(), ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	addCampaignRecipient(t, db, camp, recipient, nil, true)
	repo := &Campaign{DB: db}
	if err := repo.AnonymizeCampaignEventsByRecipientID(ctx, recipient, ptrUUID()); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	addEventFor(t, db, camp, recipient, eventID)
	if err := repo.AnonymizeLateEventsOfRecipient(ctx, recipient, ptrUUID()); err != nil {
		t.Fatalf("late pass: %v", err)
	}
	want := int64(1)
	if testdb.IsPostgres() {
		want = 0
	}
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != want {
		t.Fatalf("%d events name the person, want %d", n, want)
	}
}

// seedProgramEventsRead makes a program with two hidden campaigns and events
// that share a time, an event with no recipient, an event of a recipient that
// is gone and recipients whose fields start like a formula. Another program
// and a plain campaign get events that must stay out.
func seedProgramEventsRead(t *testing.T, db *gorm.DB) (*uuid.UUID, []*uuid.UUID) {
	t.Helper()
	sentID, clickID, closedID := ptrUUID(), ptrUUID(), ptrUUID()
	for id, name := range map[*uuid.UUID]string{
		sentID:   "campaign_recipient_message_sent",
		clickID:  "campaign_recipient_page_visited",
		closedID: "campaign_closed",
	} {
		if err := db.Create(&database.Event{ID: id, CreatedAt: ptrNow(), Name: name}).Error; err != nil {
			t.Fatalf("create event type: %v", err)
		}
	}
	recipient := func(first, last, email string) *uuid.UUID {
		id := ptrUUID()
		row := &database.Recipient{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), FirstName: first, LastName: last}
		if email != "" {
			row.Email = &email
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create recipient: %v", err)
		}
		return id
	}
	alice := recipient("=Alice", "", "alice@example.com")
	bob := recipient("Bob", "+Builder", "")
	gone := ptrUUID()
	programID := createProgram(t, db, "events", nil)
	otherProgram := createProgram(t, db, "other", nil)
	campaigns := []*uuid.UUID{ptrUUID(), ptrUUID()}
	for _, id := range campaigns {
		createHiddenCampaign(t, db, id, programID)
	}
	otherHidden, plain := ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, otherHidden, otherProgram)
	if err := db.Create(&database.Campaign{ID: plain, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "plain"}).Error; err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	// stored as the app stores events, RFC 3339 UTC text
	add := func(campaignID, recipientID, eventID *uuid.UUID, at time.Time, data string) {
		row := map[string]any{
			"id": ptrUUID().String(), "created_at": utils.RFC3339UTC(at), "updated_at": utils.RFC3339UTC(at),
			"data": data, "campaign_id": campaignID.String(), "event_id": eventID.String(),
			"user_agent": "-agent", "ip_address": "10.0.0.1",
		}
		if recipientID != nil {
			row["recipient_id"] = recipientID.String()
		}
		if err := db.Model(&database.CampaignEvent{}).Create(row).Error; err != nil {
			t.Fatalf("add event: %v", err)
		}
	}
	for i := 0; i < 12; i++ {
		// every third pair of events shares a time
		at := base.Add(time.Duration(i/3) * time.Minute)
		add(campaigns[i%2], alice, sentID, at, "@data")
		add(campaigns[(i+1)%2], bob, clickID, at, "")
	}
	add(campaigns[0], nil, closedID, base.Add(time.Minute), "closed")
	add(campaigns[1], gone, clickID, base.Add(2*time.Minute), "")
	add(otherHidden, alice, sentID, base, "")
	add(plain, alice, sentID, base, "")
	return programID, []*uuid.UUID{sentID, clickID}
}

// exportLine is an event as the company export writes it
type exportLine struct {
	campaignID, eventID uuid.UUID
	createdAt           string
	first, last, email  string
	data, userAgent, ip string
}

// TestProgramEventsExportMatchesEventRead checks the streamed export rows are
// the events the program event read returns, in the same order newest and
// oldest first, with the same fields, and that recipients that are missing
// read as no recipient
func TestProgramEventsExportMatchesEventRead(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Campaign{DB: db}
	programID, _ := seedProgramEventsRead(t, db)
	for _, desc := range []bool{true, false} {
		exportMatchesEventRead(t, ctx, r, programID, desc)
	}
}

// exportMatchesEventRead compares the export rows of a program with a read of
// its events in one direction
func exportMatchesEventRead(t *testing.T, ctx context.Context, r *Campaign, programID *uuid.UUID, desc bool) {
	t.Helper()
	read, err := r.GetEventsByProgramID(ctx, programID, &CampaignEventOption{
		QueryArgs: &vo.QueryArgs{OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"), Desc: desc},
		WithUser:  true,
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	want := []exportLine{}
	for _, e := range read.Rows {
		line := exportLine{
			campaignID: *e.CampaignID, eventID: *e.EventID, createdAt: utils.CSVFromDate(e.CreatedAt),
			first: "anonymized", last: "anonymized", email: "anonymized",
			data: e.Data.String(), userAgent: e.UserAgent.String(), ip: e.IP.String(),
		}
		if e.Recipient != nil {
			line.first = utils.NullableToString(e.Recipient.FirstName)
			line.last = utils.NullableToString(e.Recipient.LastName)
			line.email = utils.NullableToString(e.Recipient.Email)
		}
		want = append(want, line)
	}
	got := []exportLine{}
	err = r.EachProgramEventForExport(ctx, programID, desc, func(e *ProgramEventExportRow) error {
		line := exportLine{
			campaignID: e.CampaignID, eventID: e.EventID, createdAt: utils.CSVFromDate(&e.CreatedAt),
			first: "anonymized", last: "anonymized", email: "anonymized",
			data: e.Data, userAgent: e.UserAgent, ip: e.IP,
		}
		if e.HasRecipient {
			line.first, line.last, line.email = e.FirstName, e.LastName, e.Email
		}
		got = append(got, line)
		return nil
	})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(want) != 26 || len(got) != len(want) {
		t.Fatalf("export has %d rows, read has %d, want 26", len(got), len(want))
	}
	anonymized := 0
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("desc %v row %d differs:\nexport %+v\nread   %+v", desc, i, got[i], want[i])
		}
		if got[i].first == "anonymized" {
			anonymized++
		}
	}
	if anonymized != 2 {
		t.Fatalf("expected the event with no recipient and the gone recipient anonymized, got %d", anonymized)
	}
}

// TestProgramEventsBothPlans checks a page of program events is the same
// whether the program events are read through the campaign index and sorted
// or found by a walk of the created_at index, newest and oldest first, over
// every page and with a time window
func TestProgramEventsBothPlans(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Campaign{DB: db}
	programID, types := seedProgramEventsRead(t, db)
	defer func(v int) { programEventsSortLimit = v }(programEventsSortLimit)
	defer func(v int) { programEventsWalkLimit = v }(programEventsWalkLimit)

	from := time.Now().Add(-time.Hour).Add(time.Minute)
	pages := func(limit, walk int, desc bool, window bool) [][]uuid.UUID {
		out := [][]uuid.UUID{}
		for offset := 0; ; offset += 5 {
			options := &CampaignEventOption{
				QueryArgs: &vo.QueryArgs{
					OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"),
					Desc:    desc, Limit: 5, Offset: offset,
				},
				WithUser:     true,
				EventTypeIDs: []string{types[0].String(), types[1].String()},
			}
			if window {
				options.CreatedFrom = &from
			}
			programEventsSortLimit = limit
			programEventsWalkLimit = walk
			res, err := r.GetEventsByProgramID(ctx, programID, options)
			if err != nil {
				t.Fatalf("page: %v", err)
			}
			ids := []uuid.UUID{}
			for _, e := range res.Rows {
				ids = append(ids, *e.ID)
			}
			out = append(out, ids)
			if !res.HasNextPage {
				return out
			}
		}
	}
	for _, desc := range []bool{true, false} {
		for _, window := range []bool{false, true} {
			sorted := pages(1000, 50000, desc, window)
			// a walk cut short finds no full page on some pages and reads
			// those through the campaign index, the pages stay the same
			for _, walk := range []int{0, 3, 12, 50000} {
				if w := pages(0, walk, desc, window); !equalPages(sorted, w) {
					t.Fatalf("desc %v window %v walk %d: pages differ", desc, window, walk)
				}
			}
			walked := pages(0, 50000, desc, window)
			if len(sorted) != len(walked) {
				t.Fatalf("desc %v window %v: %d pages sorted, %d walked", desc, window, len(sorted), len(walked))
			}
			n := 0
			for i := range sorted {
				if len(sorted[i]) != len(walked[i]) {
					t.Fatalf("desc %v window %v page %d: sizes differ", desc, window, i)
				}
				for j := range sorted[i] {
					if sorted[i][j] != walked[i][j] {
						t.Fatalf("desc %v window %v page %d row %d differs", desc, window, i, j)
					}
				}
				n += len(sorted[i])
			}
			if !window && n != 25 {
				t.Fatalf("desc %v: expected the 25 recipient events, got %d", desc, n)
			}
			if window && (n == 0 || n >= 25) {
				t.Fatalf("desc %v: the window kept %d events", desc, n)
			}
		}
	}
	// the count stops at the limit
	programEventsSortLimit = 24
	if few, err := r.programHasFewEvents(ctx, programID, nil); err != nil || few {
		t.Fatalf("26 events are not few under a limit of 24: %v %v", few, err)
	}
	programEventsSortLimit = 26
	if few, err := r.programHasFewEvents(ctx, programID, nil); err != nil || !few {
		t.Fatalf("26 events are few under a limit of 26: %v %v", few, err)
	}
}

// equalPages reports whether two reads gave the same rows on the same pages
func equalPages(a, b [][]uuid.UUID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i]) != len(b[i]) {
			return false
		}
		for j := range a[i] {
			if a[i][j] != b[i][j] {
				return false
			}
		}
	}
	return true
}

// TestGetEventsByProgramID checks the events of every hidden campaign of a
// program are listed, paged, and that other programs and plain campaigns are
// left out
func TestGetEventsByProgramID(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	sentID, clickID := ptrUUID(), ptrUUID()
	prevSent := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT]
	prevClick := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED]
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT] = sentID
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = clickID
	t.Cleanup(func() {
		cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT] = prevSent
		cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED] = prevClick
	})

	programID := createProgram(t, db, "p1", nil)
	stepA := createStep(t, db, programID, ptrUUID(), 0)
	stepB := createStep(t, db, programID, ptrUUID(), 1)
	campA := linkCampaign(t, db, programID, stepA, 0)
	campB := linkCampaign(t, db, programID, stepB, 0)
	createHiddenCampaign(t, db, campA, programID)
	createHiddenCampaign(t, db, campB, programID)
	// a training campaign of the program: opening its page is not a phish click
	trainingCamp := ptrUUID()
	if err := db.Create(&database.Campaign{
		ID: trainingCamp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
		Name: "training", ProgramID: programID, IsTraining: true,
	}).Error; err != nil {
		t.Fatalf("create training campaign: %v", err)
	}

	alice, bob := ptrUUID(), ptrUUID()
	// alice gets both steps, bob only the first
	addCampaignRecipient(t, db, campA, alice, nil, true)
	addCampaignRecipient(t, db, campB, alice, nil, true)
	addCampaignRecipient(t, db, campA, bob, nil, true)
	addEvent(t, db, campA, alice, nil, sentID)
	addEvent(t, db, campB, alice, nil, sentID)
	addEvent(t, db, campA, bob, nil, sentID)
	addEvent(t, db, campB, alice, nil, clickID)
	// a pseudonymous event counts as its own person
	addEvent(t, db, campA, nil, ptrUUID(), clickID)
	// an anonymous person keeps one pseudonym across steps, and a live row
	// carrying both ids is still one person
	carol, carolPseudonym := ptrUUID(), ptrUUID()
	addCampaignRecipient(t, db, campA, carol, carolPseudonym, true)
	addCampaignRecipient(t, db, campB, carol, carolPseudonym, true)
	addEvent(t, db, campA, nil, carolPseudonym, sentID)
	addEvent(t, db, campB, nil, carolPseudonym, sentID)

	// noise outside the program
	otherProgram := createProgram(t, db, "p2", nil)
	otherCamp := linkCampaign(t, db, otherProgram, createStep(t, db, otherProgram, ptrUUID(), 0), 0)
	createHiddenCampaign(t, db, otherCamp, otherProgram)
	addCampaignRecipient(t, db, otherCamp, ptrUUID(), nil, true)
	addEvent(t, db, otherCamp, ptrUUID(), nil, sentID)
	plainCamp := ptrUUID()
	addCampaignRecipient(t, db, plainCamp, alice, nil, true)
	addEvent(t, db, plainCamp, alice, nil, clickID)

	addCampaignRecipient(t, db, trainingCamp, bob, nil, true)
	addEvent(t, db, trainingCamp, bob, nil, clickID)

	r := &Campaign{DB: db}
	all, err := r.GetEventsByProgramID(ctx, programID, &CampaignEventOption{WithUser: true})
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	// 3 sent events and 1 click of alice and bob, 1 pseudonymous click, 2
	// pseudonymous sends of carol and 1 training click
	if len(all.Rows) != 8 {
		t.Fatalf("events = %d, want 8", len(all.Rows))
	}
	for _, e := range all.Rows {
		if *e.CampaignID == *otherCamp || *e.CampaignID == *plainCamp {
			t.Fatalf("an event outside the program was listed: %+v", e)
		}
	}
	// one event type and one page
	clicks, err := r.GetEventsByProgramID(ctx, programID, &CampaignEventOption{
		QueryArgs:    &vo.QueryArgs{OrderBy: ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"), Limit: 2},
		EventTypeIDs: []string{clickID.String()},
	})
	if err != nil {
		t.Fatalf("click events: %v", err)
	}
	if len(clicks.Rows) != 2 || !clicks.HasNextPage {
		t.Fatalf("click page = %d rows, next %v, want 2 and a next page", len(clicks.Rows), clicks.HasNextPage)
	}
	// a search ORs its columns, it must still keep to the program
	searched, err := r.GetEventsByProgramID(ctx, programID, &CampaignEventOption{
		QueryArgs: &vo.QueryArgs{Search: "2"},
	})
	if err != nil {
		t.Fatalf("searched events: %v", err)
	}
	if len(searched.Rows) == 0 {
		t.Fatalf("a search on the event time should match the program events")
	}
	for _, e := range searched.Rows {
		if *e.CampaignID == *otherCamp || *e.CampaignID == *plainCamp {
			t.Fatalf("a search listed an event outside the program: %+v", e)
		}
	}
	// a sort column outside the allowlist is refused
	if _, err := r.GetEventsByProgramID(ctx, programID, &CampaignEventOption{
		QueryArgs: &vo.QueryArgs{OrderBy: "campaign_events.data; DROP TABLE campaigns"},
	}); err == nil {
		t.Fatalf("a sort column outside the allowlist must fail")
	}
}

// TestCampaignDeleteLockWaitBounded deletes a campaign whose row another
// transaction holds and does not let go: the delete gives up with a lock
// timeout instead of waiting, and the campaign is kept
func TestCampaignDeleteLockWaitBounded(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newWriteLockDB(t)
	ctx := context.Background()
	camp := ptrUUID()
	if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	if _, err := lockRowForWrite(tx, &database.Campaign{}, camp); err != nil {
		t.Fatalf("hold: %v", err)
	}
	start := time.Now()
	err := (&Campaign{DB: db}).DeleteByID(ctx, camp)
	if !isLockNotAvailable(err) {
		t.Fatalf("delete: %v, want a lock timeout", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("delete waited %s", took)
	}
	tx.Rollback()
	if n := countWhere(t, db, &database.Campaign{}, "id", camp); n != 1 {
		t.Fatalf("campaign rows %d, want 1", n)
	}
}

// campaignAllowDenyIDs returns the lists of a campaign, sorted
func campaignAllowDenyIDs(t *testing.T, db *gorm.DB, camp *uuid.UUID) []string {
	t.Helper()
	var ids []string
	if err := db.Model(&database.CampaignAllowDeny{}).Where("campaign_id = ?", camp).Pluck("allow_deny_id", &ids).Error; err != nil {
		t.Fatalf("lists: %v", err)
	}
	return sortedStrings(ids)
}

func sortedStrings(in []string) []string {
	out := append([]string{}, in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// withAllowDeny is a campaign update that sets only the lists
func withAllowDeny(ids ...*uuid.UUID) *model.Campaign {
	return &model.Campaign{AllowDenyIDs: nullable.NewNullableWithValue(ids)}
}

// TestCampaignAllowDenyReplace checks a list write that fails keeps the old
// lists, and on postgres that two edits at once end with one of the two
// sets, never both
func TestCampaignAllowDenyReplace(t *testing.T) {
	db := newWriteLockDB(t)
	if err := db.AutoMigrate(&database.CampaignAllowDeny{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	repo := &Campaign{DB: db}
	camp := ptrUUID()
	if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	old, a, b, c := addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db)
	if err := repo.UpdateByIDWith(ctx, camp, withAllowDeny(old), nil); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// the same list twice fails on the unique index of the links
	if err := repo.UpdateByIDWith(ctx, camp, withAllowDeny(a, a), nil); err == nil {
		t.Fatal("a duplicate list was stored")
	}
	if got, want := campaignAllowDenyIDs(t, db, camp), sortedIDs(old); !equalStrings(got, want) {
		t.Fatalf("lists after a failed write %v, want %v", got, want)
	}
	if !testdb.IsPostgres() {
		return
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Campaign{DB: tx}).UpdateByIDWith(ctx, camp, withAllowDeny(a, b), nil)
	}, func() error {
		return repo.UpdateByIDWith(ctx, camp, withAllowDeny(b, c), nil)
	})
	if err != nil {
		t.Fatalf("second edit: %v", err)
	}
	if got, want := campaignAllowDenyIDs(t, db, camp), sortedIDs(b, c); !equalStrings(got, want) {
		t.Fatalf("lists %v, want %v", got, want)
	}
}

// TestCampaignDeleteWhileEventInsertOpen deletes a campaign while a tracking
// event of it is saved in an open transaction: the delete waits for the event
// and removes it with the campaign, it does not fail on the foreign key
func TestCampaignDeleteWhileEventInsertOpen(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newWriteLockDB(t)
	ctx := context.Background()
	campaignID, eventType := ptrUUID(), ptrUUID()
	if err := db.Create(&database.Event{ID: eventType, CreatedAt: ptrNow(), Name: "click " + eventType.String()}).Error; err != nil {
		t.Fatalf("event type: %v", err)
	}
	if err := db.Create(&database.Campaign{ID: campaignID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Model(&database.CampaignEvent{}).Create(map[string]any{
			"id": ptrUUID().String(), "created_at": utils.NowRFC3339UTC(), "updated_at": utils.NowRFC3339UTC(),
			"data": "", "campaign_id": campaignID.String(), "event_id": eventType.String(),
		}).Error
	}, func() error {
		return (&Campaign{DB: db}).DeleteByID(ctx, campaignID)
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := countWhere(t, db, &database.Campaign{}, "id", campaignID); n != 0 {
		t.Fatalf("campaign left: %d", n)
	}
	if n := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", campaignID); n != 0 {
		t.Fatalf("events left: %d", n)
	}
}
