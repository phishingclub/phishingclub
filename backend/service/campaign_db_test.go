package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/lure"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/wneessen/go-mail"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TestScheduleWeekDaysWithLocalZone checks a campaign without a time zone
// sends on its week days in UTC also when the server zone is not UTC and the
// send window arrives in the server zone. Auckland is ahead of UTC, so its
// Tuesday morning is Monday evening in UTC.
func TestScheduleWeekDaysWithLocalZone(t *testing.T) {
	loc, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Skipf("no zone data: %v", err)
	}
	saved := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = saved })

	f := newPoolFixture(t)
	templateID := f.template(templateOpts{})
	groupID := f.group([]string{"a", "b", "c", "d", "e", "f"})
	campaignID := f.campaign([]uuid.UUID{templateID}, false, false)
	campaign := f.loadCampaign(campaignID, groupID)
	start := time.Date(2027, 3, 2, 10, 0, 0, 0, time.Local)
	campaign.SendStartAt = nullable.NewNullableWithValue(start)
	campaign.SendEndAt = nullable.NewNullableWithValue(start.AddDate(0, 0, 7))
	// Tuesday only, 09:00 to 17:00
	campaign.ConstraintWeekDays = nullable.NewNullableWithValue(*vo.NewCampaignWeekDaysMust(1 << 2))
	campaign.ConstraintStartTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("09:00"))
	campaign.ConstraintEndTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("17:00"))
	if err := f.svc.schedule(f.ctx, f.session, campaign); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	var rows []database.CampaignRecipient
	if err := f.db.Where("campaign_id = ?", campaignID).Find(&rows).Error; err != nil {
		t.Fatalf("read sends: %v", err)
	}
	if len(rows) != 6 {
		t.Fatalf("expected 6 sends, got %d", len(rows))
	}
	for _, row := range rows {
		at := row.SendAt.UTC()
		if at.Weekday() != time.Tuesday || at.Hour() < 9 || at.Hour() > 17 {
			t.Fatalf("a send must be on Tuesday 09:00 to 17:00 UTC, got %v", at)
		}
		if at.Before(start) {
			t.Fatalf("a send must not be before the start, got %v", at)
		}
	}
}

func TestManualCampaignStatsAudit(t *testing.T) {
	logger, buf := bufferLogger(zapcore.InfoLevel)
	c := &Campaign{Common: Common{Logger: logger}}
	other := adminSession(uuid.New(), data.RoleCompanyUser)
	id := uuid.New()
	if _, err := c.CreateManualCampaignStats(context.Background(), other, nil); err == nil {
		t.Fatal("expected a role without permissions to be refused")
	}
	if _, err := c.UpdateManualCampaignStats(context.Background(), other, &database.CampaignStats{ID: &id}); err == nil {
		t.Fatal("expected a role without permissions to be refused")
	}
	if err := c.DeleteManualCampaignStats(context.Background(), other, &id); err == nil {
		t.Fatal("expected a role without permissions to be refused")
	}
	out := buf.String()
	for _, name := range []string{"Campaign.CreateManualCampaignStats", "Campaign.UpdateManualCampaignStats", "Campaign.DeleteManualCampaignStats"} {
		if strings.Count(out, `"name":"`+name+`"`) != 1 {
			t.Errorf("%s: expected one denied event in %q", name, out)
		}
	}
	if strings.Count(out, `"result":"denied"`) != 3 {
		t.Fatalf("all three should be denied: %q", out)
	}
	if !strings.Contains(out, `"id":"`+id.String()+`"`) {
		t.Fatalf("update and delete should name the stats id: %q", out)
	}
}

func TestCampaignExportEventsAudit(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "export.db") + "?_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Campaign{}, &database.CampaignEvent{}, &database.Recipient{}); err != nil {
		t.Fatal(err)
	}
	auditLogger, buf := bufferLogger(zapcore.InfoLevel)
	c := &Campaign{
		Common:             Common{Logger: auditLogger},
		CampaignRepository: &repository.Campaign{DB: db},
	}
	ctx := context.Background()
	campaignID := uuid.New()
	// reading events checks the campaign is not owned by a program
	if err := db.Create(&database.Campaign{ID: &campaignID, Name: "export"}).Error; err != nil {
		t.Fatal(err)
	}
	q := &vo.QueryArgs{}

	if _, err := c.ExportEventsByCampaignID(ctx, adminSession(uuid.New(), data.RoleCompanyUser), &campaignID, q, nil, "submissions"); err == nil {
		t.Fatal("expected a role without permissions to be refused")
	}
	res, err := c.ExportEventsByCampaignID(ctx, adminSession(uuid.New(), data.RoleSuperAdministrator), &campaignID, q, nil, "events")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	ev := auditEventsNamed(t, buf.String(), "Campaign.ExportEvents")
	if len(ev) != 2 {
		t.Fatalf("expected 2 export events, got %d: %v", len(ev), ev)
	}
	d0, _ := ev[0]["details"].(map[string]any)
	d1, _ := ev[1]["details"].(map[string]any)
	if ev[0]["result"] != "denied" || d0["kind"] != "submissions" || d0["campaignId"] != campaignID.String() {
		t.Errorf("denied export: %v", ev[0])
	}
	if ev[1]["result"] != "success" || d1["kind"] != "events" || d1["rows"] != float64(len(res.Rows)) {
		t.Errorf("export: %v", ev[1])
	}
	// the read underneath stays unaudited on success
	if got := auditEventsNamed(t, buf.String(), "Campaign.GetEventsByCampaignID"); len(got) != 0 {
		t.Fatalf("the plain read should write nothing on success: %v", got)
	}
}

// newPauseResumeService builds a Campaign service with only the dependencies the
// pause and resume paths touch, on a temp database with the tables they read and
// write. It also registers the two lifecycle events in the id cache so the
// timeline event write finds an id.
func newPauseResumeService(t *testing.T) (*Campaign, *gorm.DB) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "pauseresume.db")
	db, err := testdb.OpenMigrated(t, dsn, testdb.Migration{Steps: []testdb.Step{
		testdb.AutoMigrate(
			&database.Campaign{},
			&database.CampaignLanguageRoute{},
			&database.CampaignRecipient{},
			&database.Recipient{},
			&database.CampaignEvent{},
			&database.Event{},
		),
	}})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	pausedID := uuid.New()
	resumedID := uuid.New()
	cache.EventIDByName[data.EVENT_CAMPAIGN_PAUSED] = &pausedID
	cache.EventIDByName[data.EVENT_CAMPAIGN_RESUMED] = &resumedID

	svc := &Campaign{
		Common:                      Common{Logger: zap.NewNop().Sugar()},
		CampaignRepository:          &repository.Campaign{DB: db},
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: db},
	}
	return svc, db
}

func authorizedSession(t *testing.T) *model.Session {
	t.Helper()
	uid := uuid.New()
	return &model.Session{
		IP: "127.0.0.1",
		User: &model.User{
			ID:   nullable.NewNullableWithValue(uid),
			Role: &model.Role{ID: uuid.New(), Name: data.RoleSuperAdministrator},
		},
	}
}

func unauthorizedSession(t *testing.T) *model.Session {
	t.Helper()
	uid := uuid.New()
	return &model.Session{
		IP: "127.0.0.1",
		User: &model.User{
			ID:   nullable.NewNullableWithValue(uid),
			Role: &model.Role{ID: uuid.New(), Name: data.RoleCompanyUser},
		},
	}
}

type seededCampaign struct {
	id          uuid.UUID
	recipientID []uuid.UUID
}

// seedCampaign writes a campaign row. sendStart/sendEnd nil makes it self
// managed. closeAt/anonymizeAt set the corresponding schedule dates.
func seedCampaign(t *testing.T, db *gorm.DB, sendStart, sendEnd, closeAt, anonymizeAt *time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	now := utils.NowRFC3339UTC()
	row := map[string]any{
		"id":         id,
		"created_at": now,
		"updated_at": now,
		"name":       "pause resume " + id.String(),
	}
	if sendStart != nil {
		row["send_start_at"] = utils.RFC3339UTC(*sendStart)
	}
	if sendEnd != nil {
		row["send_end_at"] = utils.RFC3339UTC(*sendEnd)
	}
	if closeAt != nil {
		row["close_at"] = utils.RFC3339UTC(*closeAt)
	}
	if anonymizeAt != nil {
		row["anonymize_at"] = utils.RFC3339UTC(*anonymizeAt)
	}
	if err := db.Model(&database.Campaign{}).Create(row).Error; err != nil {
		t.Fatalf("seed campaign: %v", err)
	}
	return id
}

// seedRecipient writes one campaign recipient. attempted marks it as already
// attempted (last_attempt_at set), which takes it out of the sendable set.
func seedRecipient(t *testing.T, db *gorm.DB, campaignID uuid.UUID, sendAt time.Time, attempted bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	now := utils.NowRFC3339UTC()
	row := map[string]any{
		"id":           id,
		"created_at":   now,
		"updated_at":   now,
		"campaign_id":  campaignID,
		"recipient_id": uuid.New(),
		"send_at":      utils.RFC3339UTC(sendAt),
		"self_managed": false,
	}
	if attempted {
		row["last_attempt_at"] = now
	}
	if err := db.Model(&database.CampaignRecipient{}).Create(row).Error; err != nil {
		t.Fatalf("seed recipient: %v", err)
	}
	return id
}

// markClosed sets closed_at so the guard that rejects acting on a closed
// campaign can be exercised.
func markClosed(t *testing.T, db *gorm.DB, campaignID uuid.UUID) {
	t.Helper()
	if err := db.Model(&database.Campaign{}).
		Where("id = ?", campaignID).
		Update("closed_at", utils.NowRFC3339UTC()).Error; err != nil {
		t.Fatalf("mark closed: %v", err)
	}
}

func countCampaignEvents(t *testing.T, db *gorm.DB, campaignID uuid.UUID, eventID *uuid.UUID) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND event_id = ?", campaignID, eventID).
		Count(&n).Error; err != nil {
		t.Fatalf("count events: %v", err)
	}
	return n
}

func pausedAtOf(t *testing.T, db *gorm.DB, campaignID uuid.UUID) *time.Time {
	t.Helper()
	var c database.Campaign
	if err := db.Where("id = ?", campaignID).First(&c).Error; err != nil {
		t.Fatalf("read campaign: %v", err)
	}
	return c.PausedAt
}

func TestPauseCampaignByID_Guards(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-2 * time.Hour)
	future := time.Now().Add(2 * time.Hour)

	t.Run("unauthorized is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, &past, &future, nil, nil)
		seedRecipient(t, db, id, future, false)
		err := svc.PauseCampaignByID(ctx, unauthorizedSession(t), &id)
		if !errors.Is(err, errs.ErrAuthorizationFailed) {
			t.Fatalf("want ErrAuthorizationFailed, got %v", err)
		}
	})

	t.Run("self managed is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, nil, nil, nil, nil) // no window = self managed
		seedRecipient(t, db, id, future, false)
		err := svc.PauseCampaignByID(ctx, authorizedSession(t), &id)
		if !errors.Is(err, errs.ErrCampaignCannotPause) {
			t.Fatalf("want ErrCampaignCannotPause, got %v", err)
		}
	})

	t.Run("not started is allowed", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		start := time.Now().Add(1 * time.Hour) // starts in the future
		id := seedCampaign(t, db, &start, &future, nil, nil)
		seedRecipient(t, db, id, future, false)
		if err := svc.PauseCampaignByID(ctx, authorizedSession(t), &id); err != nil {
			t.Fatalf("pause before start: %v", err)
		}
		if pausedAtOf(t, db, id) == nil {
			t.Fatalf("paused_at not set")
		}
	})

	t.Run("no remaining recipients is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, &past, &future, nil, nil)
		seedRecipient(t, db, id, past, true) // already attempted
		err := svc.PauseCampaignByID(ctx, authorizedSession(t), &id)
		if !errors.Is(err, errs.ErrCampaignNothingToSend) {
			t.Fatalf("want ErrCampaignNothingToSend, got %v", err)
		}
	})

	t.Run("closed campaign is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, &past, &future, nil, nil)
		seedRecipient(t, db, id, future, false)
		markClosed(t, db, id)
		err := svc.PauseCampaignByID(ctx, authorizedSession(t), &id)
		if !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
			t.Fatalf("want ErrCampaignAlreadyClosed, got %v", err)
		}
	})
}

func TestPauseCampaignByID_Success(t *testing.T) {
	ctx := context.Background()
	svc, db := newPauseResumeService(t)
	past := time.Now().Add(-2 * time.Hour)
	future := time.Now().Add(2 * time.Hour)
	id := seedCampaign(t, db, &past, &future, nil, nil)
	seedRecipient(t, db, id, future, false)
	session := authorizedSession(t)

	if err := svc.PauseCampaignByID(ctx, session, &id); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if pausedAtOf(t, db, id) == nil {
		t.Fatalf("paused_at was not set")
	}
	if n := countCampaignEvents(t, db, id, cache.EventIDByName[data.EVENT_CAMPAIGN_PAUSED]); n != 1 {
		t.Fatalf("want 1 paused event, got %d", n)
	}
	// pausing again is rejected
	if err := svc.PauseCampaignByID(ctx, session, &id); !errors.Is(err, errs.ErrCampaignAlreadyPaused) {
		t.Fatalf("double pause: want ErrCampaignAlreadyPaused, got %v", err)
	}
}

func TestResumeCampaignByID_Guards(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-2 * time.Hour)
	future := time.Now().Add(2 * time.Hour)
	session := authorizedSession(t)

	windowReq := func(start, end time.Time) *model.Campaign {
		return &model.Campaign{
			SendStartAt: nullable.NewNullableWithValue(start),
			SendEndAt:   nullable.NewNullableWithValue(end),
		}
	}

	t.Run("not paused is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, &past, &future, nil, nil)
		seedRecipient(t, db, id, future, false)
		err := svc.ResumeCampaignByID(ctx, session, &id, windowReq(time.Now().Add(time.Hour), time.Now().Add(3*time.Hour)))
		if !errors.Is(err, errs.ErrCampaignNotPaused) {
			t.Fatalf("want ErrCampaignNotPaused, got %v", err)
		}
	})

	t.Run("window past close date is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		closeAt := time.Now().Add(2 * time.Hour)
		id := seedCampaign(t, db, &past, &future, &closeAt, nil)
		seedRecipient(t, db, id, future, false)
		mustPause(t, svc, db, session, id)
		// window ends after the close date
		err := svc.ResumeCampaignByID(ctx, session, &id, windowReq(time.Now().Add(30*time.Minute), time.Now().Add(3*time.Hour)))
		if err == nil || !strings.Contains(err.Error(), "close date") {
			t.Fatalf("want a close date validation error, got %v", err)
		}
	})

	t.Run("window past anonymize date is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		anonAt := time.Now().Add(2 * time.Hour)
		id := seedCampaign(t, db, &past, &future, nil, &anonAt)
		seedRecipient(t, db, id, future, false)
		mustPause(t, svc, db, session, id)
		err := svc.ResumeCampaignByID(ctx, session, &id, windowReq(time.Now().Add(30*time.Minute), time.Now().Add(3*time.Hour)))
		if err == nil || !strings.Contains(err.Error(), "anonymize date") {
			t.Fatalf("want an anonymize date validation error, got %v", err)
		}
	})

	t.Run("finish before start names the end field", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, &past, &future, nil, nil)
		seedRecipient(t, db, id, future, false)
		mustPause(t, svc, db, session, id)
		err := svc.ResumeCampaignByID(ctx, session, &id, windowReq(time.Now().Add(3*time.Hour), time.Now().Add(1*time.Hour)))
		if err == nil || !strings.Contains(err.Error(), "after start") {
			t.Fatalf("want an end after start validation error, got %v", err)
		}
	})

	t.Run("closed campaign is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, &past, &future, nil, nil)
		seedRecipient(t, db, id, future, false)
		markClosed(t, db, id)
		err := svc.ResumeCampaignByID(ctx, session, &id, windowReq(time.Now().Add(time.Hour), time.Now().Add(3*time.Hour)))
		if !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
			t.Fatalf("want ErrCampaignAlreadyClosed, got %v", err)
		}
	})

	t.Run("paused with nothing to send is rejected", func(t *testing.T) {
		svc, db := newPauseResumeService(t)
		id := seedCampaign(t, db, &past, &future, nil, nil)
		seedRecipient(t, db, id, past, true) // only an attempted recipient remains
		// pause directly, since the pause guard would itself reject a campaign with
		// nothing to send, and we need a paused campaign to reach the resume guard
		if err := (&repository.Campaign{DB: db}).SetPausedByID(ctx, &id); err != nil {
			t.Fatalf("set paused: %v", err)
		}
		err := svc.ResumeCampaignByID(ctx, session, &id, windowReq(time.Now().Add(time.Hour), time.Now().Add(3*time.Hour)))
		if !errors.Is(err, errs.ErrCampaignNothingToSend) {
			t.Fatalf("want ErrCampaignNothingToSend, got %v", err)
		}
	})
}

func TestResumeCampaignByID_Reschedules(t *testing.T) {
	ctx := context.Background()
	svc, db := newPauseResumeService(t)
	session := authorizedSession(t)
	past := time.Now().Add(-2 * time.Hour)
	future := time.Now().Add(2 * time.Hour)
	id := seedCampaign(t, db, &past, &future, nil, nil)

	// three sendable recipients, all with send times in the past
	crIDs := []uuid.UUID{
		seedRecipient(t, db, id, past, false),
		seedRecipient(t, db, id, past.Add(time.Minute), false),
		seedRecipient(t, db, id, past.Add(2*time.Minute), false),
	}
	// one attempted recipient that must not be rescheduled
	attempted := seedRecipient(t, db, id, past, true)

	mustPause(t, svc, db, session, id)

	start := time.Now().Add(1 * time.Hour).Truncate(time.Minute)
	end := time.Now().Add(5 * time.Hour).Truncate(time.Minute)
	req := &model.Campaign{
		SendStartAt: nullable.NewNullableWithValue(start),
		SendEndAt:   nullable.NewNullableWithValue(end),
	}
	if err := svc.ResumeCampaignByID(ctx, session, &id, req); err != nil {
		t.Fatalf("resume: %v", err)
	}

	// paused flag cleared
	if pausedAtOf(t, db, id) != nil {
		t.Fatalf("paused_at should be cleared after resume")
	}
	// resumed event written
	if n := countCampaignEvents(t, db, id, cache.EventIDByName[data.EVENT_CAMPAIGN_RESUMED]); n != 1 {
		t.Fatalf("want 1 resumed event, got %d", n)
	}
	// every sendable recipient now sits inside the new window, and each gets its own
	// distinct time (a spread, not all clamped to one) which also guards the batch
	// loop against a shared-pointer capture bug writing the same id repeatedly
	seen := map[string]bool{}
	for _, crID := range crIDs {
		var row database.CampaignRecipient
		if err := db.Where("id = ?", crID).First(&row).Error; err != nil {
			t.Fatalf("read recipient: %v", err)
		}
		if row.SendAt == nil {
			t.Fatalf("recipient %s has no send time", crID)
		}
		got := row.SendAt.UTC()
		if got.Before(start.UTC().Add(-time.Second)) || got.After(end.UTC().Add(time.Second)) {
			t.Fatalf("recipient %s send time %s outside window [%s, %s]", crID, got, start.UTC(), end.UTC())
		}
		seen[got.Format(time.RFC3339)] = true
	}
	if len(seen) != len(crIDs) {
		t.Fatalf("want %d distinct send times across recipients, got %d (batch may not be assigning per recipient)", len(crIDs), len(seen))
	}
	// the attempted recipient keeps its old (past) send time
	var att database.CampaignRecipient
	if err := db.Where("id = ?", attempted).First(&att).Error; err != nil {
		t.Fatalf("read attempted: %v", err)
	}
	if att.SendAt == nil || !att.SendAt.UTC().Before(start.UTC()) {
		t.Fatalf("attempted recipient should keep its old send time, got %v", att.SendAt)
	}
}

// mustPause pauses a campaign and fails the test on error.
func mustPause(t *testing.T, svc *Campaign, db *gorm.DB, session *model.Session, id uuid.UUID) {
	t.Helper()
	if err := svc.PauseCampaignByID(context.Background(), session, &id); err != nil {
		t.Fatalf("pause setup: %v", err)
	}
}

// Resuming in Daily Slots mode must place every remaining recipient on a
// selected week day inside the daily time window, honoring the same scheduling
// options as creating a campaign. With a time zone the local hours are used,
// here 09:00-17:00 Los Angeles which crosses UTC midnight.
func TestResumeCampaignByID_DailySlots(t *testing.T) {
	la := vo.NewCampaignTimeZoneMust("America/Los_Angeles")
	cases := map[string]struct {
		recipients int
		tz         *vo.CampaignTimeZone
		window     func() (time.Time, time.Time)
	}{
		"utc": {4, nil, func() (time.Time, time.Time) {
			// a two week window starting tomorrow
			start := time.Now().UTC().Add(24 * time.Hour).Truncate(24 * time.Hour)
			return start, start.Add(14 * 24 * time.Hour).Add(-time.Minute)
		}},
		"time zone": {40, la, func() (time.Time, time.Time) {
			loc := la.Location()
			y, m, d := time.Now().In(loc).AddDate(0, 0, 1).Date()
			start := time.Date(y, m, d, 9, 0, 0, 0, loc)
			ey, em, ed := start.AddDate(0, 0, 13).Date()
			return start, time.Date(ey, em, ed, 17, 0, 0, 0, loc)
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			svc, db := newPauseResumeService(t)
			session := authorizedSession(t)
			past := time.Now().Add(-2 * time.Hour)
			future := time.Now().Add(2 * time.Hour)
			id := seedCampaign(t, db, &past, &future, nil, nil)
			crIDs := []uuid.UUID{}
			for i := 0; i < tc.recipients; i++ {
				crIDs = append(crIDs, seedRecipient(t, db, id, past.Add(time.Duration(i)*time.Minute), false))
			}
			mustPause(t, svc, db, session, id)

			// Mon..Fri, 09:00-17:00
			start, end := tc.window()
			req := &model.Campaign{
				SendStartAt:         nullable.NewNullableWithValue(start),
				SendEndAt:           nullable.NewNullableWithValue(end),
				ConstraintWeekDays:  nullable.NewNullableWithValue(*vo.NewCampaignWeekDaysMust(62)),
				ConstraintStartTime: nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("09:00")),
				ConstraintEndTime:   nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("17:00")),
			}
			loc := time.UTC
			if tc.tz != nil {
				req.ConstraintTimeZone = nullable.NewNullableWithValue(*tc.tz)
				loc = tc.tz.Location()
			}
			if err := svc.ResumeCampaignByID(ctx, session, &id, req); err != nil {
				t.Fatalf("resume daily slots: %v", err)
			}
			if pausedAtOf(t, db, id) != nil {
				t.Fatalf("paused_at should be cleared after resume")
			}
			for _, crID := range crIDs {
				var row database.CampaignRecipient
				if err := db.Where("id = ?", crID).First(&row).Error; err != nil {
					t.Fatalf("read recipient: %v", err)
				}
				if row.SendAt == nil {
					t.Fatalf("recipient %s has no send time", crID)
				}
				ts := row.SendAt.In(loc)
				if wd := int(ts.Weekday()); wd < 1 || wd > 5 {
					t.Fatalf("recipient %s scheduled on a weekend (%s)", crID, ts)
				}
				mins := ts.Hour()*60 + ts.Minute()
				if mins < 9*60 || mins > 17*60 {
					t.Fatalf("recipient %s scheduled outside 09:00-17:00 local (%s)", crID, ts)
				}
			}
		})
	}
}

// anonymizeRowsReference is the row by row anonymize that loads every row of
// the campaign, kept here to prove the paced set writes end in the same state
func anonymizeRowsReference(db *gorm.DB, campaignID uuid.UUID) error {
	var rows []database.CampaignRecipient
	if err := db.Where("campaign_id = ?", campaignID).Find(&rows).Error; err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, cr := range rows {
		if cr.RecipientID == nil {
			if cr.LureCode != nil || cr.MessageID != nil {
				if err := db.Model(&database.CampaignRecipient{}).Where("id = ?", cr.ID).
					Updates(map[string]any{"lure_code": nil, "message_id": nil, "updated_at": now}).Error; err != nil {
					return err
				}
			}
			continue
		}
		pseudonym := uuid.New()
		if cr.AnonymizedID != nil {
			pseudonym = *cr.AnonymizedID
		}
		if err := db.Model(&database.CampaignRecipient{}).Where("id = ?", cr.ID).
			Updates(map[string]any{"lure_code": nil, "message_id": nil, "updated_at": now}).Error; err != nil {
			return err
		}
		if err := db.Model(&database.CampaignRecipient{}).Where("id = ? AND anonymized_id IS NULL", cr.ID).
			Updates(map[string]any{"anonymized_id": pseudonym.String(), "updated_at": now}).Error; err != nil {
			return err
		}
		if cr.AnonymizedID != nil {
			continue
		}
		if err := db.Model(&database.CampaignEvent{}).Where("campaign_id = ? AND recipient_id = ?", campaignID, cr.RecipientID).
			Updates(map[string]any{
				"recipient_id": nil, "anonymized_id": pseudonym.String(),
				"user_agent": "anonymized", "ip_address": nil, "data": "anonymized", "updated_at": now,
			}).Error; err != nil {
			return err
		}
	}
	return db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", campaignID).
		Updates(map[string]any{"recipient_id": nil, "updated_at": now}).Error
}

// anonymizeSeed is one row kind of the seeded campaign
type anonymizeSeed struct {
	linked, pseudonym, events bool
	lure                      *string
	message                   *string
}

// seedAnonymizeCampaign writes the same rows and events into a database, so two
// databases seeded with the same ids can be compared after each path ran
func seedAnonymizeCampaign(t *testing.T, db *gorm.DB, campaignID uuid.UUID, ids []uuid.UUID, kinds []anonymizeSeed) {
	t.Helper()
	now := time.Now().UTC()
	db.Create(&database.Campaign{ID: &campaignID, CreatedAt: &now, UpdatedAt: &now, Name: "c"})
	rows := []*database.CampaignRecipient{}
	events := []*database.CampaignEvent{}
	eventID := uuid.MustParse("00000000-0000-0000-0000-0000000000e1")
	for i, id := range ids {
		k := kinds[i%len(kinds)]
		row := &database.CampaignRecipient{ID: &ids[i], CreatedAt: &now, UpdatedAt: &now, CampaignID: &campaignID, LureCode: k.lure, MessageID: k.message}
		if k.lure != nil && *k.lure != "" {
			code := fmt.Sprintf("%s%06d", *k.lure, i)
			row.LureCode = &code
		}
		// the person and pseudonym ids follow from the row id, so both
		// databases hold the same values
		recipient := uuid.NewSHA1(id, []byte("recipient"))
		pseudonym := uuid.NewSHA1(id, []byte("pseudonym"))
		if k.linked {
			row.RecipientID = &recipient
		}
		if k.pseudonym {
			row.AnonymizedID = &pseudonym
		}
		rows = append(rows, row)
		if k.events {
			for j := 0; j < 2; j++ {
				eid := uuid.NewSHA1(id, []byte{byte(j)})
				e := &database.CampaignEvent{ID: &eid, CreatedAt: &now, UpdatedAt: &now, CampaignID: &campaignID, EventID: &eventID, Data: "secret", UserAgent: "ua", IPAddress: "192.0.2.1"}
				if k.pseudonym {
					e.AnonymizedID = &pseudonym
				} else {
					e.RecipientID = &recipient
				}
				events = append(events, e)
			}
		}
	}
	if err := db.CreateInBatches(rows, 200).Error; err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	if err := db.CreateInBatches(events, 200).Error; err != nil {
		t.Fatalf("seed events: %v", err)
	}
}

// TestAnonymizeRowsMatchesRowByRow checks the paced anonymize of a campaign
// ends in the state the row by row anonymize left, for every kind of row, over
// more rows than one write chunk holds
func TestAnonymizeRowsMatchesRowByRow(t *testing.T) {
	code, empty, msg := "LC", "", "msg@example.com"
	kinds := []anonymizeSeed{
		{linked: true, events: true, lure: &code, message: &msg},                  // normal campaign row
		{linked: true, pseudonym: true, events: true, lure: &code, message: &msg}, // anonymous campaign row
		{linked: true}, // never sent
		{pseudonym: true, events: true, lure: &code, message: &msg}, // unlinked, code kept
		{pseudonym: true, lure: &empty, message: &msg},              // unlinked, empty code
		{pseudonym: true, message: &msg},                            // unlinked, no code
	}
	n := 3*repository.ProgramWriteChunk + 7
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.New()
	}
	campaignID := uuid.New()
	ref, got := newProgramServiceTest(t), newProgramServiceTest(t)
	seedAnonymizeCampaign(t, ref.db, campaignID, ids, kinds)
	seedAnonymizeCampaign(t, got.db, campaignID, ids, kinds)
	if err := anonymizeRowsReference(ref.db, campaignID); err != nil {
		t.Fatalf("reference: %v", err)
	}
	if err := got.svc.CampaignRecipientRepository.AnonymizeRowsOfCampaign(got.ctx, &campaignID); err != nil {
		t.Fatalf("paced: %v", err)
	}
	load := func(db *gorm.DB) (map[uuid.UUID]database.CampaignRecipient, map[uuid.UUID]database.CampaignEvent) {
		var rows []database.CampaignRecipient
		var events []database.CampaignEvent
		db.Where("campaign_id = ?", campaignID).Find(&rows)
		db.Where("campaign_id = ?", campaignID).Find(&events)
		rm, em := map[uuid.UUID]database.CampaignRecipient{}, map[uuid.UUID]database.CampaignEvent{}
		for _, r := range rows {
			rm[*r.ID] = r
		}
		for _, e := range events {
			em[*e.ID] = e
		}
		return rm, em
	}
	refRows, refEvents := load(ref.db)
	gotRows, gotEvents := load(got.db)
	str := func(s *string) string {
		if s == nil {
			return "<nil>"
		}
		return *s
	}
	// the pseudonym each row ends with, a fresh one is random in both paths
	refPseudonym, gotPseudonym := map[uuid.UUID]uuid.UUID{}, map[uuid.UUID]uuid.UUID{}
	for i, id := range ids {
		k := kinds[i%len(kinds)]
		r, g := refRows[id], gotRows[id]
		if r.RecipientID != nil || g.RecipientID != nil {
			t.Fatalf("row %d: person link kept, ref %v got %v", i, r.RecipientID, g.RecipientID)
		}
		if g.LureCode != nil || g.MessageID != nil {
			t.Fatalf("row %d: lure code %s or message id %s kept", i, str(g.LureCode), str(g.MessageID))
		}
		if str(r.LureCode) != str(g.LureCode) || str(r.MessageID) != str(g.MessageID) {
			t.Fatalf("row %d: lure %s/%s message %s/%s", i, str(r.LureCode), str(g.LureCode), str(r.MessageID), str(g.MessageID))
		}
		if (r.AnonymizedID == nil) != (g.AnonymizedID == nil) {
			t.Fatalf("row %d: pseudonym presence differs", i)
		}
		if k.pseudonym && *r.AnonymizedID != *g.AnonymizedID {
			t.Fatalf("row %d: an existing pseudonym must be kept", i)
		}
		if r.AnonymizedID != nil {
			refPseudonym[id], gotPseudonym[id] = *r.AnonymizedID, *g.AnonymizedID
		}
	}
	if len(refEvents) != len(gotEvents) {
		t.Fatalf("events: %d against %d", len(refEvents), len(gotEvents))
	}
	for i, id := range ids {
		if !kinds[i%len(kinds)].events {
			continue
		}
		for j := 0; j < 2; j++ {
			eid := uuid.NewSHA1(id, []byte{byte(j)})
			r, g := refEvents[eid], gotEvents[eid]
			if r.RecipientID != nil || g.RecipientID != nil {
				t.Fatalf("event of row %d keeps the person", i)
			}
			if r.AnonymizedID == nil || g.AnonymizedID == nil ||
				*r.AnonymizedID != refPseudonym[id] || *g.AnonymizedID != gotPseudonym[id] {
				t.Fatalf("event of row %d must carry the pseudonym of its row", i)
			}
			if r.Data != g.Data || r.UserAgent != g.UserAgent || r.IPAddress != g.IPAddress {
				t.Fatalf("event of row %d: data %q/%q ua %q/%q ip %q/%q", i, r.Data, g.Data, r.UserAgent, g.UserAgent, r.IPAddress, g.IPAddress)
			}
		}
	}
	// a second run finds nothing left and changes nothing
	if err := got.svc.CampaignRecipientRepository.AnonymizeRowsOfCampaign(got.ctx, &campaignID); err != nil {
		t.Fatalf("second run: %v", err)
	}
	again, _ := load(got.db)
	for id, r := range again {
		if r.AnonymizedID == nil || (gotRows[id].AnonymizedID != nil && *r.AnonymizedID != *gotRows[id].AnonymizedID) {
			t.Fatalf("a second run must keep every pseudonym")
		}
	}
}

// anonCampaign creates a campaign and sets fields on it. Times are written as
// the server writes them, RFC3339 in UTC.
func anonCampaign(p *programTest, fields map[string]any) uuid.UUID {
	p.t.Helper()
	now := time.Now().UTC()
	id := uuid.New()
	p.create(&database.Campaign{ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: "c-" + id.String()[:8]})
	if len(fields) > 0 {
		if err := p.db.Model(&database.Campaign{}).Where("id = ?", id).Updates(fields).Error; err != nil {
			p.t.Fatalf("set campaign fields: %v", err)
		}
	}
	return id
}

// ago is a time before now as the server stores it
func ago(d time.Duration) string {
	return utils.RFC3339UTC(time.Now().Add(-d))
}

// storedCampaign reads a campaign row
func storedCampaign(p *programTest, id uuid.UUID) database.Campaign {
	p.t.Helper()
	var row database.Campaign
	if err := p.db.Where("id = ?", id).First(&row).Error; err != nil {
		p.t.Fatalf("read campaign: %v", err)
	}
	return row
}

// TestCampaignDataAnonymizeAfterClose checks Anonymize Data can run again on
// a closed campaign whose last run was before the close, and is refused once
// it ran after the close, also when a later data anonymize date is set
func TestCampaignDataAnonymizeAfterClose(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	svc := p.svc.CampaignService

	ranBeforeClose := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "data_anonymized_at": ago(2 * time.Hour)})
	ranAfterClose := anonCampaign(p, map[string]any{"closed_at": ago(2 * time.Hour), "data_anonymized_at": ago(time.Hour)})
	ranAfterCloseDue := anonCampaign(p, map[string]any{
		"closed_at": ago(3 * time.Hour), "data_anonymized_at": ago(2 * time.Hour), "data_anonymize_at": ago(time.Hour),
	})
	open := anonCampaign(p, map[string]any{"data_anonymized_at": ago(time.Hour)})

	if err := svc.AnonymizeDataByID(p.ctx, session, &ranBeforeClose); err != nil {
		t.Fatalf("a run before the close must allow another run: %v", err)
	}
	if err := svc.AnonymizeDataByID(p.ctx, session, &ranAfterClose); !errors.Is(err, errs.ErrCampaignDataAlreadyAnonymized) {
		t.Fatalf("a run after the close must be refused, got %v", err)
	}
	if err := svc.AnonymizeDataByID(p.ctx, session, &ranAfterCloseDue); !errors.Is(err, errs.ErrCampaignDataAlreadyAnonymized) {
		t.Fatalf("a run after the close must be refused also with a date set, got %v", err)
	}
	if err := svc.AnonymizeDataByID(p.ctx, session, &open); err != nil {
		t.Fatalf("an open campaign must allow another run: %v", err)
	}
}

// TestGetReadyToDataAnonymizeAfterEarlierRun checks the data task picks a
// campaign whose data anonymize date passed after an earlier run before the
// close, and leaves out a date that already ran, a run after the close, a
// future date and an anonymized campaign
func TestGetReadyToDataAnonymizeAfterEarlierRun(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	ranBeforeDate := anonCampaign(p, map[string]any{
		"closed_at": ago(2 * time.Hour), "data_anonymized_at": ago(3 * time.Hour), "data_anonymize_at": ago(time.Hour),
	})
	ranAfterClose := anonCampaign(p, map[string]any{
		"closed_at": ago(3 * time.Hour), "data_anonymized_at": ago(2 * time.Hour), "data_anonymize_at": ago(time.Hour),
	})
	neverRan := anonCampaign(p, map[string]any{"closed_at": ago(4 * time.Hour), "data_anonymize_at": ago(time.Hour)})
	ranAfterDate := anonCampaign(p, map[string]any{
		"closed_at": ago(4 * time.Hour), "data_anonymize_at": ago(2 * time.Hour), "data_anonymized_at": ago(time.Hour),
	})
	future := anonCampaign(p, map[string]any{
		"closed_at": ago(4 * time.Hour), "data_anonymize_at": utils.RFC3339UTC(time.Now().Add(time.Hour)),
	})
	anonymized := anonCampaign(p, map[string]any{
		"closed_at": ago(4 * time.Hour), "data_anonymize_at": ago(time.Hour), "anonymized_at": ago(30 * time.Minute),
	})

	ready := func() map[uuid.UUID]bool {
		t.Helper()
		res, err := p.svc.CampaignRepository.GetReadyToDataAnonymize(p.ctx, &repository.CampaignOption{})
		if err != nil {
			t.Fatalf("ready to data anonymize: %v", err)
		}
		out := map[uuid.UUID]bool{}
		for _, c := range res.Rows {
			out[c.ID.MustGet()] = true
		}
		return out
	}
	got := ready()
	for id, want := range map[uuid.UUID]bool{
		ranBeforeDate: true, neverRan: true, ranAfterDate: false, ranAfterClose: false, future: false, anonymized: false,
	} {
		if got[id] != want {
			t.Fatalf("campaign %s: ready %v, want %v", id, got[id], want)
		}
	}
	// the task runs both and finds neither on the next run
	if err := p.svc.CampaignService.HandleDataAnonymizeCampaigns(p.ctx, session); err != nil {
		t.Fatalf("data anonymize task: %v", err)
	}
	got = ready()
	if got[ranBeforeDate] || got[neverRan] {
		t.Fatalf("campaigns that ran must not be ready again: %v", got)
	}
}

// TestScheduleAnonymize checks the anonymize date of a closed campaign can be
// set and cleared, and every refusal: not authorized, open, hidden program
// campaign, anonymous, anonymized, past, too far ahead, and data that was
// anonymized after the close
func TestScheduleAnonymize(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	svc := p.svc.CampaignService
	in := func(d time.Duration) *time.Time {
		v := time.Now().Add(d)
		return &v
	}

	// closed by hand before its planned close, the date is not held to the
	// later close date
	closed := anonCampaign(p, map[string]any{
		"closed_at": ago(time.Hour), "close_at": utils.RFC3339UTC(time.Now().Add(60 * 24 * time.Hour)),
	})
	if err := svc.ScheduleAnonymizeByID(p.ctx, unauthorizedSession(t), &closed, in(time.Hour)); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("an unauthorized session must be refused, got %v", err)
	}
	at := in(14 * 24 * time.Hour)
	if err := svc.ScheduleAnonymizeByID(p.ctx, session, &closed, at); err != nil {
		t.Fatalf("schedule anonymize: %v", err)
	}
	row := storedCampaign(p, closed)
	if row.AnonymizeAt == nil || !row.AnonymizeAt.Equal(at.UTC().Truncate(time.Minute)) {
		t.Fatalf("anonymize at = %v, want %v", row.AnonymizeAt, at.UTC().Truncate(time.Minute))
	}
	if row.AnonymizedAt != nil || row.DataAnonymizeAt != nil {
		t.Fatalf("only the anonymize date may be written: %+v", row)
	}
	// a future date is not picked by the anonymize task
	res, err := p.svc.CampaignRepository.GetReadyToAnonymize(p.ctx, &repository.CampaignOption{})
	if err != nil {
		t.Fatalf("ready to anonymize: %v", err)
	}
	for _, c := range res.Rows {
		if c.ID.MustGet() == closed {
			t.Fatal("a future anonymize date must not be ready")
		}
	}
	if err := svc.ScheduleAnonymizeByID(p.ctx, session, &closed, nil); err != nil {
		t.Fatalf("clear anonymize date: %v", err)
	}
	if row := storedCampaign(p, closed); row.AnonymizeAt != nil {
		t.Fatalf("the anonymize date must be cleared: %v", row.AnonymizeAt)
	}
	if err := svc.ScheduleAnonymizeByID(p.ctx, session, &closed, in(-time.Minute)); !isValidationError(err) {
		t.Fatalf("a past date must be refused, got %v", err)
	}
	if err := svc.ScheduleAnonymizeByID(p.ctx, session, &closed, in(6*365*24*time.Hour)); !isValidationError(err) {
		t.Fatalf("a date past 5 years must be refused, got %v", err)
	}

	open := anonCampaign(p, nil)
	if err := svc.ScheduleAnonymizeByID(p.ctx, session, &open, in(time.Hour)); !isValidationError(err) {
		t.Fatalf("an open campaign must be refused, got %v", err)
	}
	if row := storedCampaign(p, open); row.AnonymizeAt != nil {
		t.Fatal("an open campaign must not get a date")
	}

	programID := uuid.New()
	hidden := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "program_id": programID})
	if err := svc.ScheduleAnonymizeByID(p.ctx, session, &hidden, in(time.Hour)); err == nil {
		t.Fatal("a hidden program campaign must be refused")
	}
	if row := storedCampaign(p, hidden); row.AnonymizeAt != nil {
		t.Fatal("a hidden program campaign must not get a date")
	}

	anonymous := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "is_anonymous": true})
	if err := svc.ScheduleAnonymizeByID(p.ctx, session, &anonymous, in(time.Hour)); !isValidationError(err) {
		t.Fatalf("an anonymous campaign must be refused, got %v", err)
	}

	anonymized := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "anonymized_at": ago(time.Minute)})
	for _, onlyData := range []bool{false, true} {
		err := svc.scheduleAnonymize(p.ctx, session, &anonymized, in(time.Hour), onlyData)
		if !isValidationError(err) {
			t.Fatalf("an anonymized campaign must be refused (data %v), got %v", onlyData, err)
		}
	}

	// data: a run after the close leaves nothing to scrub, clearing works
	ranAfterClose := anonCampaign(p, map[string]any{
		"closed_at": ago(2 * time.Hour), "data_anonymized_at": ago(time.Hour), "data_anonymize_at": ago(3 * time.Hour),
	})
	if err := svc.ScheduleDataAnonymizeByID(p.ctx, session, &ranAfterClose, in(time.Hour)); !isValidationError(err) {
		t.Fatalf("data anonymized after the close must be refused, got %v", err)
	}
	if err := svc.ScheduleDataAnonymizeByID(p.ctx, session, &ranAfterClose, nil); err != nil {
		t.Fatalf("clearing the data date must be allowed: %v", err)
	}
	// data: a run before the close can be followed by a scheduled run, which
	// the data task picks once it is due
	ranBeforeClose := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "data_anonymized_at": ago(2 * time.Hour)})
	if err := svc.ScheduleDataAnonymizeByID(p.ctx, session, &ranBeforeClose, in(time.Hour)); err != nil {
		t.Fatalf("schedule data anonymize: %v", err)
	}
	if row := storedCampaign(p, ranBeforeClose); row.DataAnonymizeAt == nil || row.AnonymizeAt != nil {
		t.Fatalf("only the data date may be written: %+v", row)
	}
	// an anonymous campaign can still have its data date set
	if err := svc.ScheduleDataAnonymizeByID(p.ctx, session, &anonymous, in(time.Hour)); err != nil {
		t.Fatalf("schedule data anonymize on an anonymous campaign: %v", err)
	}
}

// TestCampaignUpdateRefusesClosed checks a closed campaign is not edited.
// A self managed campaign has no start time, so the start check does not
// stop it.
func TestCampaignUpdateRefusesClosed(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	closed := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour)})
	group := uuid.New()
	incoming := model.Campaign{}
	incoming.RecipientGroupIDs = nullable.NewNullableWithValue([]*uuid.UUID{&group})
	err := p.svc.CampaignService.UpdateByID(p.ctx, session, &closed, &incoming)
	if !isValidationError(err) || !strings.Contains(err.Error(), "a closed campaign can not be edited") {
		t.Fatalf("a closed campaign must be refused as closed, got %v", err)
	}
}

// TestAnonymizeTasksSkipCampaignNoLongerDue checks the anonymize tasks read
// the campaign again and leave it when its date was cleared or moved after
// the task listed it
func TestAnonymizeTasksSkipCampaignNoLongerDue(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	svc := p.svc.CampaignService
	future := utils.RFC3339UTC(time.Now().Add(time.Hour))

	moved := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "anonymize_at": future})
	if err := svc.anonymizeByID(p.ctx, session, &moved, true); !errors.Is(err, errAnonymizeNotDue) {
		t.Fatalf("a moved anonymize date must be skipped, got %v", err)
	}
	if row := storedCampaign(p, moved); row.AnonymizedAt != nil {
		t.Fatal("a campaign no longer due must not be anonymized")
	}
	cleared := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour)})
	if err := svc.anonymizeByID(p.ctx, session, &cleared, true); !errors.Is(err, errAnonymizeNotDue) {
		t.Fatalf("a cleared anonymize date must be skipped, got %v", err)
	}
	// still due runs, and an anonymous closed campaign is always due
	due := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "anonymize_at": ago(time.Minute)})
	if err := svc.anonymizeByID(p.ctx, session, &due, true); err != nil {
		t.Fatalf("a due campaign must be anonymized: %v", err)
	}
	if row := storedCampaign(p, due); row.AnonymizedAt == nil {
		t.Fatal("a due campaign must be anonymized")
	}
	anonymous := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "is_anonymous": true})
	if err := svc.anonymizeByID(p.ctx, session, &anonymous, true); err != nil {
		t.Fatalf("a closed anonymous campaign must be anonymized: %v", err)
	}
	// by hand the date does not matter
	byHand := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour)})
	if err := svc.AnonymizeByID(p.ctx, session, &byHand); err != nil {
		t.Fatalf("anonymize by hand: %v", err)
	}

	dataMoved := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "data_anonymize_at": future})
	if err := svc.anonymizeDataByID(p.ctx, session, &dataMoved, true); !errors.Is(err, errAnonymizeNotDue) {
		t.Fatalf("a moved data date must be skipped, got %v", err)
	}
	if row := storedCampaign(p, dataMoved); row.DataAnonymizedAt != nil {
		t.Fatal("data no longer due must not be anonymized")
	}
	dataDue := anonCampaign(p, map[string]any{"closed_at": ago(time.Hour), "data_anonymize_at": ago(time.Minute)})
	if err := svc.anonymizeDataByID(p.ctx, session, &dataDue, true); err != nil {
		t.Fatalf("due data must be anonymized: %v", err)
	}
}

// TestHandleLateEvents runs the late event sweep over an anonymized campaign
// with an event that still names a person: the event is moved off the person,
// the proxy sessions of the campaign end, one audit event is written, and a
// run within lateEventsEvery does nothing
func TestHandleLateEvents(t *testing.T) {
	f := newCloseReportSkipFixture(t)
	if err := f.db.AutoMigrate(&database.CampaignRecipient{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sessions := NewProxySessionManager(f.svc.Common)
	f.svc.ProxySessionManager = sessions
	campaignID := f.campaign(false)
	if err := f.svc.CampaignRepository.AddAnonymizedAt(f.ctx, &campaignID); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	recipientID, eventID := uuid.New(), uuid.New()
	now := utils.NowRFC3339UTC()
	if err := f.db.Model(&database.CampaignEvent{}).Create(map[string]any{
		"id": uuid.New().String(), "created_at": now, "updated_at": now,
		"campaign_id": campaignID.String(), "event_id": eventID.String(),
		"recipient_id": recipientID.String(), "ip_address": "198.51.100.9", "data": "secret", "metadata": "",
	}).Error; err != nil {
		t.Fatalf("event: %v", err)
	}
	sessions.StoreSession("s1", &ProxySession{ID: "s1", CampaignID: &campaignID, RecipientID: &recipientID})
	system, err := model.NewSystemSession()
	if err != nil {
		t.Fatalf("system session: %v", err)
	}
	if err := f.svc.HandleLateEvents(f.ctx, system); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var left int64
	if err := f.db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND (recipient_id IS NOT NULL OR ip_address IS NOT NULL)", campaignID).
		Count(&left).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if left != 0 {
		t.Fatalf("%d events still identify the person", left)
	}
	if _, ok := sessions.GetSession("s1"); ok {
		t.Fatal("the proxy session of the anonymized campaign stayed")
	}
	if n := strings.Count(f.audit.String(), "Campaign.HandleLateEvents"); n != 1 {
		t.Fatalf("sweep audit events %d, want 1", n)
	}
	// a second run right after is skipped
	if err := f.db.Model(&database.CampaignEvent{}).Where("campaign_id = ?", campaignID).
		Update("recipient_id", recipientID.String()).Error; err != nil {
		t.Fatalf("relink: %v", err)
	}
	if err := f.svc.HandleLateEvents(f.ctx, system); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if err := f.db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND recipient_id IS NOT NULL", campaignID).Count(&left).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if left != 1 {
		t.Fatal("a sweep ran again within its interval")
	}
	// a session without the permission is refused and audited as denied
	if err := f.svc.HandleLateEvents(f.ctx, unauthorizedSession(t)); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("unauthorized sweep: %v", err)
	}
	if n := strings.Count(f.audit.String(), `"result":"denied"`); n != 1 {
		t.Fatalf("denied audit events %d, want 1", n)
	}
}

// TestAnonymizeAfterOtherClose closes the campaign right after the anonymize
// read it as open, as a close task or a second click would: the anonymize
// takes the campaign as closed and goes on
func TestAnonymizeAfterOtherClose(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	svc := p.svc.CampaignService
	open := anonCampaign(p, nil)
	fired := false
	const name = "test:close_after_read"
	err := p.db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if fired || tx.Statement.Table != database.CAMPAIGN_TABLE {
			return
		}
		fired = true
		if err := p.db.Session(&gorm.Session{NewDB: true}).
			Model(&database.Campaign{}).
			Where("id = ?", open).
			Update("closed_at", ago(time.Second)).Error; err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { _ = p.db.Callback().Query().Remove(name) })
	if err := svc.AnonymizeByID(p.ctx, session, &open); err != nil {
		t.Fatalf("anonymize after another close: %v", err)
	}
	if !fired {
		t.Fatal("the campaign was not closed in between")
	}
	if row := storedCampaign(p, open); row.AnonymizedAt == nil {
		t.Fatal("the campaign was not anonymized")
	}
}

// TestCampaignCloseReplansProgramPeople checks a close of a hidden campaign
// that cancels unsent sends puts the people back on schedule: a completed
// person is made active again and an active person whose last planned send
// was cancelled is due again with that round
func TestCampaignCloseReplansProgramPeople(t *testing.T) {
	p := newProgramSenderTest(t)
	programID := p.program(model.ProgramLoopComplete)
	step1 := p.step(programID, 0, true)
	step2 := p.step(programID, 1, true)
	campaign1 := p.stepCampaign(programID, step1, 0)
	campaign2 := p.stepCampaign(programID, step2, 0)
	now := time.Now().UTC()
	interval := p.loadProgram(programID).IntervalOrDefault()

	// alice had both steps, the second is not sent yet, so she is completed
	alice := p.recipient("alice@example.com")
	ea := p.enroll(programID, alice, 0)
	p.sendAt(campaign1, alice, now.Add(-30*24*time.Hour), true)
	aliceSend := p.sendAt(campaign2, alice, now.Add(time.Hour), false)
	p.setEnrollment(ea.ID, map[string]any{
		"status": model.ProgramEnrollmentCompleted, "completed_at": now, "next_due_at": nil,
		"position": 2, "last_step_id": step2,
	})
	// bob had the second step planned and waits a whole round for the next one
	bob := p.recipient("bob@example.com")
	eb := p.enroll(programID, bob, 0)
	p.sendAt(campaign2, bob, now.Add(2*time.Hour), false)
	roundStart := now.Add(interval)
	p.setEnrollment(eb.ID, map[string]any{
		"round_start_at": roundStart, "next_due_at": roundStart.Add(time.Hour),
		"position": 1, "last_step_id": step2,
	})

	campaign, err := p.svc.CampaignRepository.GetByID(p.ctx, &campaign2, &repository.CampaignOption{IncludeProgramManaged: true})
	if err != nil {
		t.Fatalf("load campaign: %v", err)
	}
	if err := p.svc.CampaignService.closeCampaign(p.ctx, authorizedSession(t), &campaign2, campaign, "test"); err != nil {
		t.Fatalf("close: %v", err)
	}
	if row := p.campaignRecipient(aliceSend); row.CancelledAt == nil {
		t.Fatal("expected the unsent send cancelled by the close")
	}
	a := p.enrollment(ea.ID)
	if a.Status != model.ProgramEnrollmentActive || a.NextDueAt == nil || a.NextDueAt.After(now.Add(2*time.Hour)) {
		t.Fatalf("expected alice active and due at about the cancelled send, got %s due %v", a.Status, a.NextDueAt)
	}
	b := p.enrollment(eb.ID)
	if b.NextDueAt == nil || b.NextDueAt.After(now.Add(3*time.Hour)) {
		t.Fatalf("expected bob due at about the cancelled send, got %v", b.NextDueAt)
	}
	if b.RoundStartAt == nil || b.RoundStartAt.After(now.Add(time.Minute)) {
		t.Fatalf("expected bob to get the round of the cancelled send back, got %v", b.RoundStartAt)
	}
}

// closeReportSkipFixture is a Campaign service with only what the report
// delivery path reads before it builds a report, on a temp database
type closeReportSkipFixture struct {
	t         *testing.T
	ctx       context.Context
	db        *gorm.DB
	svc       *Campaign
	audit     interface{ String() string }
	companyID uuid.UUID
	groupID   uuid.UUID
	infoID    uuid.UUID
}

func newCloseReportSkipFixture(t *testing.T) *closeReportSkipFixture {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "reportskip.db") + "?_busy_timeout=5000"
	db, err := testdb.OpenMigrated(t, dsn, testdb.Migration{Steps: []testdb.Step{
		testdb.AutoMigrate(
			&database.Company{},
			&database.Option{},
			&database.Campaign{},
			&database.CampaignLanguageRoute{},
			&database.CampaignEvent{},
			&database.Event{},
			&database.Recipient{},
			&database.RecipientGroup{},
			&database.RecipientGroupRecipient{},
			&database.CompanyReportConfig{},
			&database.ReportSendLog{},
		),
	}})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	prev := cache.EventIDByName[data.EVENT_CAMPAIGN_INFO]
	t.Cleanup(func() { cache.EventIDByName[data.EVENT_CAMPAIGN_INFO] = prev })
	infoID := uuid.New()
	cache.EventIDByName[data.EVENT_CAMPAIGN_INFO] = &infoID

	auditLogger, buf := bufferLogger(zapcore.InfoLevel)
	f := &closeReportSkipFixture{
		t:      t,
		ctx:    context.Background(),
		db:     db,
		audit:  buf,
		infoID: infoID,
		svc: &Campaign{
			Common:                        Common{Logger: auditLogger, AuditLogger: auditLogger},
			CampaignRepository:            &repository.Campaign{DB: db},
			CompanyReportConfigRepository: &repository.CompanyReportConfig{DB: db},
			ReportSendLogRepository:       &repository.ReportSendLog{DB: db},
			RecipientGroupRepository:      &repository.RecipientGroup{DB: db},
			OptionService: &Option{
				Common:           Common{Logger: auditLogger},
				OptionRepository: &repository.Option{DB: db},
			},
		},
	}
	now := time.Now()
	optionID := uuid.New()
	f.create(&database.Option{ID: &optionID, Key: data.OptionKeyReportPDFEnabled, Value: "true"})
	f.companyID = uuid.New()
	f.create(&database.Company{ID: f.companyID, CreatedAt: &now, UpdatedAt: &now, Name: "reports", AssetsKey: "reports"})
	f.groupID = uuid.New()
	f.create(&database.RecipientGroup{ID: &f.groupID, CreatedAt: &now, UpdatedAt: &now, Name: "report readers", CompanyID: &f.companyID})
	return f
}

func (f *closeReportSkipFixture) create(row any) {
	f.t.Helper()
	if err := f.db.Create(row).Error; err != nil {
		f.t.Fatalf("insert %T: %v", row, err)
	}
}

// config writes the company report config. complete sets every field a
// delivery needs, otherwise the sender is left out
func (f *closeReportSkipFixture) config(sendOnFinish, complete bool) {
	f.t.Helper()
	now := time.Now()
	id := uuid.New()
	smtpID := uuid.New()
	row := &database.CompanyReportConfig{
		ID: &id, CreatedAt: &now, UpdatedAt: &now, CompanyID: &f.companyID,
		Enabled: true, SendOnFinish: sendOnFinish,
		RecipientGroupID: &f.groupID, SMTPConfigurationID: &smtpID,
	}
	if complete {
		row.SenderEmail = "reports@example.com"
	}
	f.create(row)
}

func (f *closeReportSkipFixture) campaign(isTest bool) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	now := utils.NowRFC3339UTC()
	if err := f.db.Model(&database.Campaign{}).Create(map[string]any{
		"id": id, "created_at": now, "updated_at": now, "closed_at": now,
		"name": "campaign " + id.String(), "company_id": f.companyID, "is_test": isTest,
	}).Error; err != nil {
		f.t.Fatalf("seed campaign: %v", err)
	}
	return id
}

func (f *closeReportSkipFixture) logs() []database.ReportSendLog {
	f.t.Helper()
	var rows []database.ReportSendLog
	if err := f.db.Find(&rows).Error; err != nil {
		f.t.Fatalf("read logs: %v", err)
	}
	return rows
}

func (f *closeReportSkipFixture) infoEvents(campaignID uuid.UUID) []database.CampaignEvent {
	f.t.Helper()
	var rows []database.CampaignEvent
	if err := f.db.Where("campaign_id = ? AND event_id = ?", campaignID, f.infoID).Find(&rows).Error; err != nil {
		f.t.Fatalf("read events: %v", err)
	}
	return rows
}

func (f *closeReportSkipFixture) lastSentAt() *time.Time {
	f.t.Helper()
	var row database.CompanyReportConfig
	if err := f.db.Where("company_id = ?", f.companyID).First(&row).Error; err != nil {
		f.t.Fatalf("read config: %v", err)
	}
	return row.LastSentAt
}

// TestCloseReportSkipsTestCampaign checks the automatic report of a closed
// test campaign is not sent, and the skip is written to the delivery log, the
// campaign events and the audit log
func TestCloseReportSkipsTestCampaign(t *testing.T) {
	f := newCloseReportSkipFixture(t)
	f.config(true, true)
	campaignID := f.campaign(true)

	if err := f.svc.SendCampaignReport(f.ctx, authorizedSession(t), &campaignID, false); err != nil {
		t.Fatalf("send: %v", err)
	}
	logs := f.logs()
	if len(logs) != 1 {
		t.Fatalf("expected one delivery log row, got %d", len(logs))
	}
	row := logs[0]
	if row.Status != "skipped" || row.Trigger != "on_finish" || row.ErrorMessage != reportSkippedTestCampaign {
		t.Fatalf("unexpected row: status %q trigger %q message %q", row.Status, row.Trigger, row.ErrorMessage)
	}
	if row.GroupName != "report readers" || row.SenderEmail != "reports@example.com" || row.RecipientCount != 0 {
		t.Fatalf("unexpected row: group %q sender %q count %d", row.GroupName, row.SenderEmail, row.RecipientCount)
	}
	if row.CampaignID == nil || *row.CampaignID != campaignID || row.CompanyID == nil || *row.CompanyID != f.companyID {
		t.Fatal("the row must name the campaign and its company")
	}
	events := f.infoEvents(campaignID)
	if len(events) != 1 || events[0].Data != "Automatic report skipped: "+reportSkippedTestCampaign {
		t.Fatalf("expected one info event with the reason, got %+v", events)
	}
	if f.lastSentAt() != nil {
		t.Fatal("a skipped report must not set last sent")
	}
	ev := auditEventsNamed(t, f.audit.String(), "Campaign.SendCampaignReport")
	if len(ev) != 1 || ev[0]["result"] != "success" {
		t.Fatalf("expected one success audit event, got %v", ev)
	}
	if d := eventDetails(t, ev[0]); d["outcome"] != "skipped" || d["onDemand"] != false {
		t.Fatalf("audit details: %v", d)
	}
}

// TestCloseReportSkipsTestCampaignBeforeConfigCheck checks a test campaign is
// logged as skipped, not failed, when the delivery config is incomplete, as
// nothing would be sent for it either way
func TestCloseReportSkipsTestCampaignBeforeConfigCheck(t *testing.T) {
	f := newCloseReportSkipFixture(t)
	f.config(true, false)
	campaignID := f.campaign(true)

	if err := f.svc.SendCampaignReport(f.ctx, authorizedSession(t), &campaignID, false); err != nil {
		t.Fatalf("send: %v", err)
	}
	logs := f.logs()
	if len(logs) != 1 || logs[0].Status != "skipped" || logs[0].GroupName != "report readers" || logs[0].SenderEmail != "" {
		t.Fatalf("expected one skipped row without a sender, got %+v", logs)
	}
	if len(f.infoEvents(campaignID)) != 1 {
		t.Fatal("expected one info event")
	}
}

// TestCloseReportTestCampaignWithoutSendOnFinish checks nothing is written for
// a test campaign when the company has not opted into sending on close
func TestCloseReportTestCampaignWithoutSendOnFinish(t *testing.T) {
	f := newCloseReportSkipFixture(t)
	f.config(false, true)
	campaignID := f.campaign(true)

	if err := f.svc.SendCampaignReport(f.ctx, authorizedSession(t), &campaignID, false); err != nil {
		t.Fatalf("send: %v", err)
	}
	if n := len(f.logs()); n != 0 {
		t.Fatalf("expected no delivery log row, got %d", n)
	}
	if n := len(f.infoEvents(campaignID)); n != 0 {
		t.Fatalf("expected no info event, got %d", n)
	}
}

// TestCloseReportOnDemandTestCampaignNotSkipped checks Send Report is not
// skipped for a test campaign. An incomplete config stops it at the config
// check, which only a delivery that is attempted reaches
func TestCloseReportOnDemandTestCampaignNotSkipped(t *testing.T) {
	f := newCloseReportSkipFixture(t)
	f.config(true, false)
	campaignID := f.campaign(true)

	if err := f.svc.SendCampaignReport(f.ctx, authorizedSession(t), &campaignID, true); err == nil {
		t.Fatal("expected the incomplete config to be refused")
	}
	logs := f.logs()
	if len(logs) != 1 || logs[0].Status != "failed" || logs[0].Trigger != "on_demand" {
		t.Fatalf("expected one failed on demand row, got %+v", logs)
	}
	if n := len(f.infoEvents(campaignID)); n != 0 {
		t.Fatalf("an on demand send must not add a skip event, got %d", n)
	}
}

// TestCloseReportReadyIgnoresTestCampaign checks a closing test campaign does
// not wait for a report browser, while a production one does
func TestCloseReportReadyIgnoresTestCampaign(t *testing.T) {
	f := newCloseReportSkipFixture(t)
	f.config(true, true)
	if f.svc.closeReportReady(f.campaign(true)) {
		t.Fatal("a test campaign needs no report browser")
	}
	if !f.svc.closeReportReady(f.campaign(false)) {
		t.Fatal("a production campaign with a complete config needs a report browser")
	}
}

// TestDashboardEventsAndStats checks the dashboard event list names a program
// event by its program and drops the hidden campaign, leaves anonymous program
// events out, filters on event type, and that the stats count paused
// campaigns and failed sends in the same scope. Both reads are refused
// without permission.
func TestDashboardEventsAndStats(t *testing.T) {
	p := newProgramServiceTest(t)
	failedID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED]
	if failedID == nil {
		id := uuid.New()
		failedID = &id
		cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED] = failedID
		t.Cleanup(func() { delete(cache.EventIDByName, data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED) })
	}
	closedID := cache.EventIDByName[data.EVENT_CAMPAIGN_CLOSED]
	companyA := uuid.New()
	alice := p.recipient("alice@example.com")
	now := time.Now().UTC()
	past := now.AddDate(0, 0, -2)

	campaign := func(programID *uuid.UUID, paused bool) uuid.UUID {
		id := uuid.New()
		row := &database.Campaign{ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: "c " + id.String(), CompanyID: &companyA, ProgramID: programID, SendStartAt: &past}
		if paused {
			row.PausedAt = &now
		}
		p.create(row)
		return id
	}
	event := func(campaignID uuid.UUID, eventID *uuid.UUID) {
		id := uuid.New()
		p.create(&database.CampaignEvent{ID: &id, CreatedAt: &now, UpdatedAt: &now, CampaignID: &campaignID, RecipientID: &alice, EventID: eventID})
	}
	program := p.statsProgram(&companyA, &past, &past, nil, nil)
	if err := p.db.Model(&database.Program{}).Where("id = ?", program).Update("name", "Quarterly").Error; err != nil {
		t.Fatalf("name program: %v", err)
	}
	anon := p.statsProgram(&companyA, &past, &past, nil, nil)
	if err := p.db.Model(&database.Program{}).Where("id = ?", anon).Update("is_anonymous", true).Error; err != nil {
		t.Fatalf("set anonymous: %v", err)
	}
	plain := campaign(nil, false)
	paused := campaign(nil, true)
	hidden := campaign(&program, false)
	anonHidden := campaign(&anon, false)
	event(plain, failedID)
	event(paused, failedID)
	event(hidden, failedID)
	event(hidden, closedID)
	event(anonHidden, failedID)

	svc := p.svc.CampaignService
	session := authorizedSession(t)
	q := func() *vo.QueryArgs {
		return &vo.QueryArgs{Limit: 50, OrderBy: repository.ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"), Desc: true}
	}
	page, err := svc.GetAllEvents(p.ctx, session, &companyA, q(), false, nil)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	if len(page.Rows) != 3 {
		t.Fatalf("expected 3 events, got %d", len(page.Rows))
	}
	programRows := 0
	for _, ev := range page.Rows {
		if ev.ProgramID == nil {
			continue
		}
		programRows++
		if *ev.ProgramID != program || ev.ProgramName != "Quarterly" {
			t.Fatalf("program event named %v %q", ev.ProgramID, ev.ProgramName)
		}
		if ev.CampaignID != nil || ev.Campaign != nil {
			t.Fatalf("hidden campaign leaked on a program event: %+v", ev.Campaign)
		}
	}
	if programRows != 1 {
		t.Fatalf("expected 1 program event, got %d", programRows)
	}
	filtered, err := svc.GetAllEvents(p.ctx, session, &companyA, q(), false, closedID)
	if err != nil || len(filtered.Rows) != 0 {
		t.Fatalf("closed is not a program recipient event, got %v (%v)", filtered, err)
	}

	stats, err := svc.GetStats(p.ctx, session, &companyA, false)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Paused != 1 || stats.Active != 1 || stats.FailedSending != 3 || stats.FailedSendingDays != FailedSendingDays {
		t.Fatalf("stats %+v", stats)
	}

	if _, err := svc.GetAllEvents(p.ctx, unauthorizedSession(t), nil, q(), false, nil); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("expected a refused event read, got %v", err)
	}
	if _, err := svc.GetStats(p.ctx, unauthorizedSession(t), nil, false); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("expected a refused stats read, got %v", err)
	}
}

// stampRecipient sets the language stamp of a person's row in a campaign
func (f *poolFixture) stampRecipient(campaignID, recipientID uuid.UUID, code string) {
	f.t.Helper()
	if err := f.db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND recipient_id = ?", campaignID.String(), recipientID.String()).
		Update("language", code).Error; err != nil {
		f.t.Fatalf("stamp: %v", err)
	}
}

func (f *poolFixture) campaignRowIDs(campaignID uuid.UUID) []uuid.UUID {
	f.t.Helper()
	var ids []string
	if err := f.db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ?", campaignID.String()).
		Pluck("id", &ids).Error; err != nil {
		f.t.Fatalf("read rows: %v", err)
	}
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		out = append(out, uuid.MustParse(id))
	}
	return out
}

// TestAnonymousLanguageGates checks that on an anonymous campaign with one
// template and two languages the per person language and the sent indicator
// are hidden and the email body is refused, while the template gate of the
// lure URL, which is the same in every language, stays open. With one
// language the views stay.
func TestAnonymousLanguageGates(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "de")

	mixed := f.campaign([]uuid.UUID{tmpl}, false, true)
	english := f.seedCampaignRecipient(mixed, &tmpl, true, "x")
	german := f.seedCampaignRecipient(mixed, &tmpl, true, "x")
	f.stampRecipient(mixed, english, "en")
	f.stampRecipient(mixed, german, "de")
	campaign := &model.Campaign{ID: nullable.NewNullableWithValue(mixed), IsAnonymous: nullable.NewNullableWithValue(true)}

	if hidden, err := f.svc.recipientTemplateHidden(f.ctx, campaign); err != nil || hidden {
		t.Fatalf("one template must not hide the template views: %v %v", hidden, err)
	}
	if hidden, err := f.svc.recipientContentHidden(f.ctx, campaign); err != nil || !hidden {
		t.Fatalf("two languages must hide the content views: %v %v", hidden, err)
	}
	result, err := f.svc.GetRecipientsByCampaignID(f.ctx, f.session, &mixed, &repository.CampaignRecipientOption{QueryArgs: &vo.QueryArgs{}})
	if err != nil || len(result.Rows) != 2 {
		t.Fatalf("list recipients: %v", err)
	}
	for _, row := range result.Rows {
		if !row.Language.IsNull() {
			t.Fatal("an anonymous campaign must not show a person's language")
		}
		if row.Sent {
			t.Fatal("an anonymous campaign with two languages must withhold the sent indicator")
		}
	}
	for _, crID := range f.campaignRowIDs(mixed) {
		crID := crID
		if _, err := f.svc.GetCampaignEmailBody(f.ctx, f.session, &crID); !errors.Is(err, errRecipientContentHidden) {
			t.Fatalf("email body: want hidden error, got %v", err)
		}
	}

	// one language keeps the sent indicator and the content views
	single := f.campaign([]uuid.UUID{tmpl}, false, true)
	one := f.seedCampaignRecipient(single, &tmpl, true, "x")
	f.stampRecipient(single, one, "de")
	// a row with no stamp counts as the template language
	f.seedCampaignRecipient(single, &tmpl, true, "x")
	if many, err := f.svc.CampaignRepository.HasLanguageGroupDataByCampaignID(f.ctx, &single); err != nil || !many {
		t.Fatalf("a row with no stamp is in the template language: %v %v", many, err)
	}
	if err := f.db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND language IS NULL", single.String()).
		Update("language", "de").Error; err != nil {
		t.Fatal(err)
	}
	singleCampaign := &model.Campaign{ID: nullable.NewNullableWithValue(single), IsAnonymous: nullable.NewNullableWithValue(true)}
	if hidden, err := f.svc.recipientContentHidden(f.ctx, singleCampaign); err != nil || hidden {
		t.Fatalf("one language must not hide the content views: %v %v", hidden, err)
	}
	result, err = f.svc.GetRecipientsByCampaignID(f.ctx, f.session, &single, &repository.CampaignRecipientOption{QueryArgs: &vo.QueryArgs{}})
	if err != nil || len(result.Rows) != 2 || !result.Rows[0].Sent {
		t.Fatalf("one language anonymous campaign lost the sent indicator: %v", err)
	}
}

// TestLanguageGroupDataFromRoutes checks routes that pick more than one
// language count before any row exists, and one language does not
func TestLanguageGroupDataFromRoutes(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "de")
	campaignID := f.campaign([]uuid.UUID{tmpl}, false, true)
	has := func() bool {
		t.Helper()
		many, err := f.svc.CampaignRepository.HasLanguageGroupDataByCampaignID(f.ctx, &campaignID)
		if err != nil {
			t.Fatal(err)
		}
		return many
	}
	f.route(campaignID, "country", "en", map[string]string{"england": "en"})
	if has() {
		t.Fatal("routes that pick one language are one language")
	}
	f.route(campaignID, "country", "en", map[string]string{"germany": "de"})
	if !has() {
		t.Fatal("routes that pick two languages must count")
	}
}

// TestLanguageGateFailsClosed checks the language gate hides the views when
// the language use can not be read
func TestLanguageGateFailsClosed(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en")
	campaignID := f.campaign([]uuid.UUID{tmpl}, false, true)
	if err := f.db.Migrator().DropTable(&database.CampaignLanguageRoute{}); err != nil {
		t.Fatal(err)
	}
	campaign := &model.Campaign{ID: nullable.NewNullableWithValue(campaignID), IsAnonymous: nullable.NewNullableWithValue(true)}
	if hidden, err := f.svc.recipientContentHidden(f.ctx, campaign); err == nil || !hidden {
		t.Fatalf("a failed read must hide the views: %v %v", hidden, err)
	}
}

// TestAnonymizeKeepsLanguageStamp guards the language stamp through
// anonymization, like department and position: results by language stay
// after a campaign or a person is anonymized. A change here must be
// deliberate.
func TestAnonymizeKeepsLanguageStamp(t *testing.T) {
	p := newProgramServiceTest(t)
	now := time.Now().UTC()
	campaignID := uuid.New()
	p.create(&database.Campaign{ID: &campaignID, CreatedAt: &now, UpdatedAt: &now, Name: "c"})
	rows := map[uuid.UUID]string{}
	people := []uuid.UUID{}
	for _, code := range []string{"de", "da", "en"} {
		code := code
		id, person := uuid.New(), uuid.New()
		p.create(&database.CampaignRecipient{
			ID: &id, CreatedAt: &now, UpdatedAt: &now, CampaignID: &campaignID,
			RecipientID: &person, Language: &code, SentAt: &now,
		})
		rows[id] = code
		people = append(people, person)
	}
	pseudonym := uuid.New()
	if err := p.svc.CampaignRecipientRepository.Anonymize(p.ctx, &campaignID, &people[0], &pseudonym); err != nil {
		t.Fatalf("anonymize person: %v", err)
	}
	if err := p.svc.CampaignRecipientRepository.AnonymizeRowsOfCampaign(p.ctx, &campaignID); err != nil {
		t.Fatalf("anonymize campaign: %v", err)
	}
	for id, code := range rows {
		var row database.CampaignRecipient
		if err := p.db.Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.RecipientID != nil {
			t.Fatal("the person link must be removed")
		}
		if row.Language == nil || *row.Language != code {
			t.Fatalf("anonymization must keep the language stamp %s", code)
		}
	}
}

// TestAnonymizedCampaignHidesLanguage checks that a named campaign with two
// languages lists each row's language and template until it is anonymized,
// and then lists no language, no template and no exact timing. A row whose
// recipient was removed from a named campaign shows no language but keeps
// its template.
func TestAnonymizedCampaignHidesLanguage(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "de")
	campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
	english := f.seedCampaignRecipient(campaignID, &tmpl, true, "x")
	german := f.seedCampaignRecipient(campaignID, &tmpl, true, "x")
	f.stampRecipient(campaignID, english, "en")
	f.stampRecipient(campaignID, german, "de")
	list := func() []*model.CampaignRecipient {
		t.Helper()
		result, err := f.svc.GetRecipientsByCampaignID(f.ctx, f.session, &campaignID, &repository.CampaignRecipientOption{
			QueryArgs: &vo.QueryArgs{OrderBy: "campaign_recipients.sent_at"},
		})
		if err != nil || len(result.Rows) != 2 {
			t.Fatalf("list recipients: %v", err)
		}
		return result.Rows
	}
	for _, row := range list() {
		if row.Language.IsNull() || row.TemplateID.IsNull() {
			t.Fatal("a named campaign shows each row's language and template")
		}
	}

	// the recipient of the German row is removed
	if err := f.svc.CampaignRecipientRepository.RemoveRecipientIDByRecipientID(f.ctx, &german); err != nil {
		t.Fatal(err)
	}
	for _, row := range list() {
		if rowHasRecipient(row) {
			if v, err := row.Language.Get(); err != nil || v != "en" {
				t.Fatal("a linked row keeps its language")
			}
			continue
		}
		if !row.Language.IsNull() {
			t.Fatal("a row with no recipient must not show its language")
		}
		if row.TemplateID.IsNull() {
			t.Fatal("a row with no recipient on a named campaign keeps its template")
		}
		if row.SentAt.IsNull() {
			t.Fatal("a row with no recipient on a named campaign keeps its send time")
		}
	}

	// the whole campaign is anonymized
	if err := f.svc.CampaignRecipientRepository.AnonymizeRowsOfCampaign(f.ctx, &campaignID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID.String()).
		Update("anonymized_at", time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range list() {
		if !row.Language.IsNull() {
			t.Fatal("an anonymized campaign must not show a row's language")
		}
		if !row.TemplateID.IsNull() || row.Template != nil {
			t.Fatal("an anonymized campaign with two languages must not show a row's template")
		}
		if !row.SentAt.IsNull() || !row.SendAt.IsNull() {
			t.Fatal("an anonymized campaign with two languages must not show exact send times")
		}
	}
}

// TestAnonymizedSingleLanguageHidesSendTimes checks that an anonymized
// campaign with one template and no languages lists no exact timing and
// orders its rows by the random row id, whatever order is asked for, so a
// row's send time and position can not be matched to the person it had
// before. A named campaign keeps the times and the asked order.
func TestAnonymizedSingleLanguageHidesSendTimes(t *testing.T) {
	f := newPoolFixture(t)
	tmpl := f.template(templateOpts{})
	campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 6; i++ {
		rid := f.seedCampaignRecipient(campaignID, &tmpl, true, "x")
		// each row gets its own send time, in the order the rows were made
		at := base.Add(time.Duration(i) * time.Minute)
		if err := f.db.Model(&database.CampaignRecipient{}).
			Where("campaign_id = ? AND recipient_id = ?", campaignID.String(), rid.String()).
			Updates(map[string]any{"sent_at": at, "send_at": at}).Error; err != nil {
			t.Fatal(err)
		}
	}
	list := func(orderBy string) []*model.CampaignRecipient {
		t.Helper()
		result, err := f.svc.GetRecipientsByCampaignID(f.ctx, f.session, &campaignID, &repository.CampaignRecipientOption{
			QueryArgs: &vo.QueryArgs{OrderBy: orderBy},
		})
		if err != nil || len(result.Rows) != 6 {
			t.Fatalf("list recipients: %v", err)
		}
		return result.Rows
	}
	named := list("campaign_recipients.sent_at")
	for i, row := range named {
		at, err := row.SentAt.Get()
		if err != nil {
			t.Fatal("a named campaign shows each row's send time")
		}
		if i > 0 {
			prev, _ := named[i-1].SentAt.Get()
			if at.Before(prev) {
				t.Fatal("a named campaign keeps the asked order")
			}
		}
	}

	if err := f.svc.CampaignRecipientRepository.AnonymizeRowsOfCampaign(f.ctx, &campaignID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID.String()).
		Update("anonymized_at", time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	ids := f.campaignRowIDs(campaignID)
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	for _, orderBy := range []string{"campaign_recipients.sent_at", "campaign_recipients.send_at", ""} {
		rows := list(orderBy)
		for i, row := range rows {
			if !row.SentAt.IsNull() || !row.SendAt.IsNull() || !row.LastAttemptAt.IsNull() || !row.CancelledAt.IsNull() {
				t.Fatal("an anonymized campaign must not show exact send times")
			}
			if !row.Language.IsNull() {
				t.Fatal("an anonymized campaign must not show a row's language")
			}
			if row.TemplateID.IsNull() {
				t.Fatal("an anonymized campaign with one template keeps the template")
			}
			id, err := row.ID.Get()
			if err != nil || id != ids[i] {
				t.Fatalf("an anonymized campaign orders rows by row id (order %q)", orderBy)
			}
		}
	}
}

// languageStatsCampaign stores a campaign on two templates, one written in
// English with a German row and one written in Danish. People: 3 stamped en,
// 1 with no stamp on the English template (counts as English), 4 stamped de,
// 2 with no stamp on the Danish template. Visits: 1 English, 1 German;
// a submit by the English person with no stamp.
func languageStatsCampaign(f *poolFixture, anonymous bool) uuid.UUID {
	f.t.Helper()
	english := f.languageTemplate("en", "de")
	danish := f.languageTemplate("da")
	campaignID := f.campaign([]uuid.UUID{english, danish}, false, anonymous)
	stamped := func(templateID uuid.UUID, code string) uuid.UUID {
		id := f.seedCampaignRecipient(campaignID, &templateID, true, "")
		if code != "" {
			f.stampRecipient(campaignID, id, code)
		}
		return id
	}
	en1 := stamped(english, "en")
	stamped(english, "en")
	stamped(english, "en")
	legacy := stamped(english, "")
	de1 := stamped(english, "de")
	for i := 0; i < 3; i++ {
		stamped(english, "de")
	}
	stamped(danish, "")
	stamped(danish, "")
	f.event(campaignID, en1, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	f.event(campaignID, legacy, data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA)
	f.event(campaignID, de1, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	return campaignID
}

func statsByCode(stats []model.CampaignGroupStat) map[string]model.CampaignGroupStat {
	out := map[string]model.CampaignGroupStat{}
	for _, s := range stats {
		out[s.GroupID] = s
	}
	return out
}

// TestGroupedStatsByLanguageNamed checks a normal campaign gets exact counts
// per language, a row with no stamp counted in its template language, named
// by the language and largest first
func TestGroupedStatsByLanguageNamed(t *testing.T) {
	f := newLanguagePoolFixture(t)
	campaignID := languageStatsCampaign(f, false)
	stats, err := f.svc.GetGroupedResultStats(f.ctx, f.session, &campaignID, repository.GroupedStatByLanguage)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 3 {
		t.Fatalf("want 3 languages, got %+v", stats)
	}
	by := statsByCode(stats)
	en, de, da := by["en"], by["de"], by["da"]
	if en.Total != 4 || en.Clicked != 1 || en.Submitted != 1 || en.Group != "English" {
		t.Fatalf("english: %+v", en)
	}
	if de.Total != 4 || de.Clicked != 1 || de.Group != "German" {
		t.Fatalf("german: %+v", de)
	}
	if da.Total != 2 || da.Clicked != 0 || da.Group != "Danish" {
		t.Fatalf("danish: %+v", da)
	}
	if stats[0].GroupID != "da" || stats[1].GroupID != "en" || stats[2].GroupID != "de" {
		t.Fatalf("groups must be ordered by language name, got %+v", stats)
	}
	if many, err := f.svc.HasLanguageGroupData(f.ctx, f.session, &campaignID); err != nil || !many {
		t.Fatalf("a campaign in three languages has language group data: %v %v", many, err)
	}
	if _, err := f.svc.HasLanguageGroupData(f.ctx, unauthorizedSession(t), &campaignID); err == nil {
		t.Fatal("the language group data check needs the permission")
	}
}

// TestGroupedStatsByLanguageAnonymous checks an anonymous campaign gets
// sizes only with groups under the floor merged, the same in the report
func TestGroupedStatsByLanguageAnonymous(t *testing.T) {
	f := newLanguagePoolFixture(t)
	campaignID := languageStatsCampaign(f, true)
	stats, err := f.svc.GetGroupedResultStats(f.ctx, f.session, &campaignID, repository.GroupedStatByLanguage)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stats {
		if s.Total < anonymityGroupFloor && !s.Suppressed {
			t.Fatalf("a group under the floor must be merged: %+v", s)
		}
		if !s.Suppressed && (s.Clicked != -1 || s.Submitted != -1 || s.Reported != -1) {
			t.Fatalf("an anonymous campaign shows sizes only: %+v", s)
		}
		if s.GroupID == "da" {
			t.Fatal("the small Danish group must not be shown on its own")
		}
	}
	report := f.svc.reportLanguageGroups(f.ctx, &campaignID, true)
	if len(report) != len(stats) {
		t.Fatalf("the report must group the same way, got %+v", report)
	}
	// ordered by name with the merged groups last, like a named campaign
	for i := range stats {
		if report[i].Group != stats[i].Group {
			t.Fatalf("the report must order the same way, got %+v and %+v", report, stats)
		}
		if i > 0 && stats[i].Group != OTHER_GROUP_LABEL && stats[i-1].Group > stats[i].Group {
			t.Fatalf("anonymous groups must be ordered by name, got %+v", stats)
		}
	}
	for i, s := range stats {
		if s.Group == OTHER_GROUP_LABEL && i != len(stats)-1 {
			t.Fatalf("merged groups must be last, got %+v", stats)
		}
	}
	for _, s := range report {
		if !s.Suppressed && s.Clicked != -1 {
			t.Fatalf("the report shows sizes only for an anonymous campaign: %+v", s)
		}
	}
}

// TestReportLanguageGroups checks the report gets results by language only
// when the recipients are in more than one language
func TestReportLanguageGroups(t *testing.T) {
	f := newLanguagePoolFixture(t)
	campaignID := languageStatsCampaign(f, false)
	groups := toReportGroupStats(f.svc.reportLanguageGroups(f.ctx, &campaignID, false))
	if len(groups) != 3 || groups[0].Group != "Danish" || groups[1].Group != "English" || groups[2].Group != "German" {
		t.Fatalf("report language groups by name: %+v", groups)
	}

	single := f.languageTemplate("en")
	one := f.campaign([]uuid.UUID{single}, false, false)
	f.seedCampaignRecipient(one, &single, true, "")
	f.seedCampaignRecipient(one, &single, true, "")
	if got := f.svc.reportLanguageGroups(f.ctx, &one, false); len(got) != 0 {
		t.Fatalf("a campaign in one language gets no language groups, got %+v", got)
	}
}

// TestLureCodeReclaimSkipsProgramSends checks a lure code held by a program
// send gives the plain conflict without reclaim, is never reclaimed, also
// when the reclaim is asked for, and that the refusal does not name the
// program. A code held by a normal campaign is
// still reclaimed.
func TestLureCodeReclaimSkipsProgramSends(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	campaignID := uuid.New()
	p.create(&database.Campaign{ID: &campaignID, CreatedAt: &now, UpdatedAt: &now, Name: "normal", SendStartAt: &past})
	target := p.send(campaignID, p.recipient("target@example.com"), false)

	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"name": "Secret program name"})
	hidden := p.stepCampaign(programID, p.step(programID, 0, true), 0)
	held := p.send(hidden, p.recipient("held@example.com"), true)
	programCode := lure.NewCustomCode("progcode").Display
	p.db.Model(&database.CampaignRecipient{}).Where("id = ?", held).Update("lure_code", programCode)

	// without reclaim the conflict is the plain one, with no detail on the
	// holder, as for a holder of another company
	plain, err := p.svc.CampaignService.SetLureCodeByCampaignRecipientID(p.ctx, session, &target, "progcode", false)
	if !errors.Is(err, ErrLureCodeTaken) || plain == nil || *plain != (LureCodeConflict{}) {
		t.Fatalf("a program send code must give the plain conflict, got %v %+v", err, plain)
	}
	conflict, err := p.svc.CampaignService.SetLureCodeByCampaignRecipientID(p.ctx, session, &target, "progcode", true)
	var ve errs.ValidationError
	if !errors.As(err, &ve) || conflict != nil {
		t.Fatalf("a program send code must be refused, got %v %+v", err, conflict)
	}
	if strings.Contains(err.Error(), "Secret") {
		t.Fatalf("the refusal must not name the program: %v", err)
	}
	if row := p.campaignRecipient(held); row.LureCode == nil || *row.LureCode != programCode {
		t.Fatalf("the program send must keep its code: %+v", row.LureCode)
	}

	other := uuid.New()
	p.create(&database.Campaign{ID: &other, CreatedAt: &now, UpdatedAt: &now, Name: "other", SendStartAt: &past})
	holder := p.send(other, p.recipient("holder@example.com"), true)
	normalCode := lure.NewCustomCode("normcode").Display
	p.db.Model(&database.CampaignRecipient{}).Where("id = ?", holder).Update("lure_code", normalCode)
	if _, err := p.svc.CampaignService.SetLureCodeByCampaignRecipientID(p.ctx, session, &target, "normcode", true); err != nil {
		t.Fatalf("a normal campaign code must be reclaimed: %v", err)
	}
	if row := p.campaignRecipient(holder); row.LureCode != nil {
		t.Fatalf("the previous holder must lose the code")
	}
	if row := p.campaignRecipient(target); row.LureCode == nil || *row.LureCode != normalCode {
		t.Fatalf("the target must hold the code: %+v", row.LureCode)
	}
}

// newSendRaceTest is a test with a campaign and due rows, each for a real
// recipient, so the due read of the sender loads them with their recipient
func newSendRaceTest(t *testing.T, rows int) (*programTest, uuid.UUID, []uuid.UUID) {
	t.Helper()
	p := newProgramLifecycleTest(t)
	for _, name := range []string{
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT,
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED,
		data.EVENT_CAMPAIGN_RECIPIENT_CANCELLED,
	} {
		if cache.EventIDByName[name] == nil {
			id := uuid.New()
			cache.EventIDByName[name] = &id
		}
		cache.EventNameByID[cache.EventIDByName[name].String()] = name
	}
	campaignID := seedCampaign(t, p.db, nil, nil, nil, nil)
	return p, campaignID, addDueRows(p, campaignID, rows)
}

// addDueRows adds rows to the campaign that are due, each for a real
// recipient
func addDueRows(p *programTest, campaignID uuid.UUID, rows int) []uuid.UUID {
	t := p.t
	t.Helper()
	ids := []uuid.UUID{}
	for i := 0; i < rows; i++ {
		recipientID := p.recipient(uuid.New().String() + "@example.com")
		id := uuid.New()
		now := utils.NowRFC3339UTC()
		if err := p.db.Model(&database.CampaignRecipient{}).Create(map[string]any{
			"id":           id,
			"created_at":   now,
			"updated_at":   now,
			"campaign_id":  campaignID,
			"recipient_id": recipientID,
			"send_at":      utils.RFC3339UTC(time.Now().Add(-time.Minute)),
			"self_managed": false,
		}).Error; err != nil {
			t.Fatalf("seed row: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

// readBatch reads the due rows the way SendNextBatch does
func readBatch(p *programTest) map[uuid.UUID]*model.CampaignRecipient {
	p.t.Helper()
	rows, err := p.svc.CampaignRecipientRepository.GetUnsendRecipientsForSending(
		p.ctx, 1000, &repository.CampaignRecipientOption{WithRecipient: true},
	)
	if err != nil {
		p.t.Fatalf("read batch: %v", err)
	}
	out := map[uuid.UUID]*model.CampaignRecipient{}
	for _, r := range rows {
		out[r.ID.MustGet()] = r
	}
	return out
}

// TestSenderSkipsRowCancelledAfterBatchRead checks a row cancelled, paused or
// sent after the batch was read is not claimed for sending and keeps what the
// other writer set, while a row still due is claimed once
func TestSenderSkipsRowCancelledAfterBatchRead(t *testing.T) {
	p, _, ids := newSendRaceTest(t, 3)
	c := p.svc.CampaignService
	batch := readBatch(p)
	if len(batch) != 3 {
		t.Fatalf("all rows must be due, got %d", len(batch))
	}
	cancelled, due, sent := ids[0], ids[1], ids[2]

	// other writers change rows while the earlier campaigns of the batch send
	if err := c.CampaignRecipientRepository.Cancel(p.ctx, []*uuid.UUID{&cancelled}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := c.CampaignRecipientRepository.SetSentAtByID(p.ctx, &sent, time.Now()); err != nil {
		t.Fatalf("set sent: %v", err)
	}

	claimed, err := c.claimForSending(p.ctx, batch[cancelled])
	if err != nil || claimed {
		t.Fatalf("a cancelled row must not be claimed: %v %v", claimed, err)
	}
	row := p.campaignRecipient(cancelled)
	if row.CancelledAt == nil || row.LastAttemptAt != nil || row.SentAt != nil {
		t.Fatalf("a cancelled row must stay cancelled and untried: %+v", row)
	}
	claimed, err = c.claimForSending(p.ctx, batch[sent])
	if err != nil || claimed {
		t.Fatalf("a sent row must not be claimed again: %v %v", claimed, err)
	}
	claimed, err = c.claimForSending(p.ctx, batch[due])
	if err != nil || !claimed {
		t.Fatalf("a due row must be claimed: %v %v", claimed, err)
	}
	if p.campaignRecipient(due).LastAttemptAt == nil {
		t.Fatal("a claimed row must have its last attempt time set")
	}
	claimed, err = c.claimForSending(p.ctx, batch[due])
	if err != nil || claimed {
		t.Fatalf("a row must only be claimed once: %v %v", claimed, err)
	}

	// a pause after the read holds the rows not yet claimed
	p2, campaign2, ids2 := newSendRaceTest(t, 1)
	batch2 := readBatch(p2)
	if err := p2.db.Model(&database.Campaign{}).Where("id = ?", campaign2).
		Update("paused_at", utils.NowRFC3339UTC()).Error; err != nil {
		t.Fatalf("pause: %v", err)
	}
	claimed, err = p2.svc.CampaignService.claimForSending(p2.ctx, batch2[ids2[0]])
	if err != nil || claimed {
		t.Fatalf("a row of a paused campaign must not be claimed: %v %v", claimed, err)
	}
	if row := p2.campaignRecipient(ids2[0]); row.LastAttemptAt != nil || row.CancelledAt != nil {
		t.Fatalf("a held row must stay due for the resume: %+v", row)
	}

	// a row moved later after the read, as a resume spreads the sends again,
	// waits for its new time
	p4, _, ids4 := newSendRaceTest(t, 2)
	batch4 := readBatch(p4)
	moved, disabled := ids4[0], ids4[1]
	if err := p4.db.Model(&database.CampaignRecipient{}).Where("id = ?", moved).
		Update("send_at", utils.RFC3339UTC(time.Now().Add(time.Hour))).Error; err != nil {
		t.Fatalf("move: %v", err)
	}
	claimed, err = p4.svc.CampaignService.claimForSending(p4.ctx, batch4[moved])
	if err != nil || claimed {
		t.Fatalf("a row moved later must not be claimed: %v %v", claimed, err)
	}
	// a person disabled by SCIM after the read gets nothing
	disabledRecipient := batch4[disabled].RecipientID.MustGet()
	if err := p4.db.Model(&database.Recipient{}).Where("id = ?", disabledRecipient).
		Update("scim_soft_deleted_at", utils.NowRFC3339UTC()).Error; err != nil {
		t.Fatalf("disable: %v", err)
	}
	claimed, err = p4.svc.CampaignService.claimForSending(p4.ctx, batch4[disabled])
	if err != nil || claimed {
		t.Fatalf("a row of a disabled person must not be claimed: %v %v", claimed, err)
	}

	// a row whose recipient was deleted after the read is not sent
	p3, _, ids3 := newSendRaceTest(t, 1)
	batch3 := readBatch(p3)
	recipientID := batch3[ids3[0]].RecipientID.MustGet()
	if err := p3.svc.CampaignRecipientRepository.RemoveRecipientIDByRecipientID(p3.ctx, &recipientID); err != nil {
		t.Fatalf("remove recipient: %v", err)
	}
	claimed, err = p3.svc.CampaignService.claimForSending(p3.ctx, batch3[ids3[0]])
	if err != nil || claimed {
		t.Fatalf("a row with its recipient removed must not be claimed: %v %v", claimed, err)
	}
}

// TestSaveSendingResultKeepsOtherWriters checks the result of a send writes
// only the sent time, so what another writer changed during the send is kept
func TestSaveSendingResultKeepsOtherWriters(t *testing.T) {
	p, _, ids := newSendRaceTest(t, 2)
	c := p.svc.CampaignService
	batch := readBatch(p)
	for _, id := range ids {
		claimed, err := c.claimForSending(p.ctx, batch[id])
		if err != nil || !claimed {
			t.Fatalf("claim: %v %v", claimed, err)
		}
	}
	okID, failedID := ids[0], ids[1]

	// during the send the recipient is deleted, the row gets a pseudonym and is
	// cancelled by a close
	recipientID := batch[okID].RecipientID.MustGet()
	if err := c.CampaignRecipientRepository.RemoveRecipientIDByRecipientID(p.ctx, &recipientID); err != nil {
		t.Fatalf("remove recipient: %v", err)
	}
	pseudonym := uuid.New()
	if err := p.db.Model(&database.CampaignRecipient{}).Where("id IN ?", ids).
		Update("anonymized_id", pseudonym).Error; err != nil {
		t.Fatalf("set pseudonym: %v", err)
	}
	if err := c.CampaignRecipientRepository.Cancel(p.ctx, []*uuid.UUID{&failedID}); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	if err := c.saveSendingResult(p.ctx, batch[okID], nil); err != nil {
		t.Fatalf("save sent: %v", err)
	}
	if err := c.saveSendingResult(p.ctx, batch[failedID], errors.New("refused")); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	row := p.campaignRecipient(okID)
	if row.SentAt == nil || row.LastAttemptAt == nil {
		t.Fatalf("a sent row must have its sent time: %+v", row)
	}
	if row.RecipientID != nil {
		t.Fatal("the result must not restore a removed recipient")
	}
	if row.AnonymizedID == nil || *row.AnonymizedID != pseudonym {
		t.Fatal("the result must keep the pseudonym set during the send")
	}
	failed := p.campaignRecipient(failedID)
	if failed.CancelledAt == nil || failed.SentAt != nil {
		t.Fatalf("a failed send must keep a cancel made during the send: %+v", failed)
	}
	if failed.AnonymizedID == nil || *failed.AnonymizedID != pseudonym {
		t.Fatal("a failed send must keep the pseudonym set during the send")
	}
	if failed.RecipientID == nil {
		t.Fatal("a failed send must keep its recipient")
	}
}

// TestSendNextBatchRestsFailingCampaign checks a campaign whose send stops
// with an error and leaves its rows due is left out of the next batches for
// a while, so its rows can not fill every batch
func TestSendNextBatchRestsFailingCampaign(t *testing.T) {
	p, campaignID, ids := newSendRaceTest(t, 2)
	c := p.svc.CampaignService
	// the test campaign has no template, so its send stops before any row
	// is touched
	if err := c.SendNextBatch(p.ctx, authorizedSession(t)); err == nil {
		t.Fatal("a campaign with no template must fail the send")
	}
	for _, id := range ids {
		if row := p.campaignRecipient(id); row.LastAttemptAt != nil || row.CancelledAt != nil {
			t.Fatalf("the rows stay due: %+v", row)
		}
	}
	now := time.Now()
	resting := c.restingCampaigns(now)
	if len(resting) != 1 || *resting[0] != campaignID {
		t.Fatalf("the failing campaign must rest, got %v", resting)
	}
	// another campaign due at the same time is still read
	other := seedRecipient(t, p.db, seedCampaign(t, p.db, nil, nil, nil, nil), now.Add(-time.Minute), false)
	rows, err := c.CampaignRecipientRepository.GetUnsendRecipientsForSending(
		p.ctx, 1000, &repository.CampaignRecipientOption{ExcludeCampaignIDs: resting},
	)
	if err != nil {
		t.Fatalf("read batch: %v", err)
	}
	if len(rows) != 1 || rows[0].ID.MustGet() != other {
		t.Fatalf("only the other campaign must be read while the first rests, got %d rows", len(rows))
	}
	// the rest ends
	if got := c.restingCampaigns(now.Add(campaignSendRest)); len(got) != 0 {
		t.Fatalf("the rest must end, got %v", got)
	}
}

// TestBuildFailureSavesFailedSend checks a row whose message can not be built
// gets a failed send event with the reason, is not read again by the sender,
// and does not stop the other rows of the batch
func TestBuildFailureSavesFailedSend(t *testing.T) {
	p, campaignID, ids := newSendRaceTest(t, 3)
	c := p.svc.CampaignService
	batch := readBatch(p)
	rows := []*model.CampaignRecipient{batch[ids[0]], batch[ids[1]], batch[ids[2]]}
	broken := ids[1]

	messages, byAddress, err := c.claimAndBuildMessages(p.ctx, rows,
		func(cr *model.CampaignRecipient) (*mail.Msg, error) {
			if cr.ID.MustGet() == broken {
				return nil, errors.New("subject does not parse")
			}
			m := mail.NewMsg()
			if err := m.To(cr.Recipient.Email.MustGet().String()); err != nil {
				return nil, err
			}
			return m, nil
		},
	)
	if err != nil {
		t.Fatalf("a build failure must not stop the send: %v", err)
	}
	if len(messages) != 2 || len(byAddress) != 2 {
		t.Fatalf("the other rows must still be sent, got %d messages", len(messages))
	}
	for _, cr := range byAddress {
		if cr.ID.MustGet() == broken {
			t.Fatal("the broken row must not be mapped to a message")
		}
	}

	row := p.campaignRecipient(broken)
	if row.LastAttemptAt == nil || row.SentAt != nil || row.CancelledAt != nil {
		t.Fatalf("the broken row must be tried, not sent and not cancelled: %+v", row)
	}
	var events []database.CampaignEvent
	failedEventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED]
	if err := p.db.Where("campaign_id = ? AND event_id = ?", campaignID, failedEventID).
		Find(&events).Error; err != nil {
		t.Fatalf("load events: %v", err)
	}
	recipientID := batch[broken].RecipientID.MustGet()
	if len(events) != 1 || events[0].RecipientID == nil || *events[0].RecipientID != recipientID {
		t.Fatalf("one failed send event for the broken row, got %+v", events)
	}
	if events[0].Data != "subject does not parse" {
		t.Fatalf("the failed send event must hold the reason, got %q", events[0].Data)
	}

	// the sender never reads the broken row again
	if _, ok := readBatch(p)[broken]; ok {
		t.Fatal("a failed row must not be tried again")
	}
}

// TestBuildFailuresInARowStop checks rows that keep failing to build stop the
// group after buildFailureLimit rows, so a failure that is not about the person
// only fails a few rows. The messages built before stay in the result to be
// sent and the rows not reached stay due.
func TestBuildFailuresInARowStop(t *testing.T) {
	p, campaignID, ids := newSendRaceTest(t, 6)
	c := p.svc.CampaignService
	batch := readBatch(p)
	rows := make([]*model.CampaignRecipient, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, batch[id])
	}
	built := ids[0]

	messages, byAddress, err := c.claimAndBuildMessages(p.ctx, rows,
		func(cr *model.CampaignRecipient) (*mail.Msg, error) {
			if cr.ID.MustGet() != built {
				return nil, errors.New("attachment file is gone")
			}
			m := mail.NewMsg()
			if err := m.To(cr.Recipient.Email.MustGet().String()); err != nil {
				return nil, err
			}
			return m, nil
		},
	)
	if err == nil {
		t.Fatal("failures in a row must stop the group with an error")
	}
	if len(messages) != 1 || byAddress[messages[0].GetToString()[0]].ID.MustGet() != built {
		t.Fatal("the message built before the stop must be returned to be sent")
	}
	for _, id := range ids[1 : 1+buildFailureLimit] {
		if row := p.campaignRecipient(id); row.LastAttemptAt == nil || row.SentAt != nil {
			t.Fatalf("a row that failed to build must be tried and not sent: %+v", row)
		}
	}
	var failed int64
	if err := p.db.Model(&database.CampaignEvent{}).Where("campaign_id = ? AND event_id = ?",
		campaignID, cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED]).
		Count(&failed).Error; err != nil {
		t.Fatalf("count events: %v", err)
	}
	if failed != buildFailureLimit {
		t.Fatalf("only %d rows may fail before the stop, got %d", buildFailureLimit, failed)
	}
	due := readBatch(p)
	for _, id := range ids[1+buildFailureLimit:] {
		if _, ok := due[id]; !ok {
			t.Fatal("a row not reached before the stop must stay due")
		}
	}
	if len(due) != len(ids)-1-buildFailureLimit {
		t.Fatalf("only the rows not reached may stay due, got %d", len(due))
	}
}

// TestSendSkipsLockedCampaign checks on postgres a transaction that holds a
// campaign row does not stop the send of another campaign of the same batch:
// the claim of the locked campaign gives up after its lock timeout, the
// campaign is left for the next batch without a rest, and the other
// campaign's rows are claimed and built
func TestSendSkipsLockedCampaign(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	p, locked, lockedIDs := newSendRaceTest(t, 2)
	other := seedCampaign(t, p.db, nil, nil, nil, nil)
	otherIDs := addDueRows(p, other, 2)
	c := p.svc.CampaignService
	batch := readBatch(p)
	rowsOf := func(ids []uuid.UUID) []*model.CampaignRecipient {
		rows := []*model.CampaignRecipient{}
		for _, id := range ids {
			rows = append(rows, batch[id])
		}
		return rows
	}
	build := func(cr *model.CampaignRecipient) (*mail.Msg, error) {
		m := mail.NewMsg()
		if err := m.To(cr.Recipient.Email.MustGet().String()); err != nil {
			return nil, err
		}
		return m, nil
	}
	tx := p.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin: %v", tx.Error)
	}
	defer tx.Rollback()
	var held []database.Campaign
	if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where("id = ?", locked).Find(&held).Error; err != nil || len(held) != 1 {
		t.Fatalf("lock campaign: %v", err)
	}
	messages, _, err := c.claimAndBuildMessages(p.ctx, rowsOf(lockedIDs), build)
	if !errors.Is(err, repository.ErrClaimLocked) || len(messages) != 0 {
		t.Fatalf("locked campaign: %d messages, %v, want ErrClaimLocked", len(messages), err)
	}
	if left := c.campaignSendFailed(locked, err); left != nil {
		t.Fatalf("a locked campaign is not an error of the batch: %v", left)
	}
	if resting := c.restingCampaigns(time.Now()); len(resting) != 0 {
		t.Fatalf("a locked campaign must not rest, got %v", resting)
	}
	messages, _, err = c.claimAndBuildMessages(p.ctx, rowsOf(otherIDs), build)
	if err != nil || len(messages) != len(otherIDs) {
		t.Fatalf("other campaign: %d messages, %v", len(messages), err)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback: %v", err)
	}
	for _, id := range lockedIDs {
		if row := p.campaignRecipient(id); row.LastAttemptAt != nil {
			t.Fatalf("a row of the locked campaign must stay due: %+v", row)
		}
	}
	for _, id := range otherIDs {
		if row := p.campaignRecipient(id); row.LastAttemptAt == nil {
			t.Fatalf("a row of the other campaign must be claimed: %+v", row)
		}
	}
}

// TestDepartmentGroupsMergeOnlyWhenAnonymous checks small departments are merged
// into Other (small) on an anonymous campaign and shown as they are on a normal one
func TestDepartmentGroupsMergeOnlyWhenAnonymous(t *testing.T) {
	for _, anonymous := range []bool{false, true} {
		f := newPoolFixture(t)
		a := f.template(templateOpts{})
		campaignID := f.campaign([]uuid.UUID{a}, false, anonymous)
		for _, dept := range []string{"Economy", "Economy", "Marketing", "Marketing"} {
			f.seedCampaignRecipient(campaignID, &a, true, dept)
		}
		stats, err := f.svc.GetGroupedResultStats(f.ctx, f.session, &campaignID, "department")
		if err != nil {
			t.Fatalf("grouped stats: %v", err)
		}
		names := map[string]int{}
		for _, s := range stats {
			names[s.Group] = s.Total
		}
		if anonymous {
			if len(stats) != 1 || names[OTHER_GROUP_LABEL] != 4 {
				t.Fatalf("anonymous: want one merged group of 4, got %v", names)
			}
		} else if len(stats) != 2 || names["Economy"] != 2 || names["Marketing"] != 2 {
			t.Fatalf("normal: want Economy and Marketing of 2, got %v", names)
		}
	}
}

// TestScheduleSkipsDeletingGroup checks a campaign scheduled late sends
// nothing to the members of a group that is being deleted
func TestScheduleSkipsDeletingGroup(t *testing.T) {
	f := newPoolFixture(t)
	a := f.template(templateOpts{})
	kept := f.group([]string{"sales", "sales"})
	deleting := f.group([]string{"it", "it", "it"})
	if err := f.db.Model(&database.RecipientGroup{}).Where("id = ?", deleting).Update("deleting_at", time.Now().UTC()).Error; err != nil {
		t.Fatalf("mark: %v", err)
	}
	campaignID := f.campaign([]uuid.UUID{a}, false, false)
	campaign := f.loadCampaign(campaignID, kept)
	campaign.RecipientGroupIDs = nullable.NewNullableWithValue([]*uuid.UUID{&kept, &deleting})
	if err := f.svc.schedule(f.ctx, f.session, campaign); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if rows := f.recipientsOf(campaignID); len(rows) != 2 {
		t.Fatalf("got %d sends, want only the 2 of the group that is kept", len(rows))
	}
}

// TestUpdateByIDWithFailureKeepsAllowDenyLists checks that a campaign update
// whose transaction fails leaves the campaign's allow and deny lists as they
// were
func TestUpdateByIDWithFailureKeepsAllowDenyLists(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en")
	campaignID := f.campaign([]uuid.UUID{tmpl}, true, false)
	listID := uuid.New()
	now := time.Now().UTC()
	if err := f.db.Create(&database.AllowDeny{ID: &listID, CreatedAt: &now, UpdatedAt: &now, Name: "kept list", Allowed: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&database.CampaignAllowDeny{CampaignID: &campaignID, AllowDenyID: &listID}).Error; err != nil {
		t.Fatal(err)
	}
	links := func() int64 {
		t.Helper()
		var n int64
		if err := f.db.Model(&database.CampaignAllowDeny{}).Where("campaign_id = ?", campaignID.String()).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	update := &model.Campaign{}
	update.AllowDenyIDs = nullable.NewNullableWithValue([]*uuid.UUID{})
	failed := errors.New("write failed")
	err := f.svc.CampaignRepository.UpdateByIDWith(f.ctx, &campaignID, update, func(tx *gorm.DB) error {
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("want the write error, got %v", err)
	}
	if n := links(); n != 1 {
		t.Fatalf("a failed update changed the allow and deny lists: %d links", n)
	}
	// without a failure the lists are replaced
	if err := f.svc.CampaignRepository.UpdateByIDWith(f.ctx, &campaignID, update, nil); err != nil {
		t.Fatal(err)
	}
	if n := links(); n != 0 {
		t.Fatalf("the lists were not replaced: %d links", n)
	}
}

// TestWebhookNamesProgramSends checks that a webhook for a program send names
// the program and never the hidden campaign, and that a plain campaign is sent
// as before
func TestWebhookNamesProgramSends(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "webhook.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.Campaign{}, &database.CampaignWebhook{}, &database.Webhook{}, &database.Program{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	received := make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		payload := map[string]any{}
		_ = json.Unmarshal(body, &payload)
		received <- payload
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	now := time.Now().UTC()
	webhookID := uuid.New()
	if err := db.Create(&database.Webhook{ID: &webhookID, CreatedAt: &now, UpdatedAt: &now, Name: "hook", URL: srv.URL}).Error; err != nil {
		t.Fatalf("create webhook: %v", err)
	}
	programID := uuid.New()
	if err := db.Create(&database.Program{ID: &programID, CreatedAt: &now, UpdatedAt: &now, Name: "Quarterly program"}).Error; err != nil {
		t.Fatalf("create program: %v", err)
	}
	hiddenID, plainID := uuid.New(), uuid.New()
	for _, c := range []database.Campaign{
		{ID: &hiddenID, CreatedAt: &now, UpdatedAt: &now, Name: "__program:" + uuid.NewString() + ":0:abcd1234", ProgramID: &programID},
		{ID: &plainID, CreatedAt: &now, UpdatedAt: &now, Name: "Plain campaign"},
	} {
		row := c
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
		if err := db.Create(&database.CampaignWebhook{CampaignID: row.ID, WebhookID: &webhookID, WebhookIncludeData: "basic"}).Error; err != nil {
			t.Fatalf("link webhook: %v", err)
		}
	}

	log := zap.NewNop().Sugar()
	svc := &Campaign{
		Common:             Common{Logger: log},
		CampaignRepository: &repository.Campaign{DB: db},
		WebhookRepository:  &repository.Webhook{DB: db},
		WebhookService:     &Webhook{Common: Common{Logger: log}},
	}
	wait := func() map[string]any {
		t.Helper()
		select {
		case p := <-received:
			return p
		case <-time.After(5 * time.Second):
			t.Fatal("no webhook received")
		}
		return nil
	}

	if err := svc.HandleWebhooks(context.Background(), &hiddenID, nil, data.EVENT_CAMPAIGN_CLOSED, nil); err != nil {
		t.Fatalf("program webhook: %v", err)
	}
	p := wait()
	if p["campaignName"] != "Quarterly program" || p["programName"] != "Quarterly program" || p["programId"] != programID.String() {
		t.Fatalf("program payload = %v", p)
	}

	if err := svc.HandleWebhooks(context.Background(), &plainID, nil, data.EVENT_CAMPAIGN_CLOSED, nil); err != nil {
		t.Fatalf("plain webhook: %v", err)
	}
	p = wait()
	if p["campaignName"] != "Plain campaign" {
		t.Fatalf("plain payload = %v", p)
	}
	if _, has := p["programName"]; has {
		t.Fatalf("plain payload carries a program name: %v", p)
	}
	if _, has := p["programId"]; has {
		t.Fatalf("plain payload carries a program id: %v", p)
	}
}

// TestCampaignDeleteClosesFirst checks a campaign delete that stops half way
// leaves the campaign closed, so it does not send or serve pages without its
// allow and deny lists, and a campaign already closed keeps its close time
func TestCampaignDeleteClosesFirst(t *testing.T) {
	p := newProgramLifecycleTest(t)
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopComplete)
	campaigns, _ := p.manyCampaigns(programID, 2)
	closed := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	p.db.Model(&database.Campaign{}).Where("id = ?", campaigns[1]).Update("closed_at", closed)
	p.db.Model(&database.Campaign{}).Where("id IN ?", campaigns).Update("name", "blocked")
	if err := testdb.CreateFailTrigger(p.db, "fail_delete", "BEFORE DELETE", "campaigns", "OLD.name = 'blocked'", "delete refused"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	for _, id := range campaigns {
		if err := p.svc.CampaignService.deleteByID(p.ctx, session, &id, true); err == nil {
			t.Fatal("expected the delete to fail")
		}
	}
	if row := p.campaignRow(campaigns[0]); row.ClosedAt == nil {
		t.Fatal("a delete that stopped half way must leave the campaign closed")
	}
	if row := p.campaignRow(campaigns[1]); row.ClosedAt == nil || !row.ClosedAt.Equal(closed) {
		t.Fatalf("a closed campaign keeps its close time, got %v", row.ClosedAt)
	}
	var sends int64
	p.db.Model(&database.CampaignRecipient{}).Where("campaign_id IN ?", campaigns).Count(&sends)
	if sends != 0 {
		t.Fatalf("expected the rows removed before the campaign, %d left", sends)
	}
	if err := testdb.DropFailTrigger(p.db, "fail_delete", "campaigns"); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if err := p.svc.CampaignService.deleteByID(p.ctx, session, &campaigns[0], true); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := p.svc.CampaignService.CampaignRepository.GetByID(p.ctx, &campaigns[0], &repository.CampaignOption{}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expected the campaign gone, got %v", err)
	}
}

// TestHasTemplateGroupDataGuards checks the template group check refuses a
// hidden program campaign and audits a denied session
func TestHasTemplateGroupDataGuards(t *testing.T) {
	p := newProgramServiceTest(t)
	buf := p.withAuditBuffer()
	programID := p.program(model.ProgramLoopComplete)
	campaignID := p.stepCampaign(programID, p.step(programID, 0, true), 0)
	if _, err := p.svc.CampaignService.HasTemplateGroupData(p.ctx, authorizedSession(t), &campaignID); err == nil {
		t.Fatal("a hidden program campaign must not be read")
	}
	if _, err := p.svc.CampaignService.HasTemplateGroupData(p.ctx, unauthorizedSession(t), &campaignID); err == nil {
		t.Fatal("expected the session to be refused")
	}
	ev := auditEventsNamed(t, buf.String(), "Campaign.HasTemplateGroupData")
	if len(ev) != 1 || ev[0]["result"] != "denied" || eventDetails(t, ev[0])["campaignId"] != campaignID.String() {
		t.Fatalf("expected one denied event with the campaign, got %v", ev)
	}
}
