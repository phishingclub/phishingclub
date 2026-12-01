package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
)

// newRecipientGroupTest is a program test database with the group tables and
// a group service on it
func newRecipientGroupTest(t *testing.T) (*programTest, *RecipientGroup) {
	t.Helper()
	p := newProgramServiceTest(t)
	if err := p.db.AutoMigrate(&database.RecipientGroup{}, &database.RecipientGroupRecipient{}, &database.CampaignRecipientGroup{}, &database.CompanyReportConfig{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := &RecipientGroup{
		Common:                      Common{Logger: p.svc.Logger},
		CampaignRepository:          &repository.Campaign{DB: p.db},
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: p.db},
		RecipientGroupRepository:    &repository.RecipientGroup{DB: p.db},
		ProgramRepository:           &repository.Program{DB: p.db},
	}
	return p, svc
}

// TestRecipientGroupDeleteBeyondBindLimit checks a group with more members
// than SQLite binds in one statement is deleted, and that only the unsent and
// not cancelled sends of its members in active campaigns are cancelled. Sent,
// cancelled, closed campaign and non member rows stay as they are. A dynamic
// group cancels the sends of the people its filter matches.
func TestRecipientGroupDeleteBeyondBindLimit(t *testing.T) {
	p, svc := newRecipientGroupTest(t)
	if err := (database.CampaignRecipient{}).Migrate(p.db); err != nil {
		t.Fatalf("indexes: %v", err)
	}
	session := authorizedSession(t)
	// whole microseconds, the precision postgres stores
	now := time.Now().UTC().Truncate(time.Microsecond)
	past := now.Add(-time.Hour)
	active, closed := uuid.New(), uuid.New()
	p.create(&database.Campaign{ID: &active, CreatedAt: &now, UpdatedAt: &now, Name: "active", SendStartAt: &past})
	p.create(&database.Campaign{ID: &closed, CreatedAt: &now, UpdatedAt: &now, Name: "closed", SendStartAt: &past, ClosedAt: &now})

	groupID := uuid.New()
	p.create(&database.RecipientGroup{ID: &groupID, CreatedAt: &now, UpdatedAt: &now, Name: "big"})
	// the group is used by both campaigns, the closed one is never cancelled
	p.create(&database.CampaignRecipientGroup{CampaignID: &active, RecipientGroupID: &groupID})
	p.create(&database.CampaignRecipientGroup{CampaignID: &closed, RecipientGroupID: &groupID})
	const members = 33000
	recipients := make([]*database.Recipient, 0, members+1)
	links := make([]*database.RecipientGroupRecipient, 0, members)
	sends := make([]*database.CampaignRecipient, 0, members+4)
	send := func(campaignID, recipientID uuid.UUID) *database.CampaignRecipient {
		id := uuid.New()
		row := &database.CampaignRecipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, CampaignID: &campaignID, RecipientID: &recipientID, SendAt: &now}
		sends = append(sends, row)
		return row
	}
	ids := make([]uuid.UUID, members)
	for i := range ids {
		ids[i] = uuid.New()
		email := ids[i].String() + "@example.com"
		recipients = append(recipients, &database.Recipient{ID: &ids[i], CreatedAt: &now, UpdatedAt: &now, Email: &email})
		links = append(links, &database.RecipientGroupRecipient{RecipientID: &ids[i], RecipientGroupID: &groupID})
		send(active, ids[i])
	}
	// one member was sent, one already cancelled, one is in a closed campaign
	sent := send(closed, ids[0])
	sends[1].SentAt = &now
	sends[2].CancelledAt = &past
	outsider := uuid.New()
	outsiderEmail := "outsider@example.com"
	recipients = append(recipients, &database.Recipient{ID: &outsider, CreatedAt: &now, UpdatedAt: &now, Email: &outsiderEmail})
	outsiderSend := send(active, outsider)
	for _, batch := range []any{recipients, links, sends} {
		if err := p.db.CreateInBatches(batch, 500).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := svc.deleteWait(p.ctx, session, &groupID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var cancelled int64
	p.db.Model(&database.CampaignRecipient{}).Where("campaign_id = ? AND cancelled_at IS NOT NULL", active).Count(&cancelled)
	// every member row of the active campaign but the sent one, the one already
	// cancelled counts too
	if cancelled != members-1 {
		t.Fatalf("cancelled %d, want %d", cancelled, members-1)
	}
	if row := p.campaignRecipient(*sends[1].ID); row.CancelledAt != nil {
		t.Fatal("a sent row must be kept")
	}
	if row := p.campaignRecipient(*sends[2].ID); row.CancelledAt == nil || !row.CancelledAt.Equal(past) {
		t.Fatalf("an already cancelled row must keep its time, got %v", row.CancelledAt)
	}
	if row := p.campaignRecipient(*sent.ID); row.CancelledAt != nil {
		t.Fatal("a row of a closed campaign must be kept")
	}
	if row := p.campaignRecipient(*outsiderSend.ID); row.CancelledAt != nil {
		t.Fatal("a row of a person outside the group must be kept")
	}
	var left int64
	p.db.Model(&database.RecipientGroupRecipient{}).Where("recipient_group_id = ?", groupID).Count(&left)
	if left != 0 {
		t.Fatalf("%d member links left", left)
	}

	// a dynamic group cancels the people its filter matches, not deleted ones
	dynamicID := uuid.New()
	p.create(&database.RecipientGroup{ID: &dynamicID, CreatedAt: &now, UpdatedAt: &now, Name: "sales", IsDynamic: true, FilterField: "department", FilterValue: "sales"})
	p.create(&database.CampaignRecipientGroup{CampaignID: &active, RecipientGroupID: &dynamicID})
	inSales, deleted := uuid.New(), uuid.New()
	for _, r := range []struct {
		id      uuid.UUID
		deleted *time.Time
	}{{inSales, nil}, {deleted, &now}} {
		email := r.id.String() + "@example.com"
		p.create(&database.Recipient{ID: &r.id, CreatedAt: &now, UpdatedAt: &now, Email: &email, Department: "sales", DeletedAt: r.deleted})
	}
	sends = sends[:0]
	salesSend, deletedSend := send(active, inSales), send(active, deleted)
	if err := p.db.Create(sends).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.deleteWait(p.ctx, session, &dynamicID); err != nil {
		t.Fatalf("delete dynamic: %v", err)
	}
	if row := p.campaignRecipient(*salesSend.ID); row.CancelledAt == nil {
		t.Fatal("a member of the dynamic group must be cancelled")
	}
	if row := p.campaignRecipient(*deletedSend.ID); row.CancelledAt != nil {
		t.Fatal("a deleted recipient is no member of the dynamic group")
	}
}

// TestRecipientGroupDeleteCancelsOnlyItsCampaigns checks a group delete
// cancels the sends of its members only in the campaigns that use it, also a
// scheduled one, keeps the send of a member still covered by another group
// of the campaign, and never touches a campaign that does not use the group
// or a hidden program campaign
func TestRecipientGroupDeleteCancelsOnlyItsCampaigns(t *testing.T) {
	p, svc := newRecipientGroupTest(t)
	session := authorizedSession(t)
	now := time.Now().UTC()
	past, future := now.Add(-time.Hour), now.Add(48*time.Hour)
	g, h := uuid.New(), uuid.New()
	p.create(&database.RecipientGroup{ID: &g, CreatedAt: &now, UpdatedAt: &now, Name: "G"})
	p.create(&database.RecipientGroup{ID: &h, CreatedAt: &now, UpdatedAt: &now, Name: "H"})
	// both is in G and H, onlyG is in G only
	both := p.recipient("both@example.com")
	onlyG := p.recipient("onlyg@example.com")
	for _, link := range []struct{ r, g uuid.UUID }{{both, g}, {both, h}, {onlyG, g}} {
		p.create(&database.RecipientGroupRecipient{RecipientID: &link.r, RecipientGroupID: &link.g})
	}
	campaign := func(name string, start time.Time, groups ...uuid.UUID) uuid.UUID {
		id := uuid.New()
		p.create(&database.Campaign{ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: name, SendStartAt: &start})
		for _, gid := range groups {
			p.create(&database.CampaignRecipientGroup{CampaignID: &id, RecipientGroupID: &gid})
		}
		return id
	}
	gh := campaign("G and H", past, g, h)
	onlyH := campaign("H only", past, h)
	scheduled := campaign("G scheduled", future, g)
	// a hidden program campaign with both people. It is linked to G here so
	// the test shows it is skipped even then.
	programID := p.program("complete")
	hidden := p.stepCampaign(programID, p.step(programID, 0, true), 0)
	p.create(&database.CampaignRecipientGroup{CampaignID: &hidden, RecipientGroupID: &g})
	send := func(campaignID, recipientID uuid.UUID) uuid.UUID {
		return p.send(campaignID, recipientID, false)
	}
	ghBoth, ghOnlyG := send(gh, both), send(gh, onlyG)
	hBoth := send(onlyH, both)
	schedBoth, schedOnlyG := send(scheduled, both), send(scheduled, onlyG)
	hiddenBoth, hiddenOnlyG := send(hidden, both), send(hidden, onlyG)

	if err := svc.deleteWait(p.ctx, session, &g); err != nil {
		t.Fatalf("delete: %v", err)
	}
	cancelled := func(id uuid.UUID) bool { return p.campaignRecipient(id).CancelledAt != nil }
	if cancelled(ghBoth) {
		t.Fatal("a member still in another group of the campaign must keep the send")
	}
	if !cancelled(ghOnlyG) {
		t.Fatal("a member covered only by the deleted group must be cancelled")
	}
	if cancelled(hBoth) {
		t.Fatal("a campaign that does not use the group must be left as it is")
	}
	if !cancelled(schedBoth) || !cancelled(schedOnlyG) {
		t.Fatal("a scheduled campaign of the group must be cancelled")
	}
	if cancelled(hiddenBoth) || cancelled(hiddenOnlyG) {
		t.Fatal("a hidden program campaign must never be cancelled by a group delete")
	}
}

// TestRecipientGroupRemoveKeepsOtherGroupSends checks removing a person from a
// group cancels their unsent sends only in the open campaigns that use the
// group, keeps the send of a campaign where another group still covers them,
// and keeps a queued program send of a program on another group of theirs
func TestRecipientGroupRemoveKeepsOtherGroupSends(t *testing.T) {
	p, svc := newRecipientGroupTest(t)
	session := authorizedSession(t)
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	a, b := uuid.New(), uuid.New()
	p.create(&database.RecipientGroup{ID: &a, CreatedAt: &now, UpdatedAt: &now, Name: "A"})
	p.create(&database.RecipientGroup{ID: &b, CreatedAt: &now, UpdatedAt: &now, Name: "B"})
	person := p.recipient("person@example.com")
	other := p.recipient("other@example.com")
	for _, link := range []struct{ r, g uuid.UUID }{{person, a}, {person, b}, {other, b}} {
		p.create(&database.RecipientGroupRecipient{RecipientID: &link.r, RecipientGroupID: &link.g})
	}
	campaign := func(name string, groups ...uuid.UUID) uuid.UUID {
		id := uuid.New()
		p.create(&database.Campaign{ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: name, SendStartAt: &past})
		for _, gid := range groups {
			p.create(&database.CampaignRecipientGroup{CampaignID: &id, RecipientGroupID: &gid})
		}
		return id
	}
	onlyB := campaign("B only", b)
	ab := campaign("A and B", a, b)
	onlyA := campaign("A only", a)
	// a program on A with a queued send
	programID := p.program("complete")
	p.create(&database.ProgramRecipientGroup{ProgramID: &programID, RecipientGroupID: &a})
	hidden := p.stepCampaign(programID, p.step(programID, 0, true), 0)
	p.enroll(programID, person, 0)
	programSend := p.send(hidden, person, false)
	bSend, abSend, aSend := p.send(onlyB, person, false), p.send(ab, person, false), p.send(onlyA, person, false)
	otherSend := p.send(onlyB, other, false)

	if err := svc.RemoveRecipients(p.ctx, session, &b, []*uuid.UUID{&person}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	cancelled := func(id uuid.UUID) bool { return p.campaignRecipient(id).CancelledAt != nil }
	if cancelled(programSend) {
		t.Fatal("the queued program send of a program on another group must be kept")
	}
	if !cancelled(bSend) {
		t.Fatal("the send of a campaign on the group only must be cancelled")
	}
	if cancelled(abSend) {
		t.Fatal("a campaign where another group still covers the person must keep the send")
	}
	if cancelled(aSend) {
		t.Fatal("a campaign that does not use the group must be left as it is")
	}
	if cancelled(otherSend) {
		t.Fatal("the send of a person who was not removed must be kept")
	}
}

// TestRecipientGroupDeleteInBackground checks a group delete marks the group,
// refuses changes and new use while it is marked, cancels the pending sends
// of its members and removes the group in the background
func TestRecipientGroupDeleteInBackground(t *testing.T) {
	f := newDeleteFixture(t)
	session := authorizedSession(t)
	alice := f.recipient("alice@example.com")
	groupID := f.group(nil, alice)
	now := time.Now().UTC()
	campaignID := uuid.New()
	f.create(&database.Campaign{ID: &campaignID, CreatedAt: &now, UpdatedAt: &now, Name: "campaign " + campaignID.String()})
	f.create(&database.CampaignRecipientGroup{CampaignID: &campaignID, RecipientGroupID: &groupID})
	pending := f.sendAt(campaignID, alice, time.Now().Add(time.Hour), false)

	// the mark alone refuses changes and new use
	if err := f.groups.RecipientGroupRepository.MarkDeleting(f.ctx, &groupID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	name := vo.NewString127Must("renamed")
	if err := f.groups.UpdateByID(f.ctx, session, &groupID, &model.RecipientGroup{Name: nullable.NewNullableWithValue(*name)}); !isErr(err, errGroupDeleting) {
		t.Fatalf("expected a refused update, got %v", err)
	}
	if err := f.groups.AddRecipients(f.ctx, session, &groupID, []*uuid.UUID{&alice}); !isErr(err, errGroupDeleting) {
		t.Fatalf("expected a refused add, got %v", err)
	}
	if err := f.groups.RemoveRecipients(f.ctx, session, &groupID, []*uuid.UUID{&alice}); !isErr(err, errGroupDeleting) {
		t.Fatalf("expected a refused remove, got %v", err)
	}
	if err := f.svc.validateScope(f.ctx, session, nil, nil, []*uuid.UUID{&groupID}); !isErr(err, errGroupDeleting) {
		t.Fatalf("expected a program to refuse the group, got %v", err)
	}
	if deleting, err := f.groups.RecipientGroupRepository.AnyBeingDeleted(f.ctx, []*uuid.UUID{&groupID}); err != nil || !deleting {
		t.Fatalf("expected the group seen as being deleted: %v %v", deleting, err)
	}

	if err := f.groups.DeleteByID(f.ctx, session, &groupID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.RecipientGroup{}, groupID) {
		t.Fatal("the background delete must remove the group")
	}
	if f.campaignRecipient(pending).CancelledAt == nil {
		t.Fatal("the pending send of the member must be cancelled")
	}
	if !f.exists(&database.Recipient{}, alice) {
		t.Fatal("the members are kept")
	}
}

// TestRecipientGroupDeleteResumesAfterRestart checks a group marked as being
// deleted, as one a restart stopped, is finished by the task runner pass
func TestRecipientGroupDeleteResumesAfterRestart(t *testing.T) {
	f := newDeleteFixture(t)
	groupID := f.group(nil, f.recipient("bob@example.com"))
	if err := f.groups.RecipientGroupRepository.MarkDeleting(f.ctx, &groupID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	if err := f.groups.FinishDeletesInBackground(f.ctx, authorizedSession(t)); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.RecipientGroup{}, groupID) {
		t.Fatal("the pass must finish the delete")
	}
	if err := f.groups.FinishDeletesInBackground(f.ctx, unauthorizedSession(t)); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("expected a refused pass, got %v", err)
	}
}

// TestRecipientGroupDeleteRefusedForProgram checks a group a program uses is
// refused at once, and a group a program started to use after the mark keeps
// its rows and its mark, shows why it waits and is deleted once the program
// no longer uses it
func TestRecipientGroupDeleteRefusedForProgram(t *testing.T) {
	f := newDeleteFixture(t)
	session := authorizedSession(t)
	groupID := f.group(nil, f.recipient("carol@example.com"))
	programID := f.program(model.ProgramLoopComplete)
	f.create(&database.ProgramRecipientGroup{ProgramID: &programID, RecipientGroupID: &groupID})
	if err := f.groups.DeleteByID(f.ctx, session, &groupID); !isValidationError(err) {
		t.Fatalf("expected a refused delete, got %v", err)
	}
	if row := f.groupRow(groupID); row.DeletingAt != nil {
		t.Fatal("a refused delete must not mark the group")
	}
	// a program that took the group after the mark stops the delete
	if err := f.groups.RecipientGroupRepository.MarkDeleting(f.ctx, &groupID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	if err := f.groups.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if !f.exists(&database.RecipientGroup{}, groupID) {
		t.Fatal("a group a program uses must be kept")
	}
	if row := f.groupRow(groupID); row.DeletingAt == nil {
		t.Fatal("the pass must never remove the mark")
	}
	g, err := f.groups.GetByID(f.ctx, session, &groupID, &repository.RecipientGroupOption{})
	if err != nil || !strings.Contains(g.DeleteFailure, "program") {
		t.Fatalf("the group must show why the delete waits, got %+v %v", g, err)
	}
	if err := f.db.Delete(&database.ProgramRecipientGroup{}, "program_id = ?", programID).Error; err != nil {
		t.Fatalf("remove use: %v", err)
	}
	f.groups.deletes.mu.Lock()
	f.groups.deletes.retryAt = nil
	f.groups.deletes.mu.Unlock()
	if err := f.groups.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.RecipientGroup{}, groupID) {
		t.Fatal("the delete must go on once the use is removed")
	}
}

// TestRecipientGroupDeleteWithForeignKeys checks with foreign keys on that a
// group a report delivery setting sends to is refused up front, and that one
// such setting added after the mark makes the delete wait with its mark kept
// and the reason shown
func TestRecipientGroupDeleteWithForeignKeys(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Reports")
	groupID := f.group(&companyID, f.recipient("dave@example.com"))
	now := time.Now().UTC()
	configID := uuid.New()
	f.create(&database.CompanyReportConfig{ID: &configID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, RecipientGroupID: &groupID})
	if err := f.groups.DeleteByID(f.ctx, session, &groupID); !isValidationError(err) {
		t.Fatalf("expected a refused delete, got %v", err)
	}
	if row := f.groupRow(groupID); row.DeletingAt != nil {
		t.Fatal("a refused delete must not mark the group")
	}
	if err := f.db.Delete(&database.CompanyReportConfig{}, "id = ?", configID).Error; err != nil {
		t.Fatalf("delete config: %v", err)
	}
	if err := f.groups.RecipientGroupRepository.MarkDeleting(f.ctx, &groupID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	f.create(&database.CompanyReportConfig{ID: &configID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, RecipientGroupID: &groupID})
	if err := f.groups.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if !f.exists(&database.RecipientGroup{}, groupID) || f.groupRow(groupID).DeletingAt == nil {
		t.Fatal("the group must stay and keep its mark")
	}
	g, err := f.groups.GetByID(f.ctx, session, &groupID, &repository.RecipientGroupOption{})
	if err != nil || g.DeleteFailure == "" {
		t.Fatalf("the group must show why the delete waits, got %+v %v", g, err)
	}
	// without the setting the group is deleted with foreign keys on
	if err := f.db.Delete(&database.CompanyReportConfig{}, "id = ?", configID).Error; err != nil {
		t.Fatalf("delete config: %v", err)
	}
	f.groups.deletes.mu.Lock()
	f.groups.deletes.retryAt = nil
	f.groups.deletes.mu.Unlock()
	if err := f.groups.deleteWait(f.ctx, session, &groupID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if f.exists(&database.RecipientGroup{}, groupID) {
		t.Fatal("the group must be removed")
	}
}

// TestRecipientGroupDeleteNeverLeftEmptied checks with foreign keys on that a
// group delete that removed something keeps its mark when a later write
// fails, and finishes on the next try
func TestRecipientGroupDeleteNeverLeftEmptied(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	alice := f.recipient("erin@example.com")
	groupID := f.group(nil, alice)
	now := time.Now().UTC()
	campaignID := uuid.New()
	f.create(&database.Campaign{ID: &campaignID, CreatedAt: &now, UpdatedAt: &now, Name: "campaign " + campaignID.String()})
	f.create(&database.CampaignRecipientGroup{CampaignID: &campaignID, RecipientGroupID: &groupID})
	pending := f.sendAt(campaignID, alice, time.Now().Add(time.Hour), false)
	if err := testdb.CreateFailTrigger(f.db, "fail_group", "BEFORE DELETE", "recipient_groups", "", "group delete refused"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := f.groups.DeleteByID(f.ctx, session, &groupID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	f.waitDeletes()
	if f.campaignRecipient(pending).CancelledAt == nil {
		t.Fatal("the pending send was cancelled before the failure")
	}
	if row := f.groupRow(groupID); row.DeletingAt == nil {
		t.Fatal("a delete that removed something must keep its mark")
	}
	if err := testdb.DropFailTrigger(f.db, "fail_group", "recipient_groups"); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	f.groups.deletes.mu.Lock()
	f.groups.deletes.retryAt = nil
	f.groups.deletes.mu.Unlock()
	if err := f.groups.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.RecipientGroup{}, groupID) {
		t.Fatal("the delete must finish")
	}
}

// TestGroupOfDeletingCompanyRefusesMembers checks the members of a group of
// a company that is being deleted can not be changed
func TestGroupOfDeletingCompanyRefusesMembers(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Members")
	alice := f.companyRecipient(companyID, "hank@members.example")
	groupID := f.group(&companyID)
	if err := f.companies.CompanyRepository.MarkDeleting(f.ctx, &companyID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	if err := f.groups.AddRecipients(f.ctx, session, &groupID, []*uuid.UUID{&alice}); !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected a refused add, got %v", err)
	}
	if err := f.groups.RemoveRecipients(f.ctx, session, &groupID, []*uuid.UUID{&alice}); !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected a refused remove, got %v", err)
	}
}

// TestDynamicGroupByLanguage checks a dynamic group can filter on the
// language field: the value is stored as the code and an unknown value is
// refused
func TestDynamicGroupByLanguage(t *testing.T) {
	g := &model.RecipientGroup{
		Name:        nullable.NewNullableWithValue(*vo.NewString127Must("danes")),
		IsDynamic:   nullable.NewNullableWithValue(true),
		FilterField: nullable.NewNullableWithValue("language"),
		FilterValue: nullable.NewNullableWithValue(" Danish "),
	}
	if err := g.ValidateDynamic(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if v := g.FilterValue.MustGet(); v != "da" {
		t.Fatalf("filter value %q, want da", v)
	}
	g.FilterValue = nullable.NewNullableWithValue("Elvish")
	if err := g.ValidateDynamic(); !isValidationError(err) {
		t.Fatalf("unknown language: want a validation error, got %v", err)
	}

	f := newPoolFixture(t)
	groupID := uuid.New()
	if err := f.db.Create(&database.RecipientGroup{
		ID: &groupID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "danes",
		IsDynamic: true, FilterField: "language", FilterValue: "da",
	}).Error; err != nil {
		t.Fatalf("insert group: %v", err)
	}
	other := f.group(nil)
	dane := f.languageRecipient(other, strPtr("da"))
	f.languageRecipient(other, strPtr("de"))
	f.languageRecipient(other, nil)
	repo := &repository.RecipientGroup{DB: f.db}
	result, err := repo.GetRecipientsByGroupID(f.ctx, &groupID, &repository.RecipientOption{})
	if err != nil {
		t.Fatalf("members: %v", err)
	}
	if len(result.Rows) != 1 || result.Rows[0].ID.MustGet() != dane {
		t.Fatalf("members %d, want only the Danish recipient", len(result.Rows))
	}
	// a recipient in no static group is not orphaned while the dynamic group
	// matches their language
	f.db.Where("recipient_id = ?", dane).Delete(&database.RecipientGroupRecipient{})
	loner := f.languageRecipient(other, strPtr("de"))
	f.db.Where("recipient_id = ?", loner).Delete(&database.RecipientGroupRecipient{})
	orphans, err := (&repository.Recipient{DB: f.db}).GetOrphaned(f.ctx, nil, &repository.RecipientOption{})
	if err != nil {
		t.Fatalf("orphans: %v", err)
	}
	if len(orphans.Rows) != 1 || orphans.Rows[0].ID.MustGet() != loner {
		t.Fatalf("orphans %d, want only the German recipient outside every group", len(orphans.Rows))
	}
}
