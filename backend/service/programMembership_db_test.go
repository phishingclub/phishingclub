package service

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
)

// TestReturningCompletedGetsCancelledStep checks a completed person who left
// and whose last send was cancelled is made active again when they come
// back, while one whose send still waits stays completed
func TestReturningCompletedGetsCancelledStep(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, true)
	stepB := p.step(programID, 1, true)
	campaignA := p.stepCampaign(programID, stepA, 0)
	campaignB := p.stepCampaign(programID, stepB, 0)
	now := time.Now().UTC()
	completed := func(email string, missing time.Time, cancelled bool) *database.ProgramEnrollment {
		rid := p.recipient(email)
		e := p.enroll(programID, rid, 0)
		p.sendAt(campaignA, rid, now.Add(-72*time.Hour), true)
		last := p.sendAt(campaignB, rid, now.Add(time.Hour), false)
		if cancelled {
			if err := p.db.Model(&database.CampaignRecipient{}).Where("id = ?", last).Update("cancelled_at", now).Error; err != nil {
				t.Fatalf("cancel: %v", err)
			}
		}
		p.setEnrollment(e.ID, map[string]any{
			"status": model.ProgramEnrollmentCompleted, "completed_at": now, "next_due_at": nil,
			"position": 2, "last_step_id": stepB, "missing_since": missing,
		})
		row := p.enrollment(e.ID)
		return &row
	}
	alice := completed("alice@example.com", now.Add(-2*programMissingGrace), true)
	bob := completed("bob@example.com", now.Add(-10*time.Minute), false)

	p.passMembers(p.loadProgram(programID),
		[]*uuid.UUID{alice.RecipientID, bob.RecipientID},
		[]*database.ProgramEnrollment{alice, bob}, now)

	row := p.enrollment(alice.ID)
	if row.Status != model.ProgramEnrollmentActive || row.CompletedAt != nil || row.MissingSince != nil || row.NextDueAt == nil {
		t.Fatalf("alice must be active again with a next send: %s %v %v %v", row.Status, row.CompletedAt, row.MissingSince, row.NextDueAt)
	}
	row = p.enrollment(bob.ID)
	if row.Status != model.ProgramEnrollmentCompleted || row.MissingSince != nil {
		t.Fatalf("bob still has his send, he stays completed and is no longer missing: %s %v", row.Status, row.MissingSince)
	}
}

// membershipProgram is a started program whose one group holds members
func (p *programTest) membershipProgram(members ...uuid.UUID) (uuid.UUID, uuid.UUID) {
	p.t.Helper()
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	groupID := p.group("group " + programID.String())
	p.create(&database.ProgramRecipientGroup{ProgramID: &programID, RecipientGroupID: &groupID})
	for _, id := range members {
		member := id
		p.create(&database.RecipientGroupRecipient{RecipientID: &member, RecipientGroupID: &groupID})
	}
	return programID, campaignID
}

// listedProgram reads a program the way the membership pass lists it
func (p *programTest) listedProgram(id uuid.UUID) *model.Program {
	p.t.Helper()
	program, err := p.svc.ProgramRepository.GetByID(p.ctx, &id, &repository.ProgramOption{WithSteps: true, WithRecipientGroups: true})
	if err != nil {
		p.t.Fatalf("load program: %v", err)
	}
	return program
}

// TestMembershipPassCancelsSendsOfPeopleWhoLeft checks every membership pass
// cancels the unsent sends left behind by people who exited, for example
// after a cancel that failed, and of completed people who left the groups for
// longer than the grace period, while members and completed people within the
// grace keep theirs
func TestMembershipPassCancelsSendsOfPeopleWhoLeft(t *testing.T) {
	p := newProgramLifecycleTest(t)
	alice := p.recipient("alice@example.com")
	programID, campaignID := p.membershipProgram(alice)
	now := time.Now().UTC()
	ea := p.enroll(programID, alice, 0)
	aliceSend := p.sendAt(campaignID, alice, now.Add(time.Hour), false)

	bob := p.recipient("bob@example.com")
	eb := p.enroll(programID, bob, 0)
	p.setEnrollment(eb.ID, map[string]any{"status": model.ProgramEnrollmentExited, "exited_at": now, "next_due_at": nil})
	bobSend := p.sendAt(campaignID, bob, now.Add(time.Hour), false)

	carol := p.recipient("carol@example.com")
	ec := p.enroll(programID, carol, 0)
	p.setEnrollment(ec.ID, map[string]any{"status": model.ProgramEnrollmentCompleted, "completed_at": now, "next_due_at": nil})
	carolSend := p.sendAt(campaignID, carol, now.Add(time.Hour), false)

	if err := p.svc.resolveListedProgram(p.ctx, p.listedProgram(programID)); err != nil {
		t.Fatalf("membership pass: %v", err)
	}
	if row := p.campaignRecipient(bobSend); row.CancelledAt == nil {
		t.Fatal("the send left behind by an exited person must be cancelled")
	}
	if row := p.campaignRecipient(aliceSend); row.CancelledAt != nil {
		t.Fatal("a member keeps their send")
	}
	c := p.enrollment(ec.ID)
	if c.MissingSince == nil || c.Status != model.ProgramEnrollmentCompleted {
		t.Fatalf("a completed person who left is marked missing and stays completed, got %s %v", c.Status, c.MissingSince)
	}
	if row := p.campaignRecipient(carolSend); row.CancelledAt != nil {
		t.Fatal("a completed person within the grace keeps their send")
	}

	// past the grace the completed person loses their send
	p.setEnrollment(ec.ID, map[string]any{"missing_since": now.Add(-2 * programMissingGrace)})
	if err := p.svc.resolveListedProgram(p.ctx, p.listedProgram(programID)); err != nil {
		t.Fatalf("membership pass: %v", err)
	}
	if row := p.campaignRecipient(carolSend); row.CancelledAt == nil {
		t.Fatal("a completed person who left must lose their unsent send after the grace")
	}
	if c := p.enrollment(ec.ID); c.Status != model.ProgramEnrollmentCompleted {
		t.Fatalf("the completed person keeps their status, got %s", c.Status)
	}
	if a := p.enrollment(ea.ID); a.Status != model.ProgramEnrollmentActive || a.MissingSince != nil {
		t.Fatal("the member must be unchanged")
	}
}

// TestCompletedPersonBackClearsMissing checks a completed person who comes
// back in the groups loses the missing mark. Their one template was sent, so
// they have none left and stay completed
func TestCompletedPersonBackClearsMissing(t *testing.T) {
	p := newProgramLifecycleTest(t)
	alice := p.recipient("alice@example.com")
	programID, campaignID := p.membershipProgram(alice)
	p.send(campaignID, alice, true)
	e := p.enroll(programID, alice, 0)
	p.setEnrollment(e.ID, map[string]any{
		"status": model.ProgramEnrollmentCompleted, "next_due_at": nil, "missing_since": time.Now().UTC(),
	})
	if err := p.svc.resolveListedProgram(p.ctx, p.listedProgram(programID)); err != nil {
		t.Fatalf("membership pass: %v", err)
	}
	if row := p.enrollment(e.ID); row.MissingSince != nil || row.Status != model.ProgramEnrollmentCompleted {
		t.Fatalf("expected completed without the missing mark, got %s %v", row.Status, row.MissingSince)
	}
}

// TestMembershipPassExitsLeaversInChunks checks more leavers than one chunk
// are all exited and the lock is let go after the pass
func TestMembershipPassExitsLeaversInChunks(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID, _ := p.membershipProgram()
	n := repository.ProgramWriteChunk + 7
	now := time.Now().UTC()
	missing := now.Add(-2 * programMissingGrace)
	recipients := make([]*database.Recipient, 0, n)
	enrollments := make([]*database.ProgramEnrollment, 0, n)
	for i := 0; i < n; i++ {
		id, eid := uuid.New(), uuid.New()
		email := id.String() + "@example.com"
		recipients = append(recipients, &database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email})
		enrollments = append(enrollments, &database.ProgramEnrollment{
			ID: &eid, CreatedAt: &now, UpdatedAt: &now, ProgramID: &programID, RecipientID: &id,
			RoundStartAt: &now, NextDueAt: &now, MissingSince: &missing, Status: model.ProgramEnrollmentActive,
		})
	}
	for _, rows := range []any{recipients, enrollments} {
		if err := p.db.CreateInBatches(rows, 500).Error; err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	if err := p.svc.resolveListedProgram(p.ctx, p.listedProgram(programID)); err != nil {
		t.Fatalf("membership pass: %v", err)
	}
	var exited int64
	p.db.Model(&database.ProgramEnrollment{}).
		Where("program_id = ? AND status = ?", programID, model.ProgramEnrollmentExited).Count(&exited)
	if exited != int64(n) {
		t.Fatalf("expected %d exited, got %d", n, exited)
	}
	if !lockIsFree(p.svc) {
		t.Fatal("the pass must let the lock go")
	}
}

// TestMembershipChunksStopWhenGroupsChange checks the chunked writes of a pass
// stop when the program groups change after it was listed
func TestMembershipChunksStopWhenGroupsChange(t *testing.T) {
	p := newProgramLifecycleTest(t)
	alice := p.recipient("alice@example.com")
	programID, _ := p.membershipProgram(alice)
	listed := p.listedProgram(programID)
	running := p.svc.runsWithGroupsOf(p.ctx, listed)
	if !running(p.loadProgram(programID)) {
		t.Fatal("expected the program to run with its groups")
	}
	p.db.Where("program_id = ?", programID).Delete(&database.ProgramRecipientGroup{})
	if running(p.loadProgram(programID)) {
		t.Fatal("a removed group must stop the writes")
	}
	members := []*uuid.UUID{&alice}
	if err := p.svc.resolveListedProgramWith(p.ctx, listed, members); err != nil {
		t.Fatalf("membership pass: %v", err)
	}
	if count, _ := p.svc.ProgramRepository.CountEnrollments(p.ctx, &programID); count != 0 {
		t.Fatalf("no one may be enrolled from a group that was removed, got %d", count)
	}
}

// TestFirstPassRedrawsStalePeople checks people stored by a first pass that
// stopped, for example when the program was made a draft, get their first
// send drawn again when the program starts, so they are not all due at once
func TestFirstPassRedrawsStalePeople(t *testing.T) {
	p := newProgramLifecycleTest(t)
	alice := p.recipient("alice@example.com")
	bob := p.recipient("bob@example.com")
	programID, _ := p.membershipProgram(alice, bob)
	p.setProgram(programID, map[string]any{"started_at": nil})
	p.setProgram(programID, map[string]any{"spread_minutes": 24 * 60})
	stale := time.Now().Add(-30 * 24 * time.Hour).UTC()
	e := p.enroll(programID, alice, 0)
	p.setEnrollment(e.ID, map[string]any{"round_start_at": stale, "next_due_at": stale})
	if err := p.svc.resolveListedProgram(p.ctx, p.listedProgram(programID)); err != nil {
		t.Fatalf("membership pass: %v", err)
	}
	now := time.Now()
	row := p.enrollment(e.ID)
	if row.NextDueAt == nil || row.NextDueAt.Before(now.Add(-time.Minute)) || row.RoundStartAt.Before(now.Add(-time.Minute)) {
		t.Fatalf("expected the first send drawn again from now, got round %v due %v", row.RoundStartAt, row.NextDueAt)
	}
	if p.loadProgram(programID).StartedAt == nil {
		t.Fatal("expected the program marked started")
	}
	if count, _ := p.svc.ProgramRepository.CountActiveEnrollments(p.ctx, &programID); count != 2 {
		t.Fatalf("expected both members enrolled, got %d", count)
	}
}

// TestProgramRecipientDeleteRacesMembershipPass checks a membership pass
// that read the enrollments before a person was deleted does not make the
// unlinked enrollment active again from its stale copy
func TestProgramRecipientDeleteRacesMembershipPass(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID, alice, e := p.exitedMember()
	listed := p.listedProgram(programID)
	members, err := p.svc.resolveMembership(p.ctx, listed)
	if err != nil {
		t.Fatalf("members: %v", err)
	}
	existing, err := p.svc.ProgramRepository.GetEnrollmentPlansByProgramID(p.ctx, &programID)
	if err != nil || len(existing) != 2 {
		t.Fatalf("existing: %d %v", len(existing), err)
	}
	// the person is deleted between the read and the writes of the pass
	p.deleteRecipient(alice)
	p.passMembers(listed, members, existing, time.Now())
	p.checkUnlinkedStaysOut(programID, e.ID)
}

// lockFreeBetweenEnrollmentWrites reports, once the work is done, whether
// another caller got the lifecycle lock between two writes of enrollments,
// see lockFreeBetweenWrites
func (p *programTest) lockFreeBetweenEnrollmentWrites() func() bool {
	p.t.Helper()
	var started, sawFree atomic.Bool
	got := make(chan struct{})
	name := "test:enrollment_lock_waiter"
	hook := func(db *gorm.DB) {
		if db.Statement.Table != database.PROGRAM_ENROLLMENT_TABLE {
			return
		}
		if !started.Swap(true) {
			go func() {
				p.svc.lifecycleMu.Lock()
				close(got)
				p.svc.lifecycleMu.Unlock()
			}()
			return
		}
		select {
		case <-got:
			sawFree.Store(true)
		default:
		}
	}
	if err := p.db.Callback().Update().Before("gorm:begin_transaction").Register(name, hook); err != nil {
		p.t.Fatalf("register hook: %v", err)
	}
	p.t.Cleanup(func() { _ = p.db.Callback().Update().Remove(name) })
	return func() bool {
		if started.Load() {
			select {
			case <-got:
			case <-time.After(5 * time.Second):
			}
		}
		return sawFree.Load()
	}
}

// TestMembershipPassWritesReturnersInChunks checks the people who come back
// to the groups are written in chunks after the lock is let go, with the lock
// free between two chunks, and that every one of them is active again
func TestMembershipPassWritesReturnersInChunks(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.step(programID, 0, true)
	groupID := p.group("staff")
	p.assignGroup(programID, groupID)
	n := 2*repository.ProgramWriteChunk + 10
	now := time.Now().UTC()
	exitedAt := now.Add(-2 * time.Hour)
	recipients := make([]*database.Recipient, 0, n)
	links := make([]*database.RecipientGroupRecipient, 0, n)
	enrollments := make([]*database.ProgramEnrollment, 0, n)
	for i := 0; i < n; i++ {
		rid, eid := uuid.New(), uuid.New()
		email := fmt.Sprintf("person%d@example.com", i)
		recipients = append(recipients, &database.Recipient{ID: &rid, CreatedAt: &now, UpdatedAt: &now, Email: &email})
		links = append(links, &database.RecipientGroupRecipient{RecipientID: &rid, RecipientGroupID: &groupID})
		enrollments = append(enrollments, &database.ProgramEnrollment{
			ID: &eid, CreatedAt: &now, UpdatedAt: &now, ProgramID: &programID, RecipientID: &rid,
			Status: model.ProgramEnrollmentExited, ExitedAt: &exitedAt, RoundStartAt: &exitedAt,
		})
	}
	for _, rows := range []any{recipients, links, enrollments} {
		if err := p.db.CreateInBatches(rows, 500).Error; err != nil {
			t.Fatalf("create rows: %v", err)
		}
	}
	listed, err := p.svc.ProgramRepository.GetByID(p.ctx, &programID, &repository.ProgramOption{WithSteps: true, WithRecipientGroups: true})
	if err != nil {
		t.Fatalf("load program: %v", err)
	}
	sawFree := p.lockFreeBetweenEnrollmentWrites()
	if err := p.svc.resolveListedProgram(p.ctx, listed); err != nil {
		t.Fatalf("membership pass: %v", err)
	}
	var active, missing int64
	p.db.Model(&database.ProgramEnrollment{}).Where("program_id = ? AND status = ? AND next_due_at IS NOT NULL", programID, model.ProgramEnrollmentActive).Count(&active)
	p.db.Model(&database.ProgramEnrollment{}).Where("program_id = ? AND missing_since IS NOT NULL", programID).Count(&missing)
	if active != int64(n) || missing != 0 {
		t.Fatalf("expected %d active again, got %d active and %d missing", n, active, missing)
	}
	if !sawFree() {
		t.Fatal("the lifecycle lock must be free between two chunks of returning people")
	}
}

// TestScimDeprovisionKeepsProgramSends checks a SCIM disable cancels the
// unsent sends of a normal campaign at once but keeps the sends of a program,
// which the membership pass cancels once the person is gone past the grace
func TestScimDeprovisionKeepsProgramSends(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	hidden := p.stepCampaign(programID, stepID, 0)
	alice := p.recipient("alice@example.com")
	e := p.enroll(programID, alice, 0)
	programSend := p.send(hidden, alice, false)
	now := time.Now().UTC()
	plainID := uuid.New()
	p.create(&database.Campaign{ID: &plainID, CreatedAt: &now, UpdatedAt: &now, Name: "plain"})
	plainSend := p.send(plainID, alice, false)

	scim := &Scim{
		Common:                      p.svc.Common,
		RecipientRepository:         &repository.Recipient{DB: p.db},
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: p.db},
	}
	if err := scim.deprovisionRecipient(p.ctx, &alice); err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	if p.campaignRecipient(plainSend).CancelledAt == nil {
		t.Fatal("the send of a normal campaign must be cancelled")
	}
	if p.campaignRecipient(programSend).CancelledAt != nil {
		t.Fatal("the send of a program must be kept within the grace")
	}
	// gone past the grace: the membership pass cancels the send
	p.setEnrollment(e.ID, map[string]any{
		"status": model.ProgramEnrollmentCompleted, "next_due_at": nil,
		"missing_since": now.Add(-2 * programMissingGrace),
	})
	if _, err := p.svc.cancelGoneSends(p.ctx, &programID, nil); err != nil {
		t.Fatalf("cancel gone sends: %v", err)
	}
	if p.campaignRecipient(programSend).CancelledAt == nil {
		t.Fatal("the send of a person gone past the grace must be cancelled")
	}
}

// failReactivation makes every write that turns a completed person active
// fail until the returned func is called
func failReactivation(t *testing.T, db *gorm.DB) func() {
	t.Helper()
	if err := testdb.CreateFailTrigger(db, "fail_reactivate", "BEFORE UPDATE OF status", "program_enrollments", "OLD.status = 'completed' AND NEW.status = 'active'", "reactivate refused"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	return func() {
		if err := testdb.DropFailTrigger(db, "fail_reactivate", "program_enrollments"); err != nil {
			t.Fatalf("drop trigger: %v", err)
		}
	}
}

// TestEditReplanBackstop checks an edit whose replan fails keeps a replan
// mark, the membership pass then makes the completed person with the new
// template left active and clears the mark. A completed person gone from the
// groups past the grace stays completed. An edit whose replan works leaves no
// mark.
func TestEditReplanBackstop(t *testing.T) {
	p := newProgramWriteTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, true)
	campaignA := p.stepCampaign(programID, stepA, 0)
	now := time.Now().UTC().Truncate(time.Second)
	interval := model.ProgramDefaultIntervalMinutes * time.Minute
	completed := func(email string, missing *time.Time) *database.ProgramEnrollment {
		rid := p.recipient(email)
		e := p.enroll(programID, rid, 0)
		p.sendAt(campaignA, rid, now.Add(-interval), true)
		fields := map[string]any{
			"status": model.ProgramEnrollmentCompleted, "completed_at": now, "next_due_at": nil,
			"position": 1, "last_step_id": stepA,
		}
		if missing != nil {
			fields["missing_since"] = *missing
		}
		p.setEnrollment(e.ID, fields)
		return e
	}
	bob := completed("bob@example.com", nil)
	goneSince := now.Add(-2 * programMissingGrace)
	gone := completed("gone@example.com", &goneSince)

	restore := failReactivation(t, p.db)
	p.updateSteps(programID, p.keepStep(stepA, 0), newStep(p.template(), 1))
	if row := p.enrollment(bob.ID); row.Status != model.ProgramEnrollmentCompleted {
		t.Fatalf("the failed replan must leave bob completed, got %s", row.Status)
	}
	if p.loadProgram(programID).ReplanPendingAt == nil {
		t.Fatal("a failed replan must keep the replan mark")
	}
	// a pass while the replan still fails keeps the mark
	p.svc.finishPendingReplans(p.ctx)
	if p.loadProgram(programID).ReplanPendingAt == nil {
		t.Fatal("a failed backstop must keep the replan mark")
	}
	restore()
	p.svc.finishPendingReplans(p.ctx)
	if row := p.enrollment(bob.ID); row.Status != model.ProgramEnrollmentActive || row.NextDueAt == nil {
		t.Fatalf("the backstop must make bob active, got %s", row.Status)
	}
	if row := p.enrollment(gone.ID); row.Status != model.ProgramEnrollmentCompleted {
		t.Fatalf("a person gone past the grace must stay completed, got %s", row.Status)
	}
	if p.loadProgram(programID).ReplanPendingAt != nil {
		t.Fatal("the backstop must clear the replan mark")
	}

	// an edit whose replan works clears its own mark
	program := p.loadProgram(programID)
	steps := []*model.ProgramStep{}
	for i, st := range program.Steps {
		steps = append(steps, p.keepStep(st.ID.MustGet(), i))
	}
	steps = append(steps, newStep(p.template(), len(steps)))
	p.updateSteps(programID, steps...)
	if p.loadProgram(programID).ReplanPendingAt != nil {
		t.Fatal("an edit whose replan works must leave no mark")
	}
}

// TestResolveMembershipLargeGroup checks a group with more members than sqlite
// takes as bound parameters in one query is resolved and enrolled, and the
// SCIM disabled, deleted and other company rules of static and dynamic groups
// hold
func TestResolveMembershipLargeGroup(t *testing.T) {
	p := newProgramLifecycleTest(t)
	now := time.Now().UTC()
	const members = 33000
	staticID, dynamicID := uuid.New(), uuid.New()
	p.create(&database.RecipientGroup{ID: &staticID, CreatedAt: &now, UpdatedAt: &now, Name: "static"})
	p.create(&database.RecipientGroup{
		ID: &dynamicID, CreatedAt: &now, UpdatedAt: &now, Name: "dynamic",
		IsDynamic: true, FilterField: "department", FilterValue: "sales",
	})
	recipients := make([]*database.Recipient, 0, members)
	links := make([]*database.RecipientGroupRecipient, 0, members)
	for i := 0; i < members; i++ {
		id := uuid.New()
		email := fmt.Sprintf("m%d@example.com", i)
		r := &database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email}
		// the first ten are also in the dynamic group, so they are counted once
		if i < 10 {
			r.Department = "sales"
		}
		// two static members are SCIM disabled
		if i == 20 || i == 21 {
			r.ScimSoftDeletedAt = &now
		}
		recipients = append(recipients, r)
		links = append(links, &database.RecipientGroupRecipient{RecipientID: &id, RecipientGroupID: &staticID})
	}
	if err := p.db.CreateInBatches(recipients, 500).Error; err != nil {
		t.Fatalf("recipients: %v", err)
	}
	if err := p.db.CreateInBatches(links, 500).Error; err != nil {
		t.Fatalf("group links: %v", err)
	}
	// dynamic only members: one counted, one deleted, one SCIM disabled and one
	// of another company are left out
	extra := func(email string, deleted, scim bool, company *uuid.UUID) uuid.UUID {
		id := uuid.New()
		r := &database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email, Department: "sales", CompanyID: company}
		if deleted {
			r.DeletedAt = &now
		}
		if scim {
			r.ScimSoftDeletedAt = &now
		}
		p.create(r)
		return id
	}
	kept := extra("kept@example.com", false, false, nil)
	extra("deleted@example.com", true, false, nil)
	extra("scim@example.com", false, true, nil)
	other := uuid.New()
	extra("other@example.com", false, false, &other)

	programID := p.program(model.ProgramLoopComplete)
	p.step(programID, 0, true)
	program := p.loadProgram(programID)
	program.RecipientGroupIDs = nullable.NewNullableWithValue([]*uuid.UUID{&staticID, &dynamicID})
	p.assignGroup(programID, staticID)
	p.assignGroup(programID, dynamicID)
	got, err := p.svc.resolveMembership(p.ctx, program)
	if err != nil {
		t.Fatalf("resolve membership: %v", err)
	}
	want := members - 2 + 1
	if len(got) != want {
		t.Fatalf("expected %d members, got %d", want, len(got))
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range got {
		if seen[*id] {
			t.Fatalf("member %s returned twice", id)
		}
		seen[*id] = true
	}
	if !seen[kept] || seen[*recipients[20].ID] {
		t.Fatal("the dynamic member must be in and the SCIM disabled member out")
	}

	// the whole group is enrolled through the batched writes
	if err := p.svc.resolveListedProgramWith(p.ctx, program, got); err != nil {
		t.Fatalf("apply membership: %v", err)
	}
	if n, err := p.svc.ProgramRepository.CountActiveEnrollments(p.ctx, &programID); err != nil || n != int64(want) {
		t.Fatalf("expected %d enrolled, got %d %v", want, n, err)
	}
	// a second pass changes nothing, and a member who left is marked missing
	got = got[1:]
	if err := p.svc.resolveListedProgramWith(p.ctx, program, got); err != nil {
		t.Fatalf("apply membership again: %v", err)
	}
	var missing int64
	p.db.Model(&database.ProgramEnrollment{}).Where("program_id = ? AND missing_since IS NOT NULL", programID).Count(&missing)
	if n, _ := p.svc.ProgramRepository.CountEnrollments(p.ctx, &programID); n != int64(want) || missing != 1 {
		t.Fatalf("expected %d enrollments with one missing, got %d and %d", want, n, missing)
	}
}

// TestEditAddGroup checks members of a group added to a running program are
// enrolled on the next membership pass after the new member delay, and a
// member already enrolled through another group keeps their enrollment
func TestEditAddGroup(t *testing.T) {
	p := newProgramWriteTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"new_member_delay_minutes": 3 * 24 * 60})
	p.step(programID, 0, true)
	first := p.group("first")
	second := p.group("second")
	alice := p.recipient("alice@example.com")
	bob := p.recipient("bob@example.com")
	p.addToGroup(first, alice)
	p.addToGroup(second, alice)
	p.addToGroup(second, bob)
	p.assignGroup(programID, first)
	ea := p.enroll(programID, alice, 0)
	aliceDue := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	p.setEnrollment(ea.ID, map[string]any{"next_due_at": aliceDue})

	p.updateGroups(programID, first, second)
	if err := p.svc.resolveEnrollments(p.ctx); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	eb := p.enrollmentOf(programID, bob)
	if eb.Status != model.ProgramEnrollmentActive || eb.NextDueAt == nil ||
		eb.NextDueAt.Before(time.Now().Add(3*24*time.Hour-time.Minute)) {
		t.Fatalf("a new member waits the new member delay, got %s %v", eb.Status, eb.NextDueAt)
	}
	row := p.enrollmentOf(programID, alice)
	if *row.ID != *ea.ID || row.NextDueAt == nil || !row.NextDueAt.Equal(aliceDue) {
		t.Fatalf("a member already enrolled is unchanged, got %v", row.NextDueAt)
	}
}

// TestEditRemoveGroup checks members only in a removed group are marked
// missing, exited after the grace period with their unsent sends cancelled
// and their history kept, members still in another group of the program are
// unaffected, and a member whose group is added again comes back
func TestEditRemoveGroup(t *testing.T) {
	p := newProgramWriteTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, true)
	stepB := p.step(programID, 1, true)
	campaignA := p.stepCampaign(programID, stepA, 0)
	campaignB := p.stepCampaign(programID, stepB, 0)
	first := p.group("first")
	second := p.group("second")
	alice := p.recipient("alice@example.com")
	bob := p.recipient("bob@example.com")
	p.addToGroup(first, alice)
	p.addToGroup(first, bob)
	p.addToGroup(second, bob)
	p.assignGroup(programID, first)
	p.assignGroup(programID, second)
	ea := p.enroll(programID, alice, 0)
	eb := p.enroll(programID, bob, 0)
	now := time.Now().UTC()
	future := now.Add(time.Hour)
	p.setEnrollment(ea.ID, map[string]any{"next_due_at": future})
	p.setEnrollment(eb.ID, map[string]any{"next_due_at": future})
	aliceSent := p.sendAt(campaignA, alice, now.Add(-24*time.Hour), true)
	aliceQueued := p.sendAt(campaignB, alice, future, false)
	bobQueued := p.sendAt(campaignB, bob, future, false)

	p.updateGroups(programID, second)
	if err := p.svc.resolveEnrollments(p.ctx); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	row := p.enrollment(ea.ID)
	if row.Status != model.ProgramEnrollmentActive || row.MissingSince == nil {
		t.Fatalf("alice must be marked missing first, got %s %v", row.Status, row.MissingSince)
	}
	if p.campaignRecipient(aliceQueued).CancelledAt != nil {
		t.Fatalf("within the grace period the send is kept")
	}
	// the grace period passed
	p.setEnrollment(ea.ID, map[string]any{"missing_since": now.Add(-2 * programMissingGrace)})
	if err := p.svc.resolveEnrollments(p.ctx); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if row := p.enrollment(ea.ID); row.Status != model.ProgramEnrollmentExited {
		t.Fatalf("alice must be exited after the grace period, got %s", row.Status)
	}
	if p.campaignRecipient(aliceQueued).CancelledAt == nil {
		t.Fatalf("the unsent send of a leaver must be cancelled")
	}
	if row := p.campaignRecipient(aliceSent); row.SentAt == nil || row.CancelledAt != nil {
		t.Fatalf("the history of a leaver is kept")
	}
	if row := p.enrollment(eb.ID); row.Status != model.ProgramEnrollmentActive || row.MissingSince != nil {
		t.Fatalf("bob is still in a program group and must be unaffected, got %s %v", row.Status, row.MissingSince)
	}
	if p.campaignRecipient(bobQueued).CancelledAt != nil {
		t.Fatalf("bob keeps his queued send")
	}

	// the group is added again: alice returns with the same enrollment
	p.updateGroups(programID, first, second)
	if err := p.svc.resolveEnrollments(p.ctx); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	row = *p.enrollmentOf(programID, alice)
	if *row.ID != *ea.ID || row.Status != model.ProgramEnrollmentActive || row.NextDueAt == nil {
		t.Fatalf("alice must return and continue, got %s %v", row.Status, row.NextDueAt)
	}
}

// TestWriteInChunksStopsWhenProgramStops checks the chunked writes of a start
// or an edit read the program again before each chunk, so a pause, close or
// delete between chunks stops the rest
func TestWriteInChunksStopsWhenProgramStops(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	n := 3 * repository.ProgramWriteChunk
	runs := func(pr *model.Program) bool { return programRunsAt(pr, time.Now()) }
	for name, stop := range map[string]func(){
		"pause":  func() { p.setProgram(programID, map[string]any{"paused_at": time.Now().UTC()}) },
		"close":  func() { p.setProgram(programID, map[string]any{"closing_at": time.Now().UTC()}) },
		"delete": func() { p.db.Where("id = ?", programID).Delete(&database.Program{}) },
	} {
		chunks := 0
		done, err := p.svc.writeInChunks(p.ctx, &programID, n, runs, func(start, end int) error {
			if end-start > repository.ProgramWriteChunk {
				t.Fatalf("a chunk is larger than ProgramWriteChunk: %d", end-start)
			}
			chunks++
			stop()
			return nil
		})
		if err != nil || done || chunks != 1 {
			t.Fatalf("%s: expected the rest skipped after the first chunk: done %v chunks %d err %v", name, done, chunks, err)
		}
		p.setProgram(programID, map[string]any{"paused_at": nil, "closing_at": nil})
		if name == "delete" {
			programID = p.program(model.ProgramLoopComplete)
		}
	}
	chunks := 0
	done, err := p.svc.writeInChunks(p.ctx, &programID, n+1, runs, func(start, end int) error {
		chunks++
		return nil
	})
	if err != nil || !done || chunks != 4 {
		t.Fatalf("expected every chunk written: done %v chunks %d err %v", done, chunks, err)
	}
}

// TestCancelPeopleSendsOnlyExited checks the chunked cancel of leavers skips a
// person who came back before their chunk was written
func TestCancelPeopleSendsOnlyExited(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	gone, back := p.recipient("gone@example.com"), p.recipient("back@example.com")
	eg := p.enroll(programID, gone, 0)
	// back is still active, as after a membership pass that found them again
	p.enroll(programID, back, 0)
	goneSend, backSend := p.send(campaignID, gone, false), p.send(campaignID, back, false)
	p.setEnrollment(eg.ID, map[string]any{"status": model.ProgramEnrollmentExited})
	if _, err := p.svc.cancelPeopleSends(p.ctx, &programID, []*uuid.UUID{&gone, &back}, true, nil); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if row := p.campaignRecipient(goneSend); row.CancelledAt == nil {
		t.Fatal("the send of the person who left must be cancelled")
	}
	if row := p.campaignRecipient(backSend); row.CancelledAt != nil {
		t.Fatal("the send of the person who came back must be kept")
	}
}

// TestResolveListedProgramExitsAfterGrace checks the tick membership pass
// stores joiners, exits a leaver after the grace period and cancels their send
// after the lock is let go
func TestResolveListedProgramExitsAfterGrace(t *testing.T) {
	p := newProgramServiceTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	leaver, joiner := p.recipient("leaver@example.com"), p.recipient("joiner@example.com")
	e := p.enroll(programID, leaver, 0)
	p.setEnrollment(e.ID, map[string]any{"missing_since": time.Now().Add(-2 * programMissingGrace).UTC()})
	unsent := p.send(campaignID, leaver, false)
	program := p.loadProgram(programID)
	if err := p.svc.resolveListedProgramWith(p.ctx, program, []*uuid.UUID{&joiner}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if row := p.enrollment(e.ID); row.Status != model.ProgramEnrollmentExited {
		t.Fatalf("expected the leaver exited, got %s", row.Status)
	}
	if row := p.campaignRecipient(unsent); row.CancelledAt == nil {
		t.Fatal("the unsent send of the leaver must be cancelled")
	}
	if got := p.enrollmentOf(programID, joiner); got == nil || got.Status != model.ProgramEnrollmentActive {
		t.Fatal("the joiner must be enrolled")
	}
	// a second pass with the same members changes nothing
	if err := p.svc.resolveListedProgramWith(p.ctx, program, []*uuid.UUID{&joiner}); err != nil {
		t.Fatalf("resolve again: %v", err)
	}
	var n int64
	p.db.Model(&database.ProgramEnrollment{}).Where("program_id = ?", programID).Count(&n)
	if n != 2 {
		t.Fatalf("expected two enrollments, got %d", n)
	}
}

// TestAnonymousJoinerGetsPseudonym checks a person who joins an anonymous
// program gets a pseudonym at enrollment, and a person of a normal program
// does not
func TestAnonymousJoinerGetsPseudonym(t *testing.T) {
	p := newProgramServiceTest(t)
	anon := p.program(model.ProgramLoopComplete)
	p.setProgram(anon, map[string]any{"is_anonymous": true})
	normal := p.program(model.ProgramLoopComplete)
	alice := p.recipient("alice@example.com")
	now := time.Now()
	for _, id := range []uuid.UUID{anon, normal} {
		joiners := p.svc.planJoiners(p.loadProgram(id), []*uuid.UUID{&alice}, nil, now)
		if len(joiners) != 1 {
			t.Fatalf("expected one joiner, got %d", len(joiners))
		}
		if (joiners[0].AnonymizedID != nil) != (id == anon) {
			t.Fatalf("pseudonym %v for anonymous %v", joiners[0].AnonymizedID, id == anon)
		}
	}
}

// TestEditReplanMarkKeptAfterOlderClear checks a second edit whose replan
// fails while an earlier edit still replans keeps a mark of its own, so the
// earlier edit clearing its mark when it ends leaves the program marked and
// the membership pass then plans the people again.
func TestEditReplanMarkKeptAfterOlderClear(t *testing.T) {
	p := newProgramWriteTest(t)
	programID := p.program(model.ProgramLoopComplete)
	stepA := p.step(programID, 0, true)
	campaignA := p.stepCampaign(programID, stepA, 0)
	now := time.Now().UTC().Truncate(time.Second)
	interval := model.ProgramDefaultIntervalMinutes * time.Minute
	rid := p.recipient("bob@example.com")
	bob := p.enroll(programID, rid, 0)
	p.sendAt(campaignA, rid, now.Add(-interval), true)
	p.setEnrollment(bob.ID, map[string]any{
		"status": model.ProgramEnrollmentCompleted, "completed_at": now, "next_due_at": nil,
		"position": 1, "last_step_id": stepA,
	})

	// an earlier edit is still replanning and holds its mark
	older := time.Now().UTC().Add(-time.Minute)
	if err := p.db.Model(&database.Program{}).Where("id = ?", programID).
		Update("replan_pending_at", older).Error; err != nil {
		t.Fatalf("set mark: %v", err)
	}
	restore := failReactivation(t, p.db)
	p.updateSteps(programID, p.keepStep(stepA, 0), newStep(p.template(), 1))
	restore()
	mark := p.loadProgram(programID).ReplanPendingAt
	if mark == nil || mark.Equal(older) {
		t.Fatalf("the second edit must write a mark of its own, got %v", mark)
	}
	// the earlier edit ends and clears the mark it set
	if err := p.svc.ProgramRepository.ClearReplanPending(p.ctx, &programID, older); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if p.loadProgram(programID).ReplanPendingAt == nil {
		t.Fatal("clearing the older mark must keep the mark of the second edit")
	}
	p.svc.finishPendingReplans(p.ctx)
	if row := p.enrollment(bob.ID); row.Status != model.ProgramEnrollmentActive || row.NextDueAt == nil {
		t.Fatalf("the membership pass must make bob active for the new template, got %s", row.Status)
	}
	if p.loadProgram(programID).ReplanPendingAt != nil {
		t.Fatal("the membership pass must clear the mark")
	}
}

// TestProgramStartEnrollsNow checks a start enrolls every group member right
// away with a planned send, without waiting for a tick, and that a later tick
// does not enroll anyone twice
func TestProgramStartEnrollsNow(t *testing.T) {
	p := newProgramLifecycleTest(t)
	session := authorizedSession(t)
	now := time.Now().UTC()
	groupID := uuid.New()
	p.create(&database.RecipientGroup{ID: &groupID, CreatedAt: &now, UpdatedAt: &now, Name: "group"})
	for _, email := range []string{"alice@example.com", "bob@example.com"} {
		rid := p.recipient(email)
		p.create(&database.RecipientGroupRecipient{RecipientID: &rid, RecipientGroupID: &groupID})
	}
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{
		"start_at": nil, "started_at": nil, "new_member_delay_minutes": 7 * 24 * 60,
	})
	p.create(&database.ProgramRecipientGroup{ProgramID: &programID, RecipientGroupID: &groupID})
	p.step(programID, 0, true)

	// the scheduler ran a moment ago, so only the start itself can enroll
	p.svc.lastMembershipAt = time.Now()
	if err := p.svc.startWait(p.ctx, session, &programID); err != nil {
		t.Fatalf("start: %v", err)
	}
	enrollments, err := p.svc.ProgramRepository.GetEnrollmentPlansByProgramID(p.ctx, &programID)
	if err != nil {
		t.Fatalf("enrollments: %v", err)
	}
	if len(enrollments) != 2 {
		t.Fatalf("expected both members enrolled on start, got %d", len(enrollments))
	}
	for _, e := range enrollments {
		if e.Status != model.ProgramEnrollmentActive || e.NextDueAt == nil {
			t.Fatalf("expected an active enrollment with a planned send: %s %v", e.Status, e.NextDueAt)
		}
		// the starting audience does not wait the new member delay
		if e.NextDueAt.After(now.Add(24 * time.Hour)) {
			t.Fatalf("the starting audience must not wait the new member delay: %v", e.NextDueAt)
		}
	}
	if p.loadProgram(programID).StartedAt == nil {
		t.Fatalf("expected the program marked started")
	}

	// a membership pass right after finds nobody new
	err = p.svc.resolveEnrollments(p.ctx)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if n, err := p.svc.ProgramRepository.CountEnrollments(p.ctx, &programID); err != nil || n != 2 {
		t.Fatalf("expected no double enrollment, got %d %v", n, err)
	}
}

// TestProgramStartPausedWaitsForResume checks a paused draft is not enrolled
// on start, and is enrolled when resumed
func TestProgramStartPausedWaitsForResume(t *testing.T) {
	p := newProgramLifecycleTest(t)
	session := authorizedSession(t)
	now := time.Now().UTC()
	groupID := uuid.New()
	p.create(&database.RecipientGroup{ID: &groupID, CreatedAt: &now, UpdatedAt: &now, Name: "group"})
	rid := p.recipient("carol@example.com")
	p.create(&database.RecipientGroupRecipient{RecipientID: &rid, RecipientGroupID: &groupID})
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"start_at": nil, "started_at": nil, "paused_at": now})
	p.create(&database.ProgramRecipientGroup{ProgramID: &programID, RecipientGroupID: &groupID})
	p.step(programID, 0, true)
	p.svc.lastMembershipAt = time.Now()

	if err := p.svc.startWait(p.ctx, session, &programID); err != nil {
		t.Fatalf("start: %v", err)
	}
	if n, _ := p.svc.ProgramRepository.CountEnrollments(p.ctx, &programID); n != 0 {
		t.Fatalf("a paused program must not enroll, got %d", n)
	}
	if err := p.svc.resumeWait(p.ctx, session, &programID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if n, _ := p.svc.ProgramRepository.CountEnrollments(p.ctx, &programID); n != 1 {
		t.Fatalf("expected the member enrolled on resume, got %d", n)
	}
}

// TestProgramStartFailureClearedByTick checks a failed enrollment after
// Start is no longer shown once the tick enrolled the members
func TestProgramStartFailureClearedByTick(t *testing.T) {
	p := newProgramLifecycleTest(t)
	programID := p.program(model.ProgramLoopComplete)
	p.step(programID, 0, true)
	p.svc.recordActionFailure(programID, programActionStart, errs.NewValidationError(errors.New("enroll refused")))
	if err := p.svc.resolveEnrollments(p.ctx); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	program := p.loadProgram(programID)
	p.svc.applyRunState(program)
	if program.ActionFailure != nil {
		t.Fatalf("the tick must clear the start failure, got %+v", program.ActionFailure)
	}
}
