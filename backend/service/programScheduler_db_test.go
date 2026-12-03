package service

import (
	"context"
	"fmt"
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
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
)

// TestAdvanceDueBacksOffFailures checks a person whose advance fails is not
// due again on the next tick, waits longer after each failure and is reset
// once an advance works
func TestAdvanceDueBacksOffFailures(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	p.stepCampaign(programID, stepID, 0)
	rid := p.recipient("alice@example.com")
	e := p.enroll(programID, rid, 0)

	// the delivery lookup fails while its table is gone
	if err := p.db.Migrator().RenameTable("program_campaigns", "program_campaigns_off"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	now := time.Now()
	if err := p.svc.advanceDue(p.ctx, nil, now); err != nil {
		t.Fatalf("advance due: %v", err)
	}
	row := p.enrollment(e.ID)
	if row.AdvanceFailures != 1 || row.NextDueAt == nil || row.NextDueAt.Before(now.Add(59*time.Minute)) {
		t.Fatalf("expected one failure and a wait of an hour, got %d due %v", row.AdvanceFailures, row.NextDueAt)
	}
	// not due on the next tick
	due, err := p.svc.ProgramRepository.GetDueEnrollments(p.ctx, now.Add(10*time.Second), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("a failed person must not be due on the next tick, got %d (%v)", len(due), err)
	}
	later := now.Add(61 * time.Minute)
	if err := p.svc.advanceDue(p.ctx, nil, later); err != nil {
		t.Fatalf("advance due: %v", err)
	}
	row = p.enrollment(e.ID)
	if row.AdvanceFailures != 2 || row.NextDueAt.Before(later.Add(119*time.Minute)) {
		t.Fatalf("expected two failures and a wait of two hours, got %d due %v", row.AdvanceFailures, row.NextDueAt)
	}
	// works again: the count is reset
	if err := p.db.Migrator().RenameTable("program_campaigns_off", "program_campaigns"); err != nil {
		t.Fatalf("rename back: %v", err)
	}
	if err := p.svc.advanceDue(p.ctx, nil, later.Add(3*time.Hour)); err != nil {
		t.Fatalf("advance due: %v", err)
	}
	row = p.enrollment(e.ID)
	if row.AdvanceFailures != 0 {
		t.Fatalf("expected the failures reset after a working advance, got %d", row.AdvanceFailures)
	}
}

// TestAdvanceEnrollmentSkipsSendTooSoonAfterLast checks that when the progress
// of a send was not stored, the next attempt does not add a second send right
// after it but plans the person again from that send
func TestAdvanceEnrollmentSkipsSendTooSoonAfterLast(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	step1 := p.step(programID, 0, true)
	step2 := p.step(programID, 1, true)
	campaign1 := p.stepCampaign(programID, step1, 0)
	campaign2 := p.stepCampaign(programID, step2, 0)
	rid := p.recipient("alice@example.com")
	// the first step was added a minute ago, the progress write failed so the
	// enrollment still has no last send and is due now
	e := p.enroll(programID, rid, 0)
	sentAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	p.sendAt(campaign1, rid, sentAt, false)

	p.advance(programID, e)
	if rows := p.sendsIn(campaign2); len(rows) != 0 {
		t.Fatalf("expected no second send right after the first, got %d", len(rows))
	}
	row := p.enrollment(e.ID)
	if row.LastSendAt == nil || !row.LastSendAt.Equal(sentAt) || row.LastStepID == nil || *row.LastStepID != step1 {
		t.Fatalf("expected the last send taken from the stored send, got %v %v", row.LastSendAt, row.LastStepID)
	}
	minNext := sentAt.Add(p.loadProgram(programID).IntervalOrDefault() / 2)
	if row.NextDueAt == nil || row.NextDueAt.Before(minNext) {
		t.Fatalf("expected the next send at least half an interval later, got %v", row.NextDueAt)
	}
	if row.Position != 1 {
		t.Fatalf("expected position 1, got %d", row.Position)
	}
}

// programTest holds a program service on a temp SQLite database
type programTest struct {
	t   *testing.T
	ctx context.Context
	db  *gorm.DB
	svc *Program
}

func newProgramServiceTest(t *testing.T, more ...testdb.Step) *programTest {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "program.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.OpenMigrated(t, dsn, testdb.Migration{Steps: []testdb.Step{
		testdb.AutoMigrate(
			&database.Campaign{},
			&database.CampaignLanguageRoute{},
			&database.CampaignRecipient{},
			&database.CampaignEvent{},
			&database.CampaignTemplate{},
			&database.ResourceTag{},
			&database.CampaignTemplateLanguage{},
			&database.CampaignTemplatePool{},
			&database.Recipient{},
			&database.Event{},
			&database.Program{},
			&database.ProgramLanguageRoute{},
			&database.ProgramStep{},
			&database.ProgramCampaign{},
			&database.ProgramRecipientGroup{},
			&database.ProgramEnrollment{},
			&database.ProgramAllowDeny{},
			&database.ProgramWebhook{},
			&database.MicrosoftDeviceCode{},
		),
		testdb.Func(addCampaignWebhookSettingColumns),
	}}.With(more...))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	for _, name := range []string{
		data.EVENT_CAMPAIGN_RECIPIENT_SCHEDULED,
		data.EVENT_CAMPAIGN_RECIPIENT_REPORTED,
		data.EVENT_CAMPAIGN_CLOSED,
	} {
		if cache.EventIDByName[name] == nil {
			id := uuid.New()
			cache.EventIDByName[name] = &id
		}
	}
	log := zap.NewNop().Sugar()
	campaignService := &Campaign{
		Common:                      Common{Logger: log},
		CampaignRepository:          &repository.Campaign{DB: db},
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: db},
	}
	svc := &Program{
		Common:                      Common{Logger: log},
		ProgramRepository:           &repository.Program{DB: db},
		CampaignRepository:          &repository.Campaign{DB: db},
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: db},
		RecipientRepository:         &repository.Recipient{DB: db},
		CampaignService:             campaignService,
	}
	// a background delete or close pass ends before the database is removed
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = svc.settle(ctx)
	})
	return &programTest{t: t, ctx: context.Background(), db: db, svc: svc}
}

// addCampaignWebhookSettingColumns adds the settings columns of the webhook
// table. The many to many join of the campaign makes that table without
// them, and the scheduler reads them.
func addCampaignWebhookSettingColumns(db *gorm.DB) error {
	for _, field := range []string{"WebhookIncludeData", "WebhookEvents"} {
		if !db.Migrator().HasColumn(&database.CampaignWebhook{}, field) {
			if err := db.Migrator().AddColumn(&database.CampaignWebhook{}, field); err != nil {
				return fmt.Errorf("add webhook column: %w", err)
			}
		}
	}
	return nil
}

func (p *programTest) create(row any) {
	p.t.Helper()
	if err := p.db.Create(row).Error; err != nil {
		p.t.Fatalf("create %T: %v", row, err)
	}
}

// program creates a started program and returns its id
func (p *programTest) program(loopMode string) uuid.UUID {
	p.t.Helper()
	id := uuid.New()
	now := time.Now().UTC()
	started := now.Add(-time.Hour)
	p.create(&database.Program{
		ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: "program " + id.String(),
		LoopMode: loopMode, OrderMode: model.ProgramOrderSequential,
		StartAt: &started, StartedAt: &started,
	})
	return id
}

// step adds a scheduled step whose template is usable or not
func (p *programTest) step(programID uuid.UUID, position int, usable bool) uuid.UUID {
	p.t.Helper()
	now := time.Now().UTC()
	templateID, urlID, stepID := uuid.New(), uuid.New(), uuid.New()
	p.create(&database.CampaignTemplate{
		ID: &templateID, CreatedAt: &now, UpdatedAt: &now, Name: "template " + templateID.String(),
		URLIdentifierID: &urlID, IsUsable: usable,
	})
	p.create(&database.ProgramStep{
		ID: &stepID, CreatedAt: &now, UpdatedAt: &now,
		ProgramID: &programID, CampaignTemplateID: &templateID, Position: position,
	})
	return stepID
}

// stepCampaign creates the open hidden campaign of a step and loop
func (p *programTest) stepCampaign(programID, stepID uuid.UUID, loop int) uuid.UUID {
	p.t.Helper()
	now := time.Now().UTC()
	campaignID := uuid.New()
	p.create(&database.Campaign{
		ID: &campaignID, CreatedAt: &now, UpdatedAt: &now,
		Name: "campaign " + campaignID.String(), ProgramID: &programID,
	})
	linkID := uuid.New()
	p.create(&database.ProgramCampaign{
		ID: &linkID, CreatedAt: &now,
		ProgramID: &programID, ProgramStepID: &stepID, LoopIndex: loop, CampaignID: &campaignID,
	})
	return campaignID
}

func (p *programTest) recipient(email string) uuid.UUID {
	p.t.Helper()
	now := time.Now().UTC()
	id := uuid.New()
	p.create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email})
	return id
}

func (p *programTest) enroll(programID, recipientID uuid.UUID, loop int) *database.ProgramEnrollment {
	p.t.Helper()
	now := time.Now().UTC()
	id := uuid.New()
	e := &database.ProgramEnrollment{
		ID: &id, CreatedAt: &now, UpdatedAt: &now,
		ProgramID: &programID, RecipientID: &recipientID,
		LoopCount: loop, RoundStartAt: &now, NextDueAt: &now,
		Status: model.ProgramEnrollmentActive,
	}
	p.create(e)
	return e
}

// send adds a campaign recipient row, sent or not
func (p *programTest) send(campaignID, recipientID uuid.UUID, sent bool) uuid.UUID {
	p.t.Helper()
	now := time.Now().UTC()
	id := uuid.New()
	row := &database.CampaignRecipient{
		ID: &id, CreatedAt: &now, UpdatedAt: &now,
		CampaignID: &campaignID, RecipientID: &recipientID,
	}
	if sent {
		row.SentAt = &now
	}
	p.create(row)
	return id
}

// waitForCloses waits for the background close of the programs at their end
// that a tick started
func (p *programTest) waitForCloses(t *testing.T) {
	t.Helper()
	if err := p.svc.waitForCloses(p.ctx); err != nil {
		t.Fatalf("wait for closes: %v", err)
	}
}

func (p *programTest) loadProgram(id uuid.UUID) *model.Program {
	p.t.Helper()
	program, err := p.svc.ProgramRepository.GetByID(p.ctx, &id, &repository.ProgramOption{WithSteps: true})
	if err != nil {
		p.t.Fatalf("load program: %v", err)
	}
	program.SetReadState(time.Now())
	return program
}

func (p *programTest) enrollment(id *uuid.UUID) database.ProgramEnrollment {
	p.t.Helper()
	var row database.ProgramEnrollment
	if err := p.db.Where("id = ?", id).First(&row).Error; err != nil {
		p.t.Fatalf("load enrollment: %v", err)
	}
	return row
}

func (p *programTest) advance(programID uuid.UUID, e *database.ProgramEnrollment) {
	p.t.Helper()
	err := p.svc.advanceEnrollment(p.ctx, nil, p.loadProgram(programID), e, time.Now(), nil, nil)
	if err != nil {
		p.t.Fatalf("advance: %v", err)
	}
}

func (p *programTest) sendsIn(campaignID uuid.UUID) []database.CampaignRecipient {
	p.t.Helper()
	var rows []database.CampaignRecipient
	if err := p.db.Where("campaign_id = ?", campaignID).Find(&rows).Error; err != nil {
		p.t.Fatalf("load sends: %v", err)
	}
	return rows
}

// passMembers runs the writes of one membership pass the way
// resolveListedProgramWith does, from members and existing at now, without
// the group read and the lifecycle checks
func (p *programTest) passMembers(program *model.Program, members []*uuid.UUID, existing []*database.ProgramEnrollment, now time.Time) {
	p.t.Helper()
	programID := program.ID.MustGet()
	always := func(*model.Program) bool { return true }
	r := p.svc.planReturners(program, members, existing, now)
	r.joiners = p.svc.planJoiners(program, members, enrollmentsByRecipient(existing), now)
	if done, err := p.svc.writeReturners(p.ctx, r, always); err != nil || !done {
		p.t.Fatalf("write returners: done %v err %v", done, err)
	}
	if done, err := p.svc.writeLeavers(p.ctx, &programID, planLeavers(members, existing, now), now, always); err != nil || !done {
		p.t.Fatalf("write leavers: done %v err %v", done, err)
	}
	if _, err := p.svc.cancelGoneSends(p.ctx, &programID, nil); err != nil {
		p.t.Fatalf("cancel gone sends: %v", err)
	}
}

// TestResolveEnrollmentsMissingGraceExitReturn walks one person through leaving
// the groups: missing first, kept within the grace period, exited with the
// unsent send cancelled after it, and active again when they come back
func TestResolveEnrollmentsMissingGraceExitReturn(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	rid := p.recipient("alice@example.com")
	program := p.loadProgram(programID)
	members := []*uuid.UUID{&rid}

	now := time.Now()
	p.passMembers(program, members, nil, now)
	existing, err := p.svc.ProgramRepository.GetEnrollmentPlansByProgramID(p.ctx, &programID)
	if err != nil || len(existing) != 1 || existing[0].Status != model.ProgramEnrollmentActive || existing[0].NextDueAt == nil {
		t.Fatalf("expected one active enrollment, got %v (%v)", existing, err)
	}
	e := existing[0]
	unsent := p.send(campaignID, rid, false)

	// gone from the groups: marked missing, still active
	p.passMembers(program, nil, []*database.ProgramEnrollment{e}, now)
	row := p.enrollment(e.ID)
	if row.Status != model.ProgramEnrollmentActive || row.MissingSince == nil {
		t.Fatalf("expected active and missing, got %s %v", row.Status, row.MissingSince)
	}
	// within the grace period nothing changes
	p.passMembers(program, nil, []*database.ProgramEnrollment{&row}, now.Add(programMissingGrace/2))
	if row = p.enrollment(e.ID); row.Status != model.ProgramEnrollmentActive {
		t.Fatalf("exited within the grace period")
	}
	// after the grace period the person is exited and the unsent send cancelled
	p.passMembers(program, nil, []*database.ProgramEnrollment{&row}, now.Add(2*programMissingGrace))
	row = p.enrollment(e.ID)
	if row.Status != model.ProgramEnrollmentExited || row.ExitedAt == nil || row.NextDueAt != nil || row.MissingSince != nil {
		t.Fatalf("expected exited, got %s exited %v due %v missing %v", row.Status, row.ExitedAt, row.NextDueAt, row.MissingSince)
	}
	var cr database.CampaignRecipient
	p.db.Where("id = ?", unsent).First(&cr)
	if cr.CancelledAt == nil {
		t.Fatal("the unsent send of a leaver must be cancelled")
	}
	// back in the groups: active again with the same loop
	p.passMembers(program, members, []*database.ProgramEnrollment{&row}, now.Add(3*programMissingGrace))
	row = p.enrollment(e.ID)
	if row.Status != model.ProgramEnrollmentActive || row.ExitedAt != nil || row.NextDueAt == nil {
		t.Fatalf("expected active again, got %s exited %v due %v", row.Status, row.ExitedAt, row.NextDueAt)
	}
	var count int64
	p.db.Model(&database.ProgramEnrollment{}).Count(&count)
	if count != 1 {
		t.Fatalf("a returning member must keep one enrollment, got %d", count)
	}
}

// TestResolveEnrollmentsBackWithinGrace checks that a member found again before
// the grace period ends only loses the missing mark
func TestResolveEnrollmentsBackWithinGrace(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.step(programID, 0, true)
	rid := p.recipient("bob@example.com")
	e := p.enroll(programID, rid, 0)
	now := time.Now()
	program := p.loadProgram(programID)
	p.passMembers(program, nil, []*database.ProgramEnrollment{e}, now)
	row := p.enrollment(e.ID)
	p.passMembers(program, []*uuid.UUID{&rid}, []*database.ProgramEnrollment{&row}, now)
	if row = p.enrollment(e.ID); row.MissingSince != nil || row.Status != model.ProgramEnrollmentActive {
		t.Fatalf("expected active without missing mark, got %s %v", row.Status, row.MissingSince)
	}
}

// TestAdvanceEnrollmentLoopRollover checks that a looping person who had every
// step starts the next loop in that loop's campaign
func TestAdvanceEnrollmentLoopRollover(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopLoop)
	stepID := p.step(programID, 0, true)
	first := p.stepCampaign(programID, stepID, 0)
	second := p.stepCampaign(programID, stepID, 1)
	rid := p.recipient("carol@example.com")
	e := p.enroll(programID, rid, 0)
	p.send(first, rid, true)

	p.advance(programID, e)
	if rows := p.sendsIn(second); len(rows) != 1 || rows[0].SendAt == nil {
		t.Fatalf("expected one send in the next loop campaign, got %d", len(rows))
	}
	if rows := p.sendsIn(first); len(rows) != 1 {
		t.Fatalf("the first loop campaign must keep its one send, got %d", len(rows))
	}
	row := p.enrollment(e.ID)
	if row.LoopCount != 1 || row.Position != 1 || row.Status != model.ProgramEnrollmentActive || row.NextDueAt == nil {
		t.Fatalf("expected loop 1 position 1 active, got loop %d position %d %s", row.LoopCount, row.Position, row.Status)
	}
	if row.LastStepID == nil || *row.LastStepID != stepID {
		t.Fatalf("last step not stored")
	}
}

// TestAdvanceEnrollmentCompleteMode checks that the last step of a program that
// does not loop is sent and completes the person
func TestAdvanceEnrollmentCompleteMode(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	rid := p.recipient("dave@example.com")
	e := p.enroll(programID, rid, 0)

	p.advance(programID, e)
	if rows := p.sendsIn(campaignID); len(rows) != 1 {
		t.Fatalf("expected the step to be sent, got %d rows", len(rows))
	}
	row := p.enrollment(e.ID)
	if row.Status != model.ProgramEnrollmentCompleted || row.CompletedAt == nil || row.NextDueAt != nil {
		t.Fatalf("expected completed, got %s due %v", row.Status, row.NextDueAt)
	}
	// a completed person advanced again gets nothing more
	p.db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", campaignID).Update("sent_at", utils.NowRFC3339UTC())
	p.advance(programID, &row)
	if rows := p.sendsIn(campaignID); len(rows) != 1 {
		t.Fatalf("a completed person must get no new send, got %d rows", len(rows))
	}
}

// TestAdvanceEnrollmentPostponesWhenAllBroken checks that a person whose every
// remaining step has a broken template waits a day and keeps their round
func TestAdvanceEnrollmentPostponesWhenAllBroken(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, false)
	stepB := p.step(programID, 1, false)
	campaignA := p.stepCampaign(programID, stepA, 0)
	campaignB := p.stepCampaign(programID, stepB, 0)
	rid := p.recipient("erin@example.com")
	e := p.enroll(programID, rid, 0)
	// the round start as stored, postgres keeps whole microseconds
	roundStart := *p.enrollment(e.ID).RoundStartAt
	before := time.Now()

	p.advance(programID, e)
	if len(p.sendsIn(campaignA))+len(p.sendsIn(campaignB)) != 0 {
		t.Fatal("a broken template must not be sent")
	}
	row := p.enrollment(e.ID)
	if row.Status != model.ProgramEnrollmentActive || row.NextDueAt == nil {
		t.Fatalf("expected active with a due time, got %s %v", row.Status, row.NextDueAt)
	}
	if row.NextDueAt.Before(before.Add(programPostponeDelay - time.Minute)) {
		t.Fatalf("expected the send postponed about a day, got %v", row.NextDueAt)
	}
	if row.Position != 0 || row.LoopCount != 0 || !row.RoundStartAt.Equal(roundStart) {
		t.Fatalf("a postponed person must keep their round, got position %d loop %d", row.Position, row.LoopCount)
	}
}

// TestAdvanceEnrollmentKeepsTakenCancelledSend checks a cancelled row the
// sender already took is never put back in the queue, as it may have gone out
// before a crash kept sent_at from being written, and its step counts as given
func TestAdvanceEnrollmentKeepsTakenCancelledSend(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, true)
	stepB := p.step(programID, 1, true)
	campaignID := p.stepCampaign(programID, stepA, 0)
	campaignB := p.stepCampaign(programID, stepB, 0)
	rid := p.recipient("frank@example.com")
	e := p.enroll(programID, rid, 0)
	taken := p.send(campaignID, rid, false)
	now := utils.NowRFC3339UTC()
	p.db.Model(&database.CampaignRecipient{}).Where("id = ?", taken).
		Updates(map[string]any{"cancelled_at": now, "last_attempt_at": now})

	p.advance(programID, e)
	rows := p.sendsIn(campaignID)
	if len(rows) != 1 || *rows[0].ID != taken {
		t.Fatalf("expected only the taken row in the campaign, got %d rows", len(rows))
	}
	if rows[0].CancelledAt == nil {
		t.Fatal("a row the sender took must not be put back in the queue")
	}
	// the taken step counts as given, so the person gets the other step
	if rows := p.sendsIn(campaignB); len(rows) != 1 || rows[0].CancelledAt != nil {
		t.Fatalf("expected the other step planned, got %d rows", len(rows))
	}
}

// TestAdvanceEnrollmentRevivesCancelledSend checks that a cancelled unsent row
// of the picked step goes back in the queue instead of a second row
func TestAdvanceEnrollmentRevivesCancelledSend(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, true)
	p.step(programID, 1, true)
	campaignID := p.stepCampaign(programID, stepA, 0)
	rid := p.recipient("frank@example.com")
	e := p.enroll(programID, rid, 0)
	cancelled := p.send(campaignID, rid, false)
	p.db.Model(&database.CampaignRecipient{}).Where("id = ?", cancelled).
		Updates(map[string]any{"cancelled_at": utils.NowRFC3339UTC(), "language": "fr"})

	p.advance(programID, e)
	rows := p.sendsIn(campaignID)
	if len(rows) != 1 || *rows[0].ID != cancelled {
		t.Fatalf("expected the cancelled row to be reused, got %d rows", len(rows))
	}
	if rows[0].CancelledAt != nil || rows[0].SendAt == nil {
		t.Fatal("the cancelled send was not put back in the queue")
	}
	// put back is a new planning decision: the template has no language, so
	// the old stamp is not kept
	if rows[0].Language != nil {
		t.Fatalf("a revived row gets the language decided now, got %v", *rows[0].Language)
	}
	row := p.enrollment(e.ID)
	if row.Position != 1 || row.Status != model.ProgramEnrollmentActive {
		t.Fatalf("expected position 1 active, got %d %s", row.Position, row.Status)
	}
}

// TestTickCancelsSendsOfRemovedSteps checks the tick cancels the queued sends
// of a step that is no longer on its program and plans the person again,
// while a send of a step still on the program stays
func TestTickCancelsSendsOfRemovedSteps(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, true)
	stepB := p.step(programID, 1, true)
	campaignA := p.stepCampaign(programID, stepA, 0)
	campaignB := p.stepCampaign(programID, stepB, 0)
	alice := p.recipient("alice@example.com")
	ea := p.enroll(programID, alice, 0)
	later := time.Now().UTC().Add(48 * time.Hour)
	p.setEnrollment(ea.ID, map[string]any{"next_due_at": later})
	bob := p.recipient("bob@example.com")
	p.enroll(programID, bob, 0)
	removedSend := p.sendAt(campaignB, alice, time.Now().Add(time.Hour), false)
	keptSend := p.sendAt(campaignA, bob, time.Now().Add(time.Hour), false)
	// an edit stored the new list and stopped before it cancelled the sends
	if err := p.db.Where("id = ?", stepB).Delete(&database.ProgramStep{}).Error; err != nil {
		t.Fatalf("remove step: %v", err)
	}

	p.svc.lastMembershipAt = time.Time{}
	p.svc.lastRetentionAt = time.Now()
	if err := p.svc.Tick(p.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	p.waitForCloses(t)
	if p.campaignRecipient(removedSend).CancelledAt == nil {
		t.Fatalf("the send of the removed step must be cancelled")
	}
	if p.campaignRecipient(keptSend).CancelledAt != nil {
		t.Fatalf("the send of a step on the program must stay")
	}
	if row := p.enrollment(ea.ID); row.NextDueAt == nil || !row.NextDueAt.Before(later) {
		t.Fatalf("alice must be due again about when the cancelled send was planned, got %v", row.NextDueAt)
	}
	// nothing is left for the next pass
	left, err := p.svc.ProgramRepository.GetUnsentSendsOfRemovedSteps(p.ctx, 10)
	if err != nil || len(left) != 0 {
		t.Fatalf("expected no sends of removed steps left: %d %v", len(left), err)
	}
}

// TestTickMatchesCampaignPauseToProgram checks the tick pauses the hidden
// campaigns of a paused program and resumes those of a running one, and
// leaves other campaigns alone
func TestTickMatchesCampaignPauseToProgram(t *testing.T) {
	p := newProgramLifecycleTest(t)
	paused := p.program(model.ProgramLoopComplete)
	running := p.program(model.ProgramLoopComplete)
	pausedCampaigns, _ := p.manyCampaigns(paused, 2)
	runningCampaigns, _ := p.manyCampaigns(running, 2)
	now := time.Now().UTC()
	p.setProgram(paused, map[string]any{"paused_at": now})
	if err := p.db.Model(&database.Campaign{}).Where("id = ?", runningCampaigns[0]).Update("paused_at", now).Error; err != nil {
		t.Fatalf("pause campaign: %v", err)
	}
	// a closed hidden campaign of the paused program is not paused
	if err := p.db.Model(&database.Campaign{}).Where("id = ?", pausedCampaigns[1]).Update("closed_at", now).Error; err != nil {
		t.Fatalf("close campaign: %v", err)
	}
	// a campaign of no program keeps its pause
	other := uuid.New()
	p.create(&database.Campaign{ID: &other, CreatedAt: &now, UpdatedAt: &now, Name: "other", PausedAt: &now})

	p.svc.lastMembershipAt = time.Time{}
	p.svc.lastRetentionAt = now
	if err := p.svc.Tick(p.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	p.waitForCloses(t)
	if p.campaignRow(pausedCampaigns[0]).PausedAt == nil {
		t.Fatalf("the open campaign of a paused program must be paused")
	}
	if p.campaignRow(pausedCampaigns[1]).PausedAt != nil {
		t.Fatalf("a closed campaign must not be paused")
	}
	if p.campaignRow(runningCampaigns[0]).PausedAt != nil {
		t.Fatalf("the campaign of a running program must not be paused")
	}
	if p.campaignRow(other).PausedAt == nil {
		t.Fatalf("a campaign of no program keeps its pause")
	}
}

// TestAdvanceSkipsProgramPastEnd checks a program past its end or being
// closed is never advanced, also before its close has finished
func TestAdvanceSkipsProgramPastEnd(t *testing.T) {
	p := newProgramLifecycleTest(t)
	now := time.Now().UTC()
	ended := p.program(model.ProgramLoopComplete)
	p.step(ended, 0, true)
	p.setProgram(ended, map[string]any{"end_at": now.Add(-time.Minute)})
	closing := p.program(model.ProgramLoopComplete)
	p.step(closing, 0, true)
	p.setProgram(closing, map[string]any{"closing_at": now})
	people := []*database.ProgramEnrollment{
		p.enroll(ended, p.recipient("alice@example.com"), 0),
		p.enroll(closing, p.recipient("bob@example.com"), 0),
	}
	if _, err := p.svc.advanceDueBatch(p.ctx, authorizedSession(t), time.Now()); err != nil {
		t.Fatalf("advance: %v", err)
	}
	var sends int64
	p.db.Model(&database.CampaignRecipient{}).Count(&sends)
	if sends != 0 {
		t.Fatalf("nothing may be sent for a program past its end or being closed, got %d", sends)
	}
	for _, e := range people {
		if row := p.enrollment(e.ID); row.Position != 0 || row.Status != model.ProgramEnrollmentActive {
			t.Fatalf("the person must not advance: %d %s", row.Position, row.Status)
		}
	}
}

// TestIdentityRemovalDeletesDeviceCodes checks the removal of old person links
// of an anonymous program also deletes the device code entries of the sends
// it unlinked, and keeps the entry of a send that still names its person
func TestIdentityRemovalDeletesDeviceCodes(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	now := time.Now().UTC()
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"is_anonymous": true})
	campaignID := p.stepCampaign(programID, p.step(programID, 0, true), 0)
	old, recent := p.recipient("old@example.com"), p.recipient("recent@example.com")
	code := func(recipientID uuid.UUID) uuid.UUID {
		id := uuid.New()
		p.create(&database.MicrosoftDeviceCode{
			ID: &id, CreatedAt: &now, UpdatedAt: &now, DeviceCode: "d", UserCode: "u", VerificationURI: "v",
			ExpiresAt: &now, ClientID: "c", CampaignID: &campaignID, RecipientID: &recipientID, Captured: true,
		})
		return id
	}
	for recipientID, sentAt := range map[uuid.UUID]time.Time{old: now.Add(-20 * 24 * time.Hour), recent: now.Add(-time.Hour)} {
		id := p.send(campaignID, recipientID, true)
		p.db.Model(&database.CampaignRecipient{}).Where("id = ?", id).Updates(map[string]any{
			"anonymized_id": uuid.New(), "sent_at": utils.RFC3339UTC(sentAt),
		})
	}
	oldCode, recentCode := code(old), code(recent)
	p.svc.removeOldIdentityLinks(p.ctx, session, now)
	var n int64
	p.db.Model(&database.MicrosoftDeviceCode{}).Where("id = ?", oldCode).Count(&n)
	if n != 0 {
		t.Fatal("the device code of an unlinked send must be deleted")
	}
	p.db.Model(&database.MicrosoftDeviceCode{}).Where("id = ?", recentCode).Count(&n)
	if n != 1 {
		t.Fatal("the device code of a send that still names its person must be kept")
	}
}

// TestRemoveIdentityLinksAudit checks the identity removal writes one event
// per day with the total row count of the day, not the anonymous programs,
// once a pass runs on a later day, none for a day without changes, no debug
// line with a program, and a throttled failed event when it fails
func TestRemoveIdentityLinksAudit(t *testing.T) {
	p := newProgramServiceTest(t)
	buf := p.withAuditBuffer()
	logs, logBuf := bufferLogger(zapcore.DebugLevel)
	p.svc.Logger = logs
	session := authorizedSession(t)
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"is_anonymous": true})
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	alice := p.recipient("alice@example.com")
	sendID := p.send(campaignID, alice, true)
	pseudonym := uuid.New()
	p.db.Model(&database.CampaignRecipient{}).Where("id = ?", sendID).Updates(map[string]any{
		"anonymized_id": pseudonym,
		"sent_at":       utils.RFC3339UTC(now.Add(-20 * 24 * time.Hour)),
	})

	p.svc.removeOldIdentityLinks(p.ctx, session, now)
	if row := p.campaignRecipient(sendID); row.RecipientID != nil {
		t.Fatal("expected the person link removed")
	}
	// more passes the same month write nothing yet, not even on a later day
	p.svc.removeOldIdentityLinks(p.ctx, session, now.Add(time.Hour))
	p.svc.removeOldIdentityLinks(p.ctx, session, now.Add(24*time.Hour))
	if ev := auditEventsNamed(t, buf.String(), "Program.RemoveIdentityLinks"); len(ev) != 0 {
		t.Fatalf("no event may be written before the month passed, got %v", ev)
	}
	if strings.Contains(logBuf.String(), programID.String()) {
		t.Fatal("no log line may name the anonymous program")
	}
	// the first pass of the next month writes the total of the month before
	nextMonth := time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC)
	p.svc.removeOldIdentityLinks(p.ctx, session, nextMonth)
	ev := auditEventsNamed(t, buf.String(), "Program.RemoveIdentityLinks")
	if len(ev) != 1 || ev[0]["result"] != "success" {
		t.Fatalf("expected one success event, got %v", ev)
	}
	d := eventDetails(t, ev[0])
	if _, named := d["programIds"]; named || d["rows"] != float64(1) || d["month"] != "2026-03" {
		t.Fatalf("the event must give the total of the month only, not the anonymous programs: %v", d)
	}
	if _, day := d["day"]; day {
		t.Fatalf("the event must not give a day: %v", d)
	}
	// a month without changes writes nothing
	p.svc.removeOldIdentityLinks(p.ctx, session, nextMonth.AddDate(0, 1, 0))
	if ev := auditEventsNamed(t, buf.String(), "Program.RemoveIdentityLinks"); len(ev) != 1 {
		t.Fatalf("a month without changes must write nothing, got %v", ev)
	}

	if err := p.db.Migrator().DropTable(&database.CampaignRecipient{}); err != nil {
		t.Fatalf("drop: %v", err)
	}
	p.svc.removeOldIdentityLinks(p.ctx, session, now)
	p.svc.removeOldIdentityLinks(p.ctx, session, now)
	ev = auditEventsNamed(t, buf.String(), "Program.RemoveIdentityLinks")
	if len(ev) != 2 || ev[1]["result"] != "failed" {
		t.Fatalf("expected one failed event after the success, got %v", ev)
	}
	failed, _ := eventDetails(t, ev[1])["failedProgramIds"].([]any)
	if len(failed) != 1 || failed[0] != programID.String() {
		t.Fatalf("the failed event must name the program: %v", ev[1])
	}
}

// batchOutcome is what an advance leaves for one person, without the random
// times and ids
type batchOutcome struct {
	status   string
	position int
	loop     int
	failures int
	lastStep int
	sends    string
}

// advanceTwin builds the same people in a fresh database and returns them by
// name with the outcome reader
func advanceTwin(t *testing.T) (*programTest, uuid.UUID, map[string]*database.ProgramEnrollment, func(string) batchOutcome) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	steps := []uuid.UUID{p.step(programID, 0, true), p.step(programID, 1, true), p.step(programID, 2, true)}
	campaigns := []uuid.UUID{}
	for _, st := range steps {
		campaigns = append(campaigns, p.stepCampaign(programID, st, 0))
	}
	people := map[string]*database.ProgramEnrollment{}
	recipients := map[string]uuid.UUID{}
	for _, name := range []string{"fresh", "second", "revive", "failed", "last", "done"} {
		rid := p.recipient(name + "@example.com")
		recipients[name] = rid
		people[name] = p.enroll(programID, rid, 0)
	}
	// second had step one
	p.send(campaigns[0], recipients["second"], true)
	// revive had step one and a cancelled step two, which is put back in the queue
	p.send(campaigns[0], recipients["revive"], true)
	cancelled := p.send(campaigns[1], recipients["revive"], false)
	p.db.Model(&database.CampaignRecipient{}).Where("id = ?", cancelled).Update("cancelled_at", time.Now().UTC())
	// failed failed twice before
	p.setEnrollment(people["failed"].ID, map[string]any{"advance_failures": 2})
	// last had two steps, the third completes them
	p.send(campaigns[0], recipients["last"], true)
	p.send(campaigns[1], recipients["last"], true)
	// done had every step, so they are completed without a send
	for _, c := range campaigns {
		p.send(c, recipients["done"], true)
	}
	for name, e := range people {
		row := p.enrollment(e.ID)
		people[name] = &row
	}
	stepIndex := map[uuid.UUID]int{}
	for i, st := range steps {
		stepIndex[st] = i
	}
	outcome := func(name string) batchOutcome {
		row := p.enrollment(people[name].ID)
		o := batchOutcome{status: row.Status, position: row.Position, loop: row.LoopCount, failures: row.AdvanceFailures, lastStep: -1}
		if row.LastStepID != nil {
			o.lastStep = stepIndex[*row.LastStepID]
		}
		parts := []string{}
		for i, c := range campaigns {
			for _, cr := range p.sendsIn(c) {
				if cr.RecipientID == nil || *cr.RecipientID != recipients[name] {
					continue
				}
				parts = append(parts, fmt.Sprintf("%d:sent=%v:cancelled=%v:queued=%v", i, cr.SentAt != nil, cr.CancelledAt != nil, cr.SendAt != nil))
			}
		}
		sort.Strings(parts)
		o.sends = fmt.Sprint(parts)
		return o
	}
	return p, programID, people, outcome
}

// TestAdvanceBatchMatchesPerPerson checks a batch with its sends read ahead and
// its writes stored in one transaction leaves every person as advancing them
// one by one does
func TestAdvanceBatchMatchesPerPerson(t *testing.T) {
	names := []string{"fresh", "second", "revive", "failed", "last", "done"}

	batch, _, _, batchOut := advanceTwin(t)
	if n, err := batch.svc.advanceDueBatch(batch.ctx, nil, time.Now()); err != nil || n != len(names) {
		t.Fatalf("advance batch: %d %v", n, err)
	}

	single, programID, people, singleOut := advanceTwin(t)
	for _, name := range names {
		e := people[name]
		err := single.svc.advanceEnrollment(single.ctx, nil, single.loadProgram(programID), e, time.Now(), nil, nil)
		if err != nil {
			t.Fatalf("advance %s: %v", name, err)
		}
		// as the batch does after an advance that works
		if e.AdvanceFailures > 0 {
			single.setEnrollment(e.ID, map[string]any{"advance_failures": 0})
		}
	}
	for _, name := range names {
		got, want := batchOut(name), singleOut(name)
		if got != want {
			t.Fatalf("%s: batch %+v, one by one %+v", name, got, want)
		}
	}
	// spot checks that the outcome is the expected one, not only the same
	if o := batchOut("revive"); o.position != 2 || o.sends != "[0:sent=true:cancelled=false:queued=false 1:sent=false:cancelled=false:queued=true]" {
		t.Fatalf("revive: %+v", o)
	}
	if o := batchOut("failed"); o.failures != 0 || o.position != 1 {
		t.Fatalf("failed: %+v", o)
	}
	if o := batchOut("last"); o.status != model.ProgramEnrollmentCompleted || o.lastStep != 2 {
		t.Fatalf("last: %+v", o)
	}
	if o := batchOut("done"); o.status != model.ProgramEnrollmentCompleted {
		t.Fatalf("done: %+v", o)
	}
}

// TestTickClosesProgramAtEndDate checks a program whose end date has passed is
// closed by the tick like a manual close: sends not yet sent are cancelled,
// sent ones are kept, the hidden campaign is closed and nobody is due. A
// program whose end is ahead keeps running.
func TestTickClosesProgramAtEndDate(t *testing.T) {
	p := newProgramServiceTest(t)
	ended := p.program(model.ProgramLoopComplete)
	running := p.program(model.ProgramLoopComplete)
	now := time.Now().UTC()
	p.setProgram(ended, map[string]any{"end_at": now.Add(-time.Minute)})
	p.setProgram(running, map[string]any{"end_at": now.Add(24 * time.Hour)})

	stepID := p.step(ended, 0, true)
	campaignID := p.stepCampaign(ended, stepID, 0)
	alice := p.recipient("alice@example.com")
	bob := p.recipient("bob@example.com")
	e := p.enroll(ended, alice, 0)
	sent := p.sendAt(campaignID, bob, now.Add(-time.Hour), true)
	// the sender marks a sent row as attempted, which a campaign close checks
	if err := p.db.Model(&database.CampaignRecipient{}).Where("id = ?", sent).
		Update("last_attempt_at", now.Add(-time.Hour)).Error; err != nil {
		t.Fatalf("mark attempted: %v", err)
	}
	pending := p.sendAt(campaignID, alice, now.Add(time.Hour), false)

	// keep the tick to the end date and the due scan
	p.svc.lastMembershipAt = time.Now()
	p.svc.lastRetentionAt = time.Now()
	if err := p.svc.Tick(p.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	p.waitForCloses(t)

	program := p.loadProgram(ended)
	if !program.IsClosed() || program.Status != model.ProgramStatusClosed {
		t.Fatalf("expected the program closed at its end date, status %s", program.Status)
	}
	if !program.EndedAutomatically {
		t.Fatalf("expected the program marked as ended by its end date")
	}
	if row := p.campaignRecipient(pending); row.CancelledAt == nil {
		t.Fatalf("a send not yet sent must be cancelled")
	}
	if row := p.campaignRecipient(sent); row.CancelledAt != nil || row.SentAt == nil {
		t.Fatalf("a sent send must be kept: cancelled %v sent %v", row.CancelledAt, row.SentAt)
	}
	var campaign database.Campaign
	if err := p.db.Where("id = ?", campaignID).First(&campaign).Error; err != nil {
		t.Fatalf("load campaign: %v", err)
	}
	if campaign.ClosedAt == nil {
		t.Fatalf("the hidden campaign must be closed")
	}
	if row := p.enrollment(e.ID); row.NextDueAt != nil {
		t.Fatalf("nobody may be due in a closed program")
	}
	if p.loadProgram(running).IsClosed() {
		t.Fatalf("a program whose end is ahead must keep running")
	}
	// a manual close is not marked as ended by date
	if p.loadProgram(running).EndedAutomatically {
		t.Fatalf("a running program is not ended")
	}
}

// TestAdvanceEnrollmentNoSendAtOrAfterEnd checks no send is planned at or after
// the end date. The person waits for the end instead.
func TestAdvanceEnrollmentNoSendAtOrAfterEnd(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	end := time.Now().UTC().Add(-time.Second)
	p.setProgram(programID, map[string]any{"end_at": end})
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	rid := p.recipient("dave@example.com")
	e := p.enroll(programID, rid, 0)

	p.advance(programID, e)
	if rows := p.sendsIn(campaignID); len(rows) != 0 {
		t.Fatalf("no send may be planned at or after the end, got %d", len(rows))
	}
	row := p.enrollment(e.ID)
	if row.NextDueAt == nil || row.NextDueAt.Sub(end).Abs() > time.Millisecond {
		t.Fatalf("expected the person to wait for the end, got %v want %v", row.NextDueAt, end)
	}
	if row.Status != model.ProgramEnrollmentActive || row.Position != 0 {
		t.Fatalf("the person must keep their place, got %s position %d", row.Status, row.Position)
	}

	// before the end the send is planned as usual
	p.setProgram(programID, map[string]any{"end_at": time.Now().UTC().Add(24 * time.Hour)})
	p.advance(programID, &row)
	if rows := p.sendsIn(campaignID); len(rows) != 1 {
		t.Fatalf("expected one send before the end, got %d", len(rows))
	}
}

// setTemplate writes fields of a template row
func (p *programTest) setTemplate(id uuid.UUID, fields map[string]any) {
	p.t.Helper()
	if err := p.db.Model(&database.CampaignTemplate{}).Where("id = ?", id).Updates(fields).Error; err != nil {
		p.t.Fatalf("update template: %v", err)
	}
}

// templateRow loads a template row
func (p *programTest) templateRow(id uuid.UUID) database.CampaignTemplate {
	p.t.Helper()
	var row database.CampaignTemplate
	if err := p.db.Where("id = ?", id).First(&row).Error; err != nil {
		p.t.Fatalf("load template: %v", err)
	}
	return row
}

// TestSenderHeldSendIsReplanned checks a send the sender can not make, as its
// template is not usable, is cancelled and its person planned again: the step
// counts as not given, the next advance gives another template and nothing is
// burned, and once the template is fixed the held step is offered again and
// its row put back in the queue
func TestSenderHeldSendIsReplanned(t *testing.T) {
	p := newProgramSenderTest(t)
	if cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_CANCELLED] == nil {
		id := uuid.New()
		cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_CANCELLED] = &id
	}
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopComplete)
	broken := p.step(programID, 0, false)
	working := p.step(programID, 1, true)
	brokenCampaign := p.stepCampaign(programID, broken, 0)
	workingCampaign := p.stepCampaign(programID, working, 0)
	interval := p.loadProgram(programID).IntervalOrDefault()
	now := time.Now().UTC()

	alice := p.recipient("alice@example.com")
	e := p.enroll(programID, alice, 0)
	held := p.sendAt(brokenCampaign, alice, now.Add(-time.Minute), false)
	// the advance that planned the held send moved her a round on
	round := now.Add(interval)
	p.setEnrollment(e.ID, map[string]any{
		"round_start_at": round, "next_due_at": round.Add(time.Hour),
		"position": 1, "last_step_id": broken, "last_send_at": now.Add(-time.Minute),
	})

	if err := p.sendWith(brokenCampaign, p.stepTemplate(broken), held); err != nil {
		t.Fatalf("a held program send is no error: %v", err)
	}
	if row := p.campaignRow(brokenCampaign); row.ClosedAt != nil {
		t.Fatal("the hidden campaign must stay open")
	}
	if row := p.campaignRecipient(held); row.CancelledAt == nil || row.SentAt != nil {
		t.Fatalf("the held send must be cancelled, cancelled %v sent %v", row.CancelledAt, row.SentAt)
	}
	row := p.enrollment(e.ID)
	if row.NextDueAt == nil || row.NextDueAt.Before(now.Add(programHoldRetryDelay-time.Minute)) ||
		row.NextDueAt.After(now.Add(programHoldRetryDelay+time.Minute)) {
		t.Fatalf("the person must be due again after the retry wait, got %v", row.NextDueAt)
	}
	if row.RoundStartAt == nil || row.RoundStartAt.After(now.Add(time.Minute)) {
		t.Fatalf("the person must get the round of the held send back, got %v", row.RoundStartAt)
	}

	// the next advance skips the broken step and gives the working one
	due := *row.NextDueAt
	if err := p.svc.advanceEnrollment(p.ctx, session, p.loadProgram(programID), &row, due, nil, nil); err != nil {
		t.Fatalf("advance: %v", err)
	}
	sends := p.sendsOf(workingCampaign, alice)
	if len(sends) != 1 || sends[0].SendAt == nil || sends[0].SendAt.After(due.Add(time.Minute)) {
		t.Fatalf("expected the working template sent at the due time, got %+v", sends)
	}
	if len(p.sendsOf(brokenCampaign, alice)) != 1 {
		t.Fatal("the broken step must get no new row")
	}
	row = p.enrollment(e.ID)
	if row.LastStepID == nil || *row.LastStepID != working || row.LastSendAt == nil || row.LastSendAt.After(due.Add(time.Minute)) {
		t.Fatalf("expected the working step as the last send, got %v at %v", row.LastStepID, row.LastSendAt)
	}
	if row.Status != model.ProgramEnrollmentActive {
		t.Fatalf("the person still has the held step to get, got %s", row.Status)
	}

	// fixed, the held step is offered on the next round and its row revived
	p.setTemplate(p.stepTemplate(broken), map[string]any{"is_usable": true})
	next := *row.NextDueAt
	if err := p.svc.advanceEnrollment(p.ctx, session, p.loadProgram(programID), &row, next, nil, nil); err != nil {
		t.Fatalf("advance: %v", err)
	}
	revived := p.campaignRecipient(held)
	if revived.CancelledAt != nil || revived.SendAt == nil || revived.SendAt.Before(next.Add(-time.Minute)) {
		t.Fatalf("the held row must be back in the queue, cancelled %v send at %v", revived.CancelledAt, revived.SendAt)
	}
	if revived.NotableEventID == nil || *revived.NotableEventID != *cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SCHEDULED] {
		t.Fatalf("a revived row must be scheduled again, got %v", revived.NotableEventID)
	}
	if row := p.enrollment(e.ID); row.Status != model.ProgramEnrollmentCompleted {
		t.Fatalf("expected the person completed with both steps, got %s", row.Status)
	}
}

// TestSenderHoldsProgramTemplateWithoutLanding checks the sender holds the
// sends of a program template that is marked as not usable or has no landing
// page or proxy, so no email with a dead link goes out, while the campaign
// stays open
func TestSenderHoldsProgramTemplateWithoutLanding(t *testing.T) {
	for name, fields := range map[string]map[string]any{
		"not usable":      {"is_usable": false},
		"no landing page": {"is_usable": true, "landing_page_id": nil, "landing_proxy_id": nil},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProgramSenderTest(t)
			programID := p.program(model.ProgramLoopComplete)
			stepID := p.step(programID, 0, true)
			templateID := p.stepTemplate(stepID)
			p.setTemplate(templateID, fields)
			campaignID := p.stepCampaign(programID, stepID, 0)
			alice := p.recipient("alice@example.com")
			sendID := p.sendAt(campaignID, alice, time.Now().Add(-time.Minute), false)
			if err := p.sendWith(campaignID, templateID, sendID); err != nil {
				t.Fatalf("a held program send is no error: %v", err)
			}
			if row := p.campaignRow(campaignID); row.ClosedAt != nil {
				t.Fatal("the hidden campaign must stay open")
			}
			if row := p.campaignRecipient(sendID); row.SentAt != nil || row.CancelledAt == nil {
				t.Fatalf("the send must be held, sent %v cancelled %v", row.SentAt, row.CancelledAt)
			}
		})
	}
}

// TestPostponedPeopleAreSpread checks people whose templates can all not be
// sent are moved a day on to times drawn over the spread, not all to the same
// window opening
func TestPostponedPeopleAreSpread(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"spread_minutes": 8 * 60})
	p.step(programID, 0, false)
	program := p.loadProgram(programID)
	now := time.Now()
	seen := map[time.Time]bool{}
	for i := 0; i < 20; i++ {
		e := p.enroll(programID, p.recipient(uuid.NewString()+"@example.com"), 0)
		if err := p.svc.advanceEnrollment(p.ctx, nil, program, e, now, nil, nil); err != nil {
			t.Fatalf("advance: %v", err)
		}
		row := p.enrollment(e.ID)
		if row.NextDueAt == nil || row.NextDueAt.Before(now.Add(programPostponeDelay-time.Minute)) ||
			row.NextDueAt.After(now.Add(programPostponeDelay+8*time.Hour+time.Minute)) {
			t.Fatalf("expected a time in the spread a day on, got %v", row.NextDueAt)
		}
		seen[row.NextDueAt.UTC()] = true
	}
	if len(seen) < 2 {
		t.Fatalf("postponed people must not share one time, got %v", seen)
	}
}

// TestSchedulerSkipsTemplateWithBrokenEmail checks the scheduler does not pick
// a template whose email does not parse, which the sender would hold
func TestSchedulerSkipsTemplateWithBrokenEmail(t *testing.T) {
	p := newProgramSenderTest(t)
	p.svc.CampaignTemplateService = p.svc.CampaignService.CampaignTemplateService
	p.svc.CampaignService.MailService = &Email{Common: p.svc.Common, EmailRepository: &repository.Email{DB: p.db}}
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	templateID := p.stepTemplate(stepID)
	now := time.Now().UTC()
	emailID := uuid.New()
	p.create(&database.Email{ID: &emailID, CreatedAt: &now, UpdatedAt: &now, Name: "broken", Content: "{{ .Broken",
		MailFrom: "sender@example.com", From: "Sender <sender@example.com>", Subject: "Hello"})
	p.setTemplate(templateID, map[string]any{"email_id": emailID})
	usable, err := p.svc.templateUsable(p.ctx, programUsableKey{templateID: templateID}, nil, nil)
	if err != nil || usable {
		t.Fatalf("a template whose email does not parse must not be usable: %v %v", usable, err)
	}
	p.db.Model(&database.Email{}).Where("id = ?", emailID).Update("content", "Hello {{.FirstName}}")
	usable, err = p.svc.templateUsable(p.ctx, programUsableKey{templateID: templateID}, nil, nil)
	if err != nil || !usable {
		t.Fatalf("a template whose email parses must be usable: %v %v", usable, err)
	}
	// the sender holds a subject that does not parse, so the scheduler skips it
	p.db.Model(&database.Email{}).Where("id = ?", emailID).Update("subject", "Hello {{.FirstName")
	usable, err = p.svc.templateUsable(p.ctx, programUsableKey{templateID: templateID}, nil, nil)
	if err != nil || usable {
		t.Fatalf("a template whose subject does not parse must not be usable: %v %v", usable, err)
	}
	// a language of the template is checked with its own email
	p.db.Model(&database.Email{}).Where("id = ?", emailID).Update("subject", "Hello")
	p.setTemplate(templateID, map[string]any{"language": "en"})
	germanEmail := uuid.New()
	p.create(&database.Email{ID: &germanEmail, CreatedAt: &now, UpdatedAt: &now, Name: "broken german", Content: "Hallo {{ .Broken",
		MailFrom: "sender@example.com", From: "Sender <sender@example.com>", Subject: "Hallo"})
	rowID := uuid.New()
	p.create(&database.CampaignTemplateLanguage{ID: &rowID, CreatedAt: &now, UpdatedAt: &now,
		CampaignTemplateID: &templateID, Language: "de", EmailID: &germanEmail, IsUsable: true})
	german := programUsableKey{templateID: templateID, language: "de"}
	if usable, err := p.svc.templateUsable(p.ctx, german, nil, nil); err != nil || usable {
		t.Fatalf("a language whose email does not parse must not be usable: %v %v", usable, err)
	}
	if usable, err := p.svc.templateUsable(p.ctx, programUsableKey{templateID: templateID}, nil, nil); err != nil || !usable {
		t.Fatalf("the template language must stay usable: %v %v", usable, err)
	}
}

// TestAdvanceAtEndMakesNoCampaign checks a person parked at the program end
// does not make a hidden campaign that would never send
func TestAdvanceAtEndMakesNoCampaign(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.step(programID, 0, true)
	// whole microseconds, the precision postgres stores
	end := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	p.setProgram(programID, map[string]any{"end_at": end})
	e := p.enroll(programID, p.recipient("alice@example.com"), 0)
	if err := p.svc.advanceEnrollment(p.ctx, nil, p.loadProgram(programID), e, time.Now(), nil, nil); err != nil {
		t.Fatalf("advance: %v", err)
	}
	var count int64
	p.db.Model(&database.Campaign{}).Where("program_id = ?", programID).Count(&count)
	if count != 0 {
		t.Fatalf("expected no hidden campaign, got %d", count)
	}
	if row := p.enrollment(e.ID); row.NextDueAt == nil || !row.NextDueAt.Equal(end) {
		t.Fatalf("expected the person parked at the end, got %v", row.NextDueAt)
	}
}

// TestCatchUpIsSpread checks a person overdue by more than the grace, for
// example after downtime, is sent at a time drawn over the spread from now
// and not at once
func TestCatchUpIsSpread(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"spread_minutes": 8 * 60})
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	program := p.loadProgram(programID)
	now := time.Now()
	later := 0
	for i := 0; i < 10; i++ {
		alice := p.recipient(uuid.NewString() + "@example.com")
		e := p.enroll(programID, alice, 0)
		overdue := now.Add(-3 * time.Hour)
		e.NextDueAt = &overdue
		if err := p.svc.advanceEnrollment(p.ctx, nil, program, e, now, nil, nil); err != nil {
			t.Fatalf("advance: %v", err)
		}
		sends := p.sendsOf(campaignID, alice)
		if len(sends) != 1 || sends[0].SendAt == nil || sends[0].SendAt.Before(now.Add(-time.Second)) ||
			sends[0].SendAt.After(now.Add(8*time.Hour+time.Minute)) {
			t.Fatalf("expected one send in the spread from now, got %+v", sends)
		}
		if sends[0].SendAt.After(now.Add(time.Minute)) {
			later++
		}
	}
	if later == 0 {
		t.Fatal("overdue people must be spread, not all sent at once")
	}
}

// TestRemoveLandingKeepsUsableRule checks removing a page or proxy only marks
// a template as not usable when it loses its landing and has no other one
func TestRemoveLandingKeepsUsableRule(t *testing.T) {
	p := newProgramServiceTest(t)
	repo := &repository.CampaignTemplate{DB: p.db}
	programID := p.program(model.ProgramLoopComplete)
	page, proxy := uuid.New(), uuid.New()
	afterOnly := p.stepTemplate(p.step(programID, 0, true))
	p.setTemplate(afterOnly, map[string]any{"after_landing_page_id": page, "landing_page_id": uuid.New()})
	withProxy := p.stepTemplate(p.step(programID, 1, true))
	p.setTemplate(withProxy, map[string]any{"landing_page_id": page, "landing_proxy_id": proxy})
	pageOnly := p.stepTemplate(p.step(programID, 2, true))
	p.setTemplate(pageOnly, map[string]any{"landing_page_id": page})
	if err := repo.RemovePageIDFromAll(p.ctx, &page); err != nil {
		t.Fatalf("remove page: %v", err)
	}
	if row := p.templateRow(afterOnly); !row.IsUsable || row.AfterLandingPageID != nil {
		t.Fatalf("an after page removed must keep the template usable: %+v", row)
	}
	if row := p.templateRow(withProxy); !row.IsUsable || row.LandingPageID != nil {
		t.Fatalf("a template with a landing proxy left must stay usable: %+v", row)
	}
	if row := p.templateRow(pageOnly); row.IsUsable || row.LandingPageID != nil {
		t.Fatalf("a template with no landing left must not be usable: %+v", row)
	}
	if err := repo.RemoveProxyIDFromAll(p.ctx, &proxy); err != nil {
		t.Fatalf("remove proxy: %v", err)
	}
	if row := p.templateRow(withProxy); row.IsUsable || row.LandingProxyID != nil {
		t.Fatalf("a template with no landing left must not be usable: %+v", row)
	}
}

// TestSenderHoldsProgramTemplateWithBrokenSubject checks a subject that does
// not parse is found before any row is tried, so the program send is held and
// planned again instead of being saved as a failed send, while a subject that
// parses goes on to the send
func TestSenderHoldsProgramTemplateWithBrokenSubject(t *testing.T) {
	for name, subject := range map[string]string{
		"broken": "Hello {{.FirstName",
		"parses": "Hello {{.FirstName}}",
	} {
		t.Run(name, func(t *testing.T) {
			p := newProgramSenderTest(t)
			for _, event := range []string{
				data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT,
				data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED,
			} {
				if cache.EventIDByName[event] == nil {
					id := uuid.New()
					cache.EventIDByName[event] = &id
				}
				cache.EventNameByID[cache.EventIDByName[event].String()] = event
			}
			p.svc.CampaignService.MailService = &Email{Common: p.svc.Common, EmailRepository: &repository.Email{DB: p.db}}
			p.svc.CampaignService.SMTPConfigService = &SMTPConfiguration{Common: p.svc.Common,
				SMTPConfigurationRepository: &repository.SMTPConfiguration{DB: p.db}}
			programID := p.program(model.ProgramLoopComplete)
			stepID := p.step(programID, 0, true)
			templateID := p.stepTemplate(stepID)
			now := time.Now().UTC()
			domainID, emailID, pageID, smtpID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			p.create(&database.Domain{ID: domainID, CreatedAt: &now, UpdatedAt: &now, Name: "subject.example.com"})
			p.create(&database.Email{ID: &emailID, CreatedAt: &now, UpdatedAt: &now, Name: "subject " + name,
				Content: "Hello {{.FirstName}}", MailFrom: "sender@example.com",
				From: "Sender <sender@example.com>", Subject: subject})
			if err := p.db.AutoMigrate(&database.SMTPConfiguration{}, &database.SMTPHeader{}); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			// nothing listens on port 1, so no mail can leave the test
			p.create(&database.SMTPConfiguration{ID: smtpID, CreatedAt: &now, UpdatedAt: &now,
				Name: "smtp " + name, Host: "127.0.0.1", Port: 1})
			p.setTemplate(templateID, map[string]any{
				"domain_id": domainID, "email_id": emailID, "landing_page_id": pageID,
				"smtp_configuration_id": smtpID,
			})
			campaignID := p.stepCampaign(programID, stepID, 0)
			sendID := p.sendAt(campaignID, p.recipient("alice@example.com"), now.Add(-time.Minute), false)
			// read the row with its recipient, as the sender does
			rows, err := p.svc.CampaignRecipientRepository.GetUnsendRecipientsForSending(
				p.ctx, 1000, &repository.CampaignRecipientOption{WithRecipient: true},
			)
			if err != nil || len(rows) != 1 {
				t.Fatalf("read due row: %v %d", err, len(rows))
			}
			campaign, err := p.svc.CampaignRepository.GetByID(p.ctx, &campaignID, &repository.CampaignOption{IncludeProgramManaged: true})
			if err != nil {
				t.Fatalf("load campaign: %v", err)
			}
			_ = p.svc.CampaignService.sendCampaignMessagesWithTemplate(p.ctx, authorizedSession(t), campaign, templateID, rows)
			if row := p.campaignRow(campaignID); row.ClosedAt != nil {
				t.Fatal("the hidden campaign must stay open")
			}
			row := p.campaignRecipient(sendID)
			if name == "broken" {
				if row.CancelledAt == nil || row.SentAt != nil || row.LastAttemptAt != nil {
					t.Fatalf("the send must be held before it is tried, cancelled %v sent %v tried %v",
						row.CancelledAt, row.SentAt, row.LastAttemptAt)
				}
				return
			}
			if row.LastAttemptAt == nil || row.CancelledAt != nil || row.SentAt != nil {
				t.Fatalf("a subject that parses must go on to the send, cancelled %v tried %v sent %v",
					row.CancelledAt, row.LastAttemptAt, row.SentAt)
			}
		})
	}
}

// newProgramSenderTest is a lifecycle test whose campaign service sends
// through the template service and plans program sends through the program
func newProgramSenderTest(t *testing.T, more ...testdb.Step) *programTest {
	t.Helper()
	p := newProgramLifecycleTest(t, append([]testdb.Step{
		testdb.AutoMigrate(
			&database.Domain{},
			&database.Proxy{},
			&database.Page{},
			&database.Email{},
			&database.SMTPConfiguration{},
			&database.APISender{},
			&database.Identifier{},
			&database.Company{},
		),
	}, more...)...)
	p.svc.CampaignService.CampaignTemplateService = &CampaignTemplate{
		Common:                     p.svc.Common,
		CampaignTemplateRepository: &repository.CampaignTemplate{DB: p.db},
	}
	p.svc.CampaignService.ProgramService = p.svc
	return p
}

// sendWith runs the sender for the given sends of a program campaign, each
// with its stamped language
func (p *programTest) sendWith(campaignID, templateID uuid.UUID, sendIDs ...uuid.UUID) error {
	p.t.Helper()
	campaign, err := p.svc.CampaignRepository.GetByID(p.ctx, &campaignID, &repository.CampaignOption{IncludeProgramManaged: true})
	if err != nil {
		p.t.Fatalf("load campaign: %v", err)
	}
	rows := []*model.CampaignRecipient{}
	for _, id := range sendIDs {
		row := p.campaignRecipient(id)
		cr := &model.CampaignRecipient{
			ID:          nullable.NewNullableWithValue(id),
			CampaignID:  nullable.NewNullableWithValue(campaignID),
			RecipientID: nullable.NewNullableWithValue(*row.RecipientID),
		}
		// the sender splits the rows by their stamped language
		if row.Language != nil {
			cr.Language = nullable.NewNullableWithValue(*row.Language)
		}
		rows = append(rows, cr)
	}
	return p.svc.CampaignService.sendCampaignMessagesWithTemplate(p.ctx, authorizedSession(p.t), campaign, templateID, rows)
}

// TestSenderHoldsProgramCampaignWithBrokenTemplate checks the sender keeps a
// hidden campaign open when its template has no domain or is gone, and holds
// the sends by cancelling them, so their people are planned again as if the
// step was not given, see TestSenderHeldSendIsReplanned
func TestSenderHoldsProgramCampaignWithBrokenTemplate(t *testing.T) {
	for name, deleted := range map[string]bool{"no domain": false, "deleted": true} {
		t.Run(name, func(t *testing.T) {
			p := newProgramSenderTest(t)
			programID := p.program(model.ProgramLoopComplete)
			stepID := p.step(programID, 0, false)
			templateID := p.stepTemplate(stepID)
			campaignID := p.stepCampaign(programID, stepID, 0)
			alice := p.recipient("alice@example.com")
			now := time.Now()
			sendID := p.sendAt(campaignID, alice, now.Add(-time.Minute), false)
			if deleted {
				p.db.Where("id = ?", templateID).Delete(&database.CampaignTemplate{})
			}
			if err := p.sendWith(campaignID, templateID, sendID); err != nil {
				t.Fatalf("a held program send is no error: %v", err)
			}
			if row := p.campaignRow(campaignID); row.ClosedAt != nil {
				t.Fatal("the hidden campaign must stay open")
			}
			row := p.campaignRecipient(sendID)
			if row.CancelledAt == nil || row.SentAt != nil {
				t.Fatalf("the send must be held, cancelled %v sent %v", row.CancelledAt, row.SentAt)
			}
		})
	}
}

// TestSenderKeepsProgramCampaignOnReadError checks a failed template read does
// not close a hidden campaign or touch its sends, the next run tries again
func TestSenderKeepsProgramCampaignOnReadError(t *testing.T) {
	p := newProgramSenderTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	templateID := p.stepTemplate(stepID)
	campaignID := p.stepCampaign(programID, stepID, 0)
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	sendID := p.sendAt(campaignID, p.recipient("alice@example.com"), at, false)
	if err := p.db.Migrator().DropTable(&database.CampaignTemplate{}); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := p.sendWith(campaignID, templateID, sendID); err == nil {
		t.Fatal("expected the read error")
	}
	if row := p.campaignRow(campaignID); row.ClosedAt != nil {
		t.Fatal("a read error must not close the hidden campaign")
	}
	row := p.campaignRecipient(sendID)
	if row.CancelledAt != nil || row.SendAt == nil || !row.SendAt.Equal(at) {
		t.Fatalf("the send must be left as it was, cancelled %v send at %v", row.CancelledAt, row.SendAt)
	}
}

// TestTickClosesDraftPastEnd checks a draft whose end passes is closed like
// any program
func TestTickClosesDraftPastEnd(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"start_at": nil, "started_at": nil, "end_at": time.Now().UTC().Add(-time.Minute)})
	p.svc.lastMembershipAt = time.Now()
	p.svc.lastRetentionAt = time.Now()
	if err := p.svc.Tick(p.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	p.waitForCloses(t)
	if !p.loadProgram(programID).IsClosed() {
		t.Fatalf("expected the draft closed at its end")
	}
}

// TestTickRetriesFailedEndDateClose checks a failed close at the end date is
// held back for programCloseRetryEvery and then tried again by a tick
func TestTickRetriesFailedEndDateClose(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"end_at": time.Now().UTC().Add(-time.Minute)})
	alice := p.recipient("alice@example.com")
	p.enroll(programID, alice, 0)
	p.svc.lastMembershipAt = time.Now()
	p.svc.lastRetentionAt = time.Now()

	restore := failEnrollmentStop(t, p.db)
	if err := p.svc.Tick(p.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	p.waitForCloses(t)
	if p.loadProgram(programID).IsClosed() {
		t.Fatalf("the failed close must not mark the program closed")
	}
	if _, ok := p.svc.closeFailureAuditAt[programID]; !ok {
		t.Fatalf("the failed close must be audited")
	}
	restore()
	// the next tick waits for the retry time
	if err := p.svc.Tick(p.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	p.waitForCloses(t)
	if p.loadProgram(programID).IsClosed() {
		t.Fatalf("a failed close must wait before it is tried again")
	}
	p.svc.closeRetryAt[programID] = time.Now().Add(-time.Second)
	if err := p.svc.Tick(p.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	p.waitForCloses(t)
	if !p.loadProgram(programID).IsClosed() {
		t.Fatalf("the tick after the retry time must finish the close")
	}
	if _, ok := p.svc.closeRetryAt[programID]; ok {
		t.Fatalf("a finished close clears the retry time")
	}
	if _, ok := p.svc.closeFailureAuditAt[programID]; ok {
		t.Fatalf("a finished close clears the failure mark")
	}
}

// TestDeliveredStepsSurviveTemplateReadd checks a template removed and added
// again in the same loop is not sent twice to a person who had it
func TestDeliveredStepsSurviveTemplateReadd(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	step1 := p.step(programID, 0, true)
	step2 := p.step(programID, 1, true)
	campaign1 := p.stepCampaign(programID, step1, 0)
	program := p.loadProgram(programID)
	template1 := program.Steps[0].CampaignTemplateID.MustGet()
	p.db.Model(&database.Campaign{}).Where("id = ?", campaign1).Update("campaign_template_id", template1)
	alice := p.recipient("alice@example.com")
	p.enroll(programID, alice, 0)
	p.sendAt(campaign1, alice, time.Now().Add(-time.Hour), true)

	// the step of template 1 is removed and the template added again as a new
	// step, behind step 2
	readd := &model.ProgramStep{}
	readd.CampaignTemplateID.Set(template1)
	readd.Position.Set(1)
	keep := &model.ProgramStep{}
	keep.ID.Set(step2)
	keep.CampaignTemplateID.Set(program.Steps[1].CampaignTemplateID.MustGet())
	keep.Position.Set(0)
	if err := p.svc.ProgramRepository.ReplaceSteps(p.ctx, &programID, []*model.ProgramStep{keep, readd}); err != nil {
		t.Fatalf("replace steps: %v", err)
	}
	program = p.loadProgram(programID)
	deliveries, err := p.svc.ProgramRepository.GetLoopDeliveries(p.ctx, &programID, &alice, nil, 0)
	if err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	left := undeliveredSteps(program.Steps, deliveredSteps(program.Steps, deliveries))
	if len(left) != 1 || left[0].ID.MustGet() != step2 {
		t.Fatalf("only step 2 is left, got %d steps", len(left))
	}
}

// TestSenderSkipsEndedProgram checks the campaign sender sends nothing of a
// hidden campaign whose program end has passed, while a program that runs
// goes on to the send
func TestSenderSkipsEndedProgram(t *testing.T) {
	p := newProgramLifecycleTest(t)
	p.svc.CampaignService.ProgramService = p.svc
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopComplete)
	campaigns, sends := p.manyCampaigns(programID, 1)
	campaignID := campaigns[0]
	recipients := []*model.CampaignRecipient{}
	for _, id := range sends {
		r, err := p.svc.CampaignRecipientRepository.GetByID(p.ctx, &id, &repository.CampaignRecipientOption{})
		if err != nil {
			t.Fatalf("load send: %v", err)
		}
		recipients = append(recipients, r)
	}

	// a running program goes past the end check, the test campaign has no
	// template so the send stops there
	p.setProgram(programID, map[string]any{"end_at": time.Now().UTC().Add(time.Hour)})
	err := p.svc.CampaignService.sendCampaignMessages(p.ctx, session, campaignID.String(), recipients)
	if err == nil || !strings.Contains(err.Error(), "no template") {
		t.Fatalf("a running program must reach the send, got %v", err)
	}

	// an end that has passed skips the whole batch of the campaign
	p.setProgram(programID, map[string]any{"end_at": time.Now().UTC().Add(-time.Minute)})
	if err := p.svc.CampaignService.sendCampaignMessages(p.ctx, session, campaignID.String(), recipients); err != nil {
		t.Fatalf("an ended program must skip the send without an error: %v", err)
	}
	for _, id := range sends {
		row := p.campaignRecipient(id)
		if row.SentAt != nil || row.CancelledAt != nil {
			t.Fatalf("a skipped send stays unsent for the close to cancel: %+v", row)
		}
	}
}

// TestIsEndedByID checks the end read of the sender
func TestIsEndedByID(t *testing.T) {
	p := newProgramServiceTest(t)
	repo := p.svc.ProgramRepository
	now := time.Now()
	programID := p.program(model.ProgramLoopComplete)
	check := func(want bool, id uuid.UUID) {
		t.Helper()
		got, err := repo.IsEndedByID(p.ctx, &id, now)
		if err != nil || got != want {
			t.Fatalf("ended = %v %v, want %v", got, err, want)
		}
	}
	// no end runs on
	check(false, programID)
	p.setProgram(programID, map[string]any{"end_at": now.UTC().Add(time.Minute)})
	check(false, programID)
	p.setProgram(programID, map[string]any{"end_at": now.UTC()})
	check(true, programID)
	// a program that is gone sends nothing more
	check(true, uuid.New())
}

// TestSenderPausesCampaignOfEndedProgram checks the sender pauses the hidden
// campaign of an ended program, so the due read leaves its rows out and they
// can not fill the batch of other campaigns. The tick keeps the pause while
// the program is past its end and not closed, a later end date resumes it,
// and the close clears it.
func TestSenderPausesCampaignOfEndedProgram(t *testing.T) {
	p := newProgramLifecycleTest(t)
	p.svc.CampaignService.ProgramService = p.svc
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopComplete)
	campaigns, sends := p.manyCampaigns(programID, 1)
	campaignID := campaigns[0]
	p.db.Model(&database.CampaignRecipient{}).Where("id = ?", sends[0]).
		Update("send_at", time.Now().UTC().Add(-time.Minute))
	due := func() int {
		t.Helper()
		rows, err := p.svc.CampaignRecipientRepository.GetUnsendRecipientsForSending(p.ctx, 1000, &repository.CampaignRecipientOption{})
		if err != nil {
			t.Fatalf("due read: %v", err)
		}
		return len(rows)
	}
	pausedAt := func() *time.Time {
		t.Helper()
		var c database.Campaign
		if err := p.db.Where("id = ?", campaignID).First(&c).Error; err != nil {
			t.Fatalf("load campaign: %v", err)
		}
		return c.PausedAt
	}
	if due() != 1 {
		t.Fatal("the send must be due before the end")
	}
	recipient, err := p.svc.CampaignRecipientRepository.GetByID(p.ctx, &sends[0], &repository.CampaignRecipientOption{})
	if err != nil {
		t.Fatalf("load send: %v", err)
	}
	p.setProgram(programID, map[string]any{"end_at": time.Now().UTC().Add(-time.Minute)})
	if err := p.svc.CampaignService.sendCampaignMessages(p.ctx, session, campaignID.String(), []*model.CampaignRecipient{recipient}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if pausedAt() == nil || due() != 0 {
		t.Fatal("the campaign of an ended program must be paused and its rows left out of the due read")
	}
	// the tick keeps the pause while the program is past its end
	if _, err := p.svc.ProgramRepository.ReconcileCampaignPause(p.ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if pausedAt() == nil {
		t.Fatal("the tick must not resume the campaign of an ended program")
	}
	// an end moved later resumes it on the next tick
	p.setProgram(programID, map[string]any{"end_at": time.Now().UTC().Add(time.Hour)})
	if _, err := p.svc.ProgramRepository.ReconcileCampaignPause(p.ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if pausedAt() != nil || due() != 1 {
		t.Fatal("a later end date must resume the campaign")
	}
	// the tick also pauses the campaigns of a program found past its end
	p.setProgram(programID, map[string]any{"end_at": time.Now().UTC().Add(-time.Minute)})
	if _, err := p.svc.ProgramRepository.ReconcileCampaignPause(p.ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if pausedAt() == nil {
		t.Fatal("the tick must pause the campaign of an ended program")
	}
	// the close cancels the send and leaves the closed campaign unpaused
	if err := p.svc.closeWait(p.ctx, session, &programID); err != nil {
		t.Fatalf("close: %v", err)
	}
	if pausedAt() != nil {
		t.Fatal("a closed campaign must not stay paused")
	}
	if row := p.campaignRecipient(sends[0]); row.CancelledAt == nil {
		t.Fatal("the close must cancel the send")
	}
}
