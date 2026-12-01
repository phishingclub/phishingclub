package service

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// unlinkedSend adds a send of a campaign that has only its pseudonym left,
// as after the identity retention of an anonymous program, with a lure code
func (p *programTest) unlinkedSend(campaignID uuid.UUID, sentAt time.Time, code string) (uuid.UUID, uuid.UUID) {
	p.t.Helper()
	id, pseudonym := uuid.New(), uuid.New()
	row := &database.CampaignRecipient{
		ID: &id, CreatedAt: &sentAt, UpdatedAt: &sentAt, SentAt: &sentAt,
		CampaignID: &campaignID, AnonymizedID: &pseudonym,
	}
	if code != "" {
		row.LureCode = &code
	}
	p.create(row)
	p.enrollPseudonym(campaignID, pseudonym)
	return id, pseudonym
}

// enrollPseudonym adds a recipient enrolled with the pseudonym in the program
// of the campaign, as the person behind an unlinked send, and returns the
// recipient. A campaign of no program gets none.
func (p *programTest) enrollPseudonym(campaignID, pseudonym uuid.UUID) uuid.UUID {
	p.t.Helper()
	var campaign database.Campaign
	if err := p.db.Where("id = ?", campaignID).First(&campaign).Error; err != nil {
		p.t.Fatalf("load campaign: %v", err)
	}
	if campaign.ProgramID == nil {
		return uuid.UUID{}
	}
	rid := p.recipient(pseudonym.String() + "@example.com")
	e := p.enroll(*campaign.ProgramID, rid, 0)
	if err := p.db.Model(&database.ProgramEnrollment{}).Where("id = ?", e.ID).
		Update("anonymized_id", pseudonym).Error; err != nil {
		p.t.Fatalf("enrollment pseudonym: %v", err)
	}
	return rid
}

// recipientOfPseudonym returns the recipient enrolled with the pseudonym
func (p *programTest) recipientOfPseudonym(pseudonym uuid.UUID) uuid.UUID {
	p.t.Helper()
	var e database.ProgramEnrollment
	if err := p.db.Where("anonymized_id = ?", pseudonym).First(&e).Error; err != nil {
		p.t.Fatalf("load enrollment: %v", err)
	}
	return *e.RecipientID
}

// anonymousStepCampaign returns an anonymous program and the hidden campaign
// of its first step, both marked anonymous
func (p *programTest) anonymousStepCampaign() (uuid.UUID, uuid.UUID) {
	p.t.Helper()
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"is_anonymous": true})
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	if err := p.db.Model(&database.Campaign{}).Where("id = ?", campaignID).Update("is_anonymous", true).Error; err != nil {
		p.t.Fatalf("mark anonymous: %v", err)
	}
	return programID, campaignID
}

// TestUnlinkedAnonymousProgramSendRule checks only a sent row of an open
// anonymous program without a person link takes the pseudonym path
func TestUnlinkedAnonymousProgramSendRule(t *testing.T) {
	p := newProgramServiceTest(t)
	programID, campaignID := p.anonymousStepCampaign()
	sentAt := time.Now().UTC().Add(-20 * 24 * time.Hour)
	sendID, pseudonym := p.unlinkedSend(campaignID, sentAt, "")
	load := func() (uuid.UUID, bool) {
		campaign, err := p.svc.CampaignRepository.GetByID(p.ctx, &campaignID, &repository.CampaignOption{})
		if err != nil {
			t.Fatalf("campaign: %v", err)
		}
		cr, err := p.svc.CampaignRecipientRepository.GetByCampaignRecipientID(p.ctx, &sendID)
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		return UnlinkedAnonymousProgramSend(p.ctx, p.svc.ProgramRepository, campaign, cr)
	}
	if got, ok := load(); !ok || got != pseudonym {
		t.Fatalf("an unlinked anonymous program send must give its pseudonym, got %v %v", got, ok)
	}
	// a linked send keeps the normal path
	rid := p.recipient("anna@example.com")
	if err := p.db.Model(&database.CampaignRecipient{}).Where("id = ?", sendID).Update("recipient_id", rid).Error; err != nil {
		t.Fatalf("link: %v", err)
	}
	if _, ok := load(); ok {
		t.Fatal("a linked send must not take the pseudonym path")
	}
	if err := p.db.Model(&database.CampaignRecipient{}).Where("id = ?", sendID).Update("recipient_id", nil).Error; err != nil {
		t.Fatalf("unlink: %v", err)
	}
	// a named program does not
	p.setProgram(programID, map[string]any{"is_anonymous": false})
	if _, ok := load(); ok {
		t.Fatal("a named program send must not take the pseudonym path")
	}
	p.setProgram(programID, map[string]any{"is_anonymous": true})
	// a closed program does not
	p.setProgram(programID, map[string]any{"closed_at": time.Now().UTC()})
	if _, ok := load(); ok {
		t.Fatal("a closed program send must not take the pseudonym path")
	}
	p.setProgram(programID, map[string]any{"closed_at": nil})
	// a campaign of no program does not
	if err := p.db.Model(&database.Campaign{}).Where("id = ?", campaignID).Update("program_id", nil).Error; err != nil {
		t.Fatalf("unhide: %v", err)
	}
	if _, ok := load(); ok {
		t.Fatal("a normal anonymous campaign send must not take the pseudonym path")
	}
}

// TestUnlinkedAnonymousProgramSendNeedsLivePerson checks an unlinked send
// only takes the pseudonym path while its person is still enrolled with that
// pseudonym, exists and is not disabled by SCIM
func TestUnlinkedAnonymousProgramSendNeedsLivePerson(t *testing.T) {
	p := newProgramServiceTest(t)
	_, campaignID := p.anonymousStepCampaign()
	sentAt := time.Now().UTC().Add(-20 * 24 * time.Hour)
	campaign, err := p.svc.CampaignRepository.GetByID(p.ctx, &campaignID, &repository.CampaignOption{})
	if err != nil {
		t.Fatalf("campaign: %v", err)
	}
	check := func(sendID uuid.UUID) bool {
		t.Helper()
		cr, err := p.svc.CampaignRecipientRepository.GetByCampaignRecipientID(p.ctx, &sendID)
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		_, ok := UnlinkedAnonymousProgramSend(p.ctx, p.svc.ProgramRepository, campaign, cr)
		return ok
	}
	// a person still enrolled is served
	enrolled, _ := p.unlinkedSend(campaignID, sentAt, "")
	if !check(enrolled) {
		t.Fatal("the send of an enrolled person must take the pseudonym path")
	}
	// a deleted recipient loses its enrollments and its row, even when sent
	// yesterday
	deleted, deletedPseudonym := p.unlinkedSend(campaignID, time.Now().UTC().Add(-24*time.Hour), "")
	deletedRecipient := p.recipientOfPseudonym(deletedPseudonym)
	if err := p.svc.ProgramRepository.UnlinkEnrollmentsOfRecipient(p.ctx, &deletedRecipient); err != nil {
		t.Fatalf("remove enrollments: %v", err)
	}
	if err := p.svc.RecipientRepository.DeleteByID(p.ctx, &deletedRecipient); err != nil {
		t.Fatalf("delete recipient: %v", err)
	}
	if check(deleted) {
		t.Fatal("the send of a deleted recipient must not take the pseudonym path")
	}
	// a SCIM disabled recipient keeps its enrollment
	disabled, disabledPseudonym := p.unlinkedSend(campaignID, sentAt, "")
	disabledRecipient := p.recipientOfPseudonym(disabledPseudonym)
	if err := p.db.Model(&database.Recipient{}).Where("id = ?", disabledRecipient).
		Update("scim_soft_deleted_at", time.Now().UTC()).Error; err != nil {
		t.Fatalf("disable: %v", err)
	}
	if check(disabled) {
		t.Fatal("the send of a SCIM disabled recipient must not take the pseudonym path")
	}
	// an enrollment in another program does not count
	other, otherPseudonym := p.unlinkedSend(campaignID, sentAt, "")
	otherProgram := p.program(model.ProgramLoopComplete)
	if err := p.db.Model(&database.ProgramEnrollment{}).Where("anonymized_id = ?", otherPseudonym).
		Update("program_id", otherProgram).Error; err != nil {
		t.Fatalf("move enrollment: %v", err)
	}
	if check(other) {
		t.Fatal("an enrollment of another program must not count")
	}
}

// TestLiveEnrollmentLookupUsesIndex checks the enrollment lookup of an
// unlinked send reads the program and pseudonym index
func TestLiveEnrollmentLookupUsesIndex(t *testing.T) {
	testdb.SkipUnlessSQLite(t, "reads the sqlite query plan")
	p := newProgramServiceTest(t)
	if err := (database.ProgramEnrollment{}).Migrate(p.db); err != nil {
		t.Fatalf("migrate index: %v", err)
	}
	programID, pseudonym := uuid.New(), uuid.New()
	var query string
	var vars []any
	if err := p.db.Callback().Row().After("gorm:row").Register("test:capture", func(db *gorm.DB) {
		if query == "" {
			query, vars = db.Statement.SQL.String(), db.Statement.Vars
		}
	}); err != nil {
		t.Fatalf("callback: %v", err)
	}
	if _, err := p.svc.ProgramRepository.HasLiveEnrollmentByPseudonym(p.ctx, &programID, &pseudonym); err != nil {
		t.Fatalf("lookup: %v", err)
	}
	type planRow struct {
		ID      int
		Parent  int
		Notused int
		Detail  string
	}
	rows := []planRow{}
	if err := p.db.Raw("EXPLAIN QUERY PLAN "+query, vars...).Scan(&rows).Error; err != nil {
		t.Fatalf("plan: %v", err)
	}
	found := false
	for _, r := range rows {
		if strings.Contains(r.Detail, "idx_program_enrollments_program_pseudonym") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the lookup must use the program and pseudonym index: %+v", rows)
	}
}

// TestUnlinkedAnonymousProgramEventsCounted checks clicks recorded on the
// pseudonym of sends that lost their person link count in the results
func TestUnlinkedAnonymousProgramEventsCounted(t *testing.T) {
	p := newProgramServiceTest(t)
	programID, campaignID := p.anonymousStepCampaign()
	now := time.Now().UTC()
	// a month that has ended and settled
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -2, 0)
	sentAt := month.Add(5 * 24 * time.Hour)
	visit := eventIDFor(data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	for i := 0; i < 10; i++ {
		_, pseudonym := p.unlinkedSend(campaignID, sentAt, "")
		if i < 5 {
			at, id := sentAt.Add(time.Hour), uuid.New()
			p.create(&database.CampaignEvent{
				ID: &id, CreatedAt: &at, UpdatedAt: &at,
				CampaignID: &campaignID, AnonymizedID: &pseudonym, EventID: &visit,
			})
		}
	}
	r, err := p.svc.programResults(p.ctx, nil, p.loadProgram(programID), now, nil, nil)
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	if r.Summary.Sent == nil || *r.Summary.Sent != 10 || r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 5 {
		t.Fatalf("clicks on the pseudonym must count: %+v", r.Summary)
	}
}

// TestUnlinkedAnonymousProgramTrackingPixel checks the opened event of an
// unlinked anonymous program send is recorded on its pseudonym, and that of a
// normal anonymous campaign is not
func TestUnlinkedAnonymousProgramTrackingPixel(t *testing.T) {
	p := newProgramServiceTest(t)
	eventIDFor(data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ)
	_, campaignID := p.anonymousStepCampaign()
	sentAt := time.Now().UTC().Add(-20 * 24 * time.Hour)
	sendID, pseudonym := p.unlinkedSend(campaignID, sentAt, "")
	c := p.svc.CampaignService
	c.ProgramService = p.svc
	open := func(id uuid.UUID) {
		t.Helper()
		g, _ := gin.CreateTestContext(httptest.NewRecorder())
		g.Request = httptest.NewRequest("GET", "https://phish.test/pixel", nil)
		g.Request.RemoteAddr = "192.0.2.10:40000"
		if err := c.SaveTrackingPixelLoaded(g, &id); err != nil {
			t.Fatalf("pixel: %v", err)
		}
	}
	open(sendID)
	rows := []database.CampaignEvent{}
	p.db.Where("campaign_id = ?", campaignID).Find(&rows)
	if len(rows) != 1 || rows[0].RecipientID != nil || rows[0].AnonymizedID == nil || *rows[0].AnonymizedID != pseudonym ||
		rows[0].IPAddress != "" || rows[0].UserAgent != "" {
		t.Fatalf("the open must be recorded on the pseudonym only: %+v", rows)
	}
	// a normal anonymous campaign whose send has no person records nothing
	normal := uuid.New()
	created := time.Now().UTC()
	p.create(&database.Campaign{ID: &normal, CreatedAt: &created, UpdatedAt: &created, Name: "normal", IsAnonymous: true})
	normalSend, _ := p.unlinkedSend(normal, sentAt, "")
	open(normalSend)
	var count int64
	p.db.Model(&database.CampaignEvent{}).Where("campaign_id = ?", normal).Count(&count)
	if count != 0 {
		t.Fatalf("a normal anonymous campaign must record nothing, got %d", count)
	}
}

// TestRecipientDeleteReleasesUnlinkedProgramSends checks that deleting a
// recipient clears the lure code and message id of the program sends that
// already lost their recipient link, and leaves the sends of other people
func TestRecipientDeleteReleasesUnlinkedProgramSends(t *testing.T) {
	p := newProgramServiceTest(t)
	if err := p.db.AutoMigrate(&database.RecipientGroup{}, &database.RecipientGroupRecipient{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	_, campaignID := p.anonymousStepCampaign()
	sentAt := time.Now().UTC().Add(-20 * 24 * time.Hour)
	mineID, pseudonym := p.unlinkedSend(campaignID, sentAt, "MINECODE12")
	otherID, _ := p.unlinkedSend(campaignID, sentAt, "OTHERCODE1")
	p.db.Model(&database.CampaignRecipient{}).Where("id IN ?", []string{mineID.String(), otherID.String()}).
		Update("message_id", gorm.Expr("id"))
	recipientID := p.recipientOfPseudonym(pseudonym)
	svc := &Recipient{
		Common:                      Common{Logger: p.svc.Logger},
		RecipientRepository:         &repository.Recipient{DB: p.db},
		RecipientGroupRepository:    &repository.RecipientGroup{DB: p.db},
		CampaignRepository:          &repository.Campaign{DB: p.db},
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: p.db},
		ProgramRepository:           &repository.Program{DB: p.db},
	}
	if err := svc.deleteRecipientByID(p.ctx, &recipientID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var mine, other database.CampaignRecipient
	p.db.Where("id = ?", mineID).First(&mine)
	p.db.Where("id = ?", otherID).First(&other)
	if mine.LureCode != nil || mine.MessageID != nil || mine.AnonymizedID == nil {
		t.Fatalf("the deleted person's send must lose its code and message id and keep its pseudonym: %+v", mine)
	}
	if other.LureCode == nil || other.MessageID == nil {
		t.Fatalf("another person's send must be kept: %+v", other)
	}
	var left int64
	p.db.Model(&database.ProgramEnrollment{}).Where("recipient_id = ?", recipientID).Count(&left)
	if left != 0 {
		t.Fatalf("enrollments left = %d", left)
	}
}

// reportService returns the campaign service wired for report tests, with the
// program service and the recipient repository set, and the webhook table
// migrated so a linked send can run its webhook step
func (p *programTest) reportService() *Campaign {
	p.t.Helper()
	eventIDFor(data.EVENT_CAMPAIGN_RECIPIENT_REPORTED)
	if err := p.db.AutoMigrate(&database.CampaignWebhook{}); err != nil {
		p.t.Fatalf("migrate webhook: %v", err)
	}
	c := p.svc.CampaignService
	c.ProgramService = p.svc
	c.RecipientRepository = &repository.Recipient{DB: p.db}
	return c
}

func (p *programTest) reportEvents(campaignID uuid.UUID) []database.CampaignEvent {
	p.t.Helper()
	rows := []database.CampaignEvent{}
	reportedID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_REPORTED]
	if err := p.db.Where("campaign_id = ? AND event_id = ?", campaignID, reportedID.String()).Find(&rows).Error; err != nil {
		p.t.Fatalf("report events: %v", err)
	}
	return rows
}

func reportContext() *gin.Context {
	g, _ := gin.CreateTestContext(httptest.NewRecorder())
	g.Request = httptest.NewRequest("GET", "https://phish.test/report", nil)
	g.Request.RemoteAddr = "192.0.2.10:40000"
	return g
}

// TestUnlinkedAnonymousProgramButtonReport checks the report button records a
// report of a send that lost its person link on its pseudonym only, with no
// identity, and does not record it twice
func TestUnlinkedAnonymousProgramButtonReport(t *testing.T) {
	p := newProgramServiceTest(t)
	c := p.reportService()
	_, campaignID := p.anonymousStepCampaign()
	sentAt := time.Now().UTC().Add(-20 * 24 * time.Hour)
	sendID, pseudonym := p.unlinkedSend(campaignID, sentAt, "")

	if err := c.SaveRecipientReported(reportContext(), &sendID); err != nil {
		t.Fatalf("report: %v", err)
	}
	rows := p.reportEvents(campaignID)
	if len(rows) != 1 {
		t.Fatalf("one report event must be recorded, got %d", len(rows))
	}
	r := rows[0]
	if r.RecipientID != nil || r.AnonymizedID == nil || *r.AnonymizedID != pseudonym {
		t.Fatalf("the report must carry the pseudonym only: %+v", r)
	}
	if r.IPAddress != "" || r.UserAgent != "" || r.Data != "" || r.Metadata != "" {
		t.Fatalf("the report must carry no identity or data: %+v", r)
	}
	// a second report of the same send does not add another event
	if err := c.SaveRecipientReported(reportContext(), &sendID); err != nil {
		t.Fatalf("second report: %v", err)
	}
	if n := len(p.reportEvents(campaignID)); n != 1 {
		t.Fatalf("a repeat report must not record again, got %d", n)
	}
}

// TestUnlinkedAnonymousProgramInboxReport checks a report found in a report
// inbox is recorded on the pseudonym of an unlinked send, matched by the
// Message-ID still kept on the row
func TestUnlinkedAnonymousProgramInboxReport(t *testing.T) {
	p := newProgramServiceTest(t)
	c := p.reportService()
	_, campaignID := p.anonymousStepCampaign()
	sentAt := time.Now().UTC().Add(-20 * 24 * time.Hour)
	sendID, pseudonym := p.unlinkedSend(campaignID, sentAt, "")
	const messageID = "kept-id@send.example"
	if err := p.db.Model(&database.CampaignRecipient{}).Where("id = ?", sendID).Update("message_id", messageID).Error; err != nil {
		t.Fatalf("set message id: %v", err)
	}
	// the Message-ID still finds the send after the person link is gone
	cr, err := c.CampaignRecipientRepository.GetByMessageID(p.ctx, messageID)
	if err != nil {
		t.Fatalf("message id lookup: %v", err)
	}
	if cr.ID.MustGet() != sendID {
		t.Fatalf("the Message-ID must find the unlinked send")
	}
	res, err := c.RecordInboxReport(p.ctx, cr, nil, sentAt.Add(48*time.Hour), "someone@elsewhere.example", "soc@phish.test")
	if err != nil {
		t.Fatalf("inbox report: %v", err)
	}
	if res != InboxReportAnonymous {
		t.Fatalf("the inbox report must be handled as anonymous, got %v", res)
	}
	rows := p.reportEvents(campaignID)
	if len(rows) != 1 {
		t.Fatalf("one report event must be recorded, got %d", len(rows))
	}
	r := rows[0]
	if r.RecipientID != nil || r.AnonymizedID == nil || *r.AnonymizedID != pseudonym {
		t.Fatalf("the inbox report must carry the pseudonym only: %+v", r)
	}
	// the anonymization strips every field, so no identity, data or metadata is
	// kept, not even the inbox source marker
	if r.IPAddress != "" || r.UserAgent != "" || r.Data != "" || r.Metadata != "" {
		t.Fatalf("the inbox report must carry no identity or data: %+v", r)
	}
}

// TestReportLinkedNamedProgramUnchanged checks a send that keeps its person
// link on a named program records the report on the recipient, as before
func TestReportLinkedNamedProgramUnchanged(t *testing.T) {
	p := newProgramServiceTest(t)
	c := p.reportService()
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	recipientID := p.recipient("bob@example.com")
	sentAt := time.Now().UTC().Add(-time.Hour)
	sendID := uuid.New()
	p.create(&database.CampaignRecipient{
		ID: &sendID, CreatedAt: &sentAt, UpdatedAt: &sentAt, SentAt: &sentAt,
		CampaignID: &campaignID, RecipientID: &recipientID,
	})

	if err := c.SaveRecipientReported(reportContext(), &sendID); err != nil {
		t.Fatalf("report: %v", err)
	}
	rows := p.reportEvents(campaignID)
	if len(rows) != 1 {
		t.Fatalf("one report event must be recorded, got %d", len(rows))
	}
	r := rows[0]
	if r.RecipientID == nil || *r.RecipientID != recipientID || r.AnonymizedID != nil {
		t.Fatalf("a named report must carry the recipient: %+v", r)
	}
}

// TestReportUnlinkedOutsideAnonymousProgramSkipped checks every other send
// without a person link records no report: a normal anonymous campaign and a
// closed anonymous program
func TestReportUnlinkedOutsideAnonymousProgramSkipped(t *testing.T) {
	p := newProgramServiceTest(t)
	c := p.reportService()

	// a normal anonymous campaign of no program
	normalID := uuid.New()
	created := time.Now().UTC()
	p.create(&database.Campaign{ID: &normalID, CreatedAt: &created, UpdatedAt: &created, Name: "normal", IsAnonymous: true})
	sentAt := time.Now().UTC().Add(-20 * 24 * time.Hour)
	normalSend, _ := p.unlinkedSend(normalID, sentAt, "")

	// a send of an anonymous program that has closed
	programID, closedCampaignID := p.anonymousStepCampaign()
	p.setProgram(programID, map[string]any{"closed_at": time.Now().UTC()})
	closedSend, _ := p.unlinkedSend(closedCampaignID, sentAt, "")

	for name, sendID := range map[string]uuid.UUID{
		"normal anonymous campaign": normalSend,
		"closed anonymous program":  closedSend,
	} {
		if err := c.SaveRecipientReported(reportContext(), &sendID); err != nil {
			t.Fatalf("%s: report: %v", name, err)
		}
	}
	if n := len(p.reportEvents(normalID)); n != 0 {
		t.Fatalf("a normal anonymous campaign must record no report, got %d", n)
	}
	if n := len(p.reportEvents(closedCampaignID)); n != 0 {
		t.Fatalf("a closed anonymous program must record no report, got %d", n)
	}
}

// TestProgramEventsSubmittedData checks the program events carry the
// submitted data only when the program saves it
func TestProgramEventsSubmittedData(t *testing.T) {
	for _, save := range []bool{true, false} {
		p := newProgramDataSavingTest(t)
		session := authorizedSession(t)
		programID := p.createDataSavingProgram("events", false, save)
		campaignID := p.stepCampaignOf(programID, 0)
		rid := p.recipient("alice@example.com")
		p.send(campaignID, rid, true)

		err := p.svc.CampaignService.emitScriptEvent(
			p.ctx, &campaignID, &rid, data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA,
			map[string]interface{}{"username": "alice"},
		)
		if err != nil {
			t.Fatalf("submit: %v", err)
		}
		view, err := p.svc.GetEvents(p.ctx, session, &programID, &vo.QueryArgs{
			OrderBy: repository.ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"),
			Limit:   10,
		}, nil)
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		submittedID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA]
		found := false
		for _, ev := range view.Rows {
			if ev.EventID == nil || *ev.EventID != *submittedID {
				continue
			}
			found = true
			got := ""
			if ev.Data != nil {
				got = ev.Data.String()
			}
			if save && !strings.Contains(got, "alice") {
				t.Fatalf("saved data must be in the event, got %q", got)
			}
			if !save && got != "" {
				t.Fatalf("data must not be stored when saving is off, got %q", got)
			}
		}
		if !found {
			t.Fatalf("expected the submitted data event, save %v", save)
		}
	}
}

// TestProgramEventsRecipientFilter checks the program events of one recipient
// list only their events with the template of each send, refuse a recipient
// who is not enrolled and give nothing for an anonymous program
func TestProgramEventsRecipientFilter(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopLoop)
	stepID := p.step(programID, 0, true)
	anna := p.recipient("anna@example.com")
	bob := p.recipient("bob@example.com")
	carl := p.recipient("carl@example.com")
	p.enroll(programID, anna, 0)
	p.enroll(programID, bob, 0)
	now := time.Now().UTC().Truncate(time.Second)
	annaCampaign := p.sentWithEvent(programID, stepID, anna, 0, now, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED, now)
	p.linkTemplate(annaCampaign, stepID)
	p.sentWithEvent(programID, stepID, bob, 1, now, data.EVENT_CAMPAIGN_RECIPIENT_REPORTED, now)
	q := &vo.QueryArgs{OrderBy: repository.ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"), Limit: 10}

	all, err := p.svc.GetEvents(p.ctx, session, &programID, q, nil)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	if len(all.Rows) != 2 {
		t.Fatalf("expected the events of both recipients, got %d", len(all.Rows))
	}
	own, err := p.svc.GetEvents(p.ctx, session, &programID, q, &anna)
	if err != nil {
		t.Fatalf("recipient events: %v", err)
	}
	if len(own.Rows) != 1 || own.Rows[0].RecipientID == nil || *own.Rows[0].RecipientID != anna {
		t.Fatalf("expected only the event of anna, got %+v", own.Rows)
	}
	if own.Templates[annaCampaign.String()] != p.templateNameOf(stepID) {
		t.Fatalf("expected the template of the send, got %v", own.Templates)
	}
	if _, err := p.svc.GetEvents(p.ctx, session, &programID, q, &carl); err == nil {
		t.Fatal("a recipient who is not enrolled must be refused")
	}
	if _, err := p.svc.GetEvents(p.ctx, unauthorizedSession(t), &programID, q, &anna); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("expected an unauthorized session refused, got %v", err)
	}
	p.setProgram(programID, map[string]any{"is_anonymous": true})
	anon, err := p.svc.GetEvents(p.ctx, session, &programID, q, &anna)
	if err != nil {
		t.Fatalf("anonymous events: %v", err)
	}
	if !anon.Anonymous || len(anon.Rows) != 0 {
		t.Fatalf("expected no events for an anonymous program, got %+v", anon)
	}
}

// TestProgramEventsSortedByTimeOnly checks the events of a program are sorted
// by time whatever column is asked for
func TestProgramEventsSortedByTimeOnly(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopLoop)
	stepID := p.step(programID, 0, true)
	zed, abe := p.recipient("zed@example.com"), p.recipient("abe@example.com")
	p.enroll(programID, zed, 0)
	p.enroll(programID, abe, 0)
	now := time.Now().UTC().Truncate(time.Second)
	p.sentWithEvent(programID, stepID, zed, 0, now, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED, now.Add(-time.Minute))
	p.sentWithEvent(programID, stepID, abe, 1, now, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED, now)
	for _, column := range []string{
		repository.ColumnRef(database.RECIPIENT_TABLE, "email"),
		repository.ColumnRef(database.CAMPAIGN_EVENT_TABLE, "ip_address"),
		"",
	} {
		q := &vo.QueryArgs{OrderBy: column, Limit: 10}
		view, err := p.svc.GetEvents(p.ctx, authorizedSession(t), &programID, q, nil)
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		if len(view.Rows) != 2 || *view.Rows[0].RecipientID != zed || *view.Rows[1].RecipientID != abe {
			t.Fatalf("sorted by %q: want the events oldest first", column)
		}
		if q.OrderBy != column {
			t.Fatal("the caller's query args must not be changed")
		}
	}
}
