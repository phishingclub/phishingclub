package repository

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
)

// TestCancelSendsWaitsForClaim checks a program cancel that waits for rows
// the sender is claiming leaves those rows to the sender and cancels the rest
func TestCancelSendsWaitsForClaim(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	camp, ids := addDueSends(t, db, nil, 40)
	taken := ids[:20]
	cancelled := 0
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		for _, id := range taken {
			ok, err := (&CampaignRecipient{DB: tx}).ClaimForSending(ctx, id, time.Now())
			if err != nil {
				return err
			}
			if !ok {
				t.Error("a due row was not claimed")
			}
		}
		return nil
	}, func() error {
		var err error
		cancelled, err = (&Program{DB: db}).CancelSends(ctx, ids)
		return err
	})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var both int64
	db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND last_attempt_at IS NOT NULL AND cancelled_at IS NOT NULL", camp).Count(&both)
	if cancelled != len(ids)-len(taken) || both != 0 || claimedCount(t, db, camp) != int64(len(taken)) {
		t.Fatalf("%d cancelled, %d claimed rows cancelled", cancelled, both)
	}
}

// TestMoveSendsMatchesSetSendAt checks the batched send move stores the same
// text as the move of one send time, and skips sent rows
func TestMoveSendsMatchesSetSendAt(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "move", nil)
	campaignID := ptrUUID()
	createHiddenCampaign(t, db, campaignID, programID)
	sendAt := func(id *uuid.UUID) string {
		var v *string
		db.Raw("SELECT CAST(send_at AS TEXT) FROM campaign_recipients WHERE id = ?", id).Scan(&v)
		return str(v)
	}
	moves := []SendMove{}
	twins := []*uuid.UUID{}
	for i := 0; i < programEnrollmentBatch+20; i++ {
		a := addCampaignRecipient(t, db, campaignID, ptrUUID(), nil, false)
		b := addCampaignRecipient(t, db, campaignID, ptrUUID(), nil, false)
		at := time.Now().Add(time.Duration(i)*time.Hour + 5*time.Millisecond)
		moves = append(moves, SendMove{ID: *a, SendAt: at})
		twins = append(twins, b)
		if err := r.SetSendAt(ctx, []*uuid.UUID{b}, at); err != nil {
			t.Fatalf("set send at: %v", err)
		}
	}
	sent := addCampaignRecipient(t, db, campaignID, ptrUUID(), nil, true)
	moves = append(moves, SendMove{ID: *sent, SendAt: time.Now()})
	if err := r.MoveSends(ctx, moves); err != nil {
		t.Fatalf("move sends: %v", err)
	}
	for i, b := range twins {
		got, want := sendAt(&moves[i].ID), sendAt(b)
		if got != want || got == "<nil>" {
			t.Fatalf("row %d: moved %s, set %s", i, got, want)
		}
	}
	if v := sendAt(sent); v != "<nil>" {
		t.Fatalf("a sent row must not be moved, got %s", v)
	}
}

// deliveryKeys turns deliveries into sorted comparable keys
func deliveryKeys(ds []ProgramDelivery) []string {
	out := []string{}
	for _, d := range ds {
		k := d.RecipientID.String() + "|" + d.StepID.String() + "|" + string(rune('0'+d.LoopIndex)) + "|"
		if d.TemplateID != nil {
			k += d.TemplateID.String()
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestPeopleSendsMatchesPersonReads checks the sends read for a batch answer
// the same as the reads made for each person
func TestPeopleSendsMatchesPersonReads(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "people", nil)
	otherProgram := createProgram(t, db, "other", nil)
	t1, t2 := ptrUUID(), ptrUUID()
	s1 := createStep(t, db, programID, t1, 0)
	s2 := createStep(t, db, programID, t2, 1)
	removedStep := ptrUUID()
	mkCampaign := func(step *uuid.UUID, loop int, template *uuid.UUID, closed bool) *uuid.UUID {
		id := linkCampaign(t, db, programID, step, loop)
		createHiddenCampaign(t, db, id, programID)
		db.Model(&database.Campaign{}).Where("id = ?", id).Update("campaign_template_id", template)
		if closed {
			db.Model(&database.Campaign{}).Where("id = ?", id).Update("closed_at", time.Now())
		}
		return id
	}
	c1 := mkCampaign(s1, 0, t1, false)
	c2 := mkCampaign(s2, 0, t2, true)
	c3 := mkCampaign(s1, 1, t1, false)
	c4 := mkCampaign(removedStep, 0, t2, false)
	// a campaign of another program is never read
	foreign := ptrUUID()
	createHiddenCampaign(t, db, foreign, otherProgram)

	named, anonRecipient, stripped, nobody := ptrUUID(), ptrUUID(), ptrUUID(), ptrUUID()
	anon, strippedAnon := ptrUUID(), ptrUUID()
	setSendAt := func(id *uuid.UUID, at time.Time) {
		db.Model(&database.CampaignRecipient{}).Where("id = ?", id).Update("send_at", utils.RFC3339UTC(at))
	}
	cancel := func(id *uuid.UUID) {
		db.Model(&database.CampaignRecipient{}).Where("id = ?", id).Update("cancelled_at", utils.NowRFC3339UTC())
	}
	now := time.Now()
	// named: sent in c1, waiting in closed c2, waiting in removed step c4
	setSendAt(addCampaignRecipient(t, db, c1, named, nil, true), now.Add(-48*time.Hour))
	setSendAt(addCampaignRecipient(t, db, c2, named, nil, false), now.Add(-24*time.Hour))
	setSendAt(addCampaignRecipient(t, db, c4, named, nil, false), now.Add(-30*time.Hour))
	setSendAt(addCampaignRecipient(t, db, foreign, named, nil, false), now.Add(time.Hour))
	// anonymous with link: sent in c1, cancelled newer one in c3
	setSendAt(addCampaignRecipient(t, db, c1, anonRecipient, anon, true), now.Add(-72*time.Hour))
	late := addCampaignRecipient(t, db, c3, anonRecipient, anon, false)
	setSendAt(late, now.Add(time.Hour))
	cancel(late)
	// anonymous with the link removed: only the pseudonym is left
	setSendAt(addCampaignRecipient(t, db, c1, nil, strippedAnon, true), now.Add(-96*time.Hour))
	setSendAt(addCampaignRecipient(t, db, c3, nil, strippedAnon, false), now.Add(-10*time.Hour))

	people := []ProgramPerson{
		{RecipientID: named},
		{RecipientID: anonRecipient, AnonymizedID: anon},
		{RecipientID: stripped, AnonymizedID: strippedAnon},
		{RecipientID: nobody},
		{AnonymizedID: strippedAnon},
	}
	batch, err := r.GetPeopleSends(ctx, programID, people)
	if err != nil {
		t.Fatalf("people sends: %v", err)
	}
	for i, p := range people {
		for loop := 0; loop < 2; loop++ {
			want, err := r.GetLoopDeliveries(ctx, programID, p.RecipientID, p.AnonymizedID, loop)
			if err != nil {
				t.Fatalf("loop deliveries: %v", err)
			}
			got := batch.LoopDeliveries(p, loop)
			gk, wk := deliveryKeys(got), deliveryKeys(want)
			if len(gk) != len(wk) {
				t.Fatalf("person %d loop %d: batch %v, read %v", i, loop, gk, wk)
			}
			for j := range gk {
				if gk[j] != wk[j] {
					t.Fatalf("person %d loop %d: batch %v, read %v", i, loop, gk, wk)
				}
			}
		}
		for _, c := range []*uuid.UUID{c1, c2, c3, c4, foreign} {
			recipientID := p.RecipientID
			want, err := r.GetPersonSend(ctx, c, recipientID, p.AnonymizedID)
			if err != nil {
				t.Fatalf("person send: %v", err)
			}
			got := batch.PersonSend(*c, p)
			if *c == *foreign {
				// the batch only knows the program's own campaigns, which is all
				// the scheduler asks for
				continue
			}
			if (got == nil) != (want == nil) || (got != nil && (got.ID != want.ID ||
				(got.SentAt == nil) != (want.SentAt == nil) || (got.CancelledAt == nil) != (want.CancelledAt == nil))) {
				t.Fatalf("person %d campaign %s: batch %+v, read %+v", i, c, got, want)
			}
		}
		want, err := r.GetNewestScheduledSend(ctx, programID, p.RecipientID, p.AnonymizedID)
		if err != nil {
			t.Fatalf("newest: %v", err)
		}
		got := batch.NewestScheduledSend(p)
		if (got == nil) != (want == nil) || (got != nil && (!got.SendAt.Equal(want.SendAt) || got.StepID != want.StepID)) {
			t.Fatalf("person %d newest: batch %+v, read %+v", i, got, want)
		}
	}
	// nobody to read still answers
	empty, err := r.GetPeopleSends(ctx, programID, nil)
	if err != nil || empty.NewestScheduledSend(ProgramPerson{RecipientID: named}) != nil {
		t.Fatalf("empty batch: %v", err)
	}
}

// TestPeopleSendsLoopWindow checks a read limited to the loops around each
// person answers the same as a read of every loop, also over more people than
// one read names
func TestPeopleSendsLoopWindow(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "loops", nil)
	step := createStep(t, db, programID, ptrUUID(), 0)
	campaigns := []*uuid.UUID{}
	for loop := 0; loop < 6; loop++ {
		id := linkCampaign(t, db, programID, step, loop)
		createHiddenCampaign(t, db, id, programID)
		campaigns = append(campaigns, id)
	}
	now := time.Now()
	people := []ProgramPerson{}
	all := []ProgramPerson{}
	for i := 0; i < programPeopleReadChunk*2+3; i++ {
		rid := ptrUUID()
		// sent in loops 0 to 4, the send of loop 4 is the newest
		for loop := 0; loop <= 4; loop++ {
			id := addCampaignRecipient(t, db, campaigns[loop], rid, nil, loop < 4)
			db.Model(&database.CampaignRecipient{}).Where("id = ?", id).
				Update("send_at", utils.RFC3339UTC(now.Add(time.Duration(loop-5)*time.Hour)))
		}
		loop := 4
		people = append(people, ProgramPerson{RecipientID: rid, Loop: &loop})
		all = append(all, ProgramPerson{RecipientID: rid})
	}
	window, err := r.GetPeopleSends(ctx, programID, people)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	full, err := r.GetPeopleSends(ctx, programID, all)
	if err != nil {
		t.Fatalf("full: %v", err)
	}
	for i, p := range people {
		if len(window.LoopDeliveries(p, 4)) != 1 || len(full.LoopDeliveries(all[i], 4)) != 1 {
			t.Fatalf("person %d: loop 4 deliveries differ", i)
		}
		for _, loop := range []int{4, 5} {
			got, want := window.PersonSend(*campaigns[loop], p), full.PersonSend(*campaigns[loop], all[i])
			if (got == nil) != (want == nil) || (got != nil && got.ID != want.ID) {
				t.Fatalf("person %d loop %d: window %+v, full %+v", i, loop, got, want)
			}
		}
		got, want := window.NewestScheduledSend(p), full.NewestScheduledSend(all[i])
		if got == nil || want == nil || !got.SendAt.Equal(want.SendAt) || got.StepID != want.StepID {
			t.Fatalf("person %d newest: window %+v, full %+v", i, got, want)
		}
	}
	// the window leaves out the old loops
	if n := len(window.rowsOf(people[0])); n != 2 {
		t.Fatalf("expected the sends of loops 3 and 4, got %d", n)
	}
}

// TestCancelUnsentOverChunks checks the program wide cancels reach every
// unsent row over more than one write and leave sent rows and rows before the
// given time alone
func TestCancelUnsentOverChunks(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "cancel", nil)
	campaign := ptrUUID()
	createHiddenCampaign(t, db, campaign, programID)
	now := time.Now()
	n := ProgramWriteChunk + 7
	early := []*uuid.UUID{}
	for i := 0; i < n; i++ {
		id := addCampaignRecipient(t, db, campaign, ptrUUID(), nil, false)
		at := now.Add(time.Hour)
		if i%2 == 0 {
			at = now.Add(-time.Hour)
			early = append(early, id)
		}
		db.Model(&database.CampaignRecipient{}).Where("id = ?", id).Update("send_at", utils.RFC3339UTC(at))
	}
	sent := addCampaignRecipient(t, db, campaign, ptrUUID(), nil, true)
	count := func() int64 {
		var c int64
		db.Model(&database.CampaignRecipient{}).Where("campaign_id = ? AND cancelled_at IS NOT NULL", campaign).Count(&c)
		return c
	}
	if err := r.CancelUnsentFrom(ctx, programID, now); err != nil {
		t.Fatalf("cancel from: %v", err)
	}
	if got := count(); got != int64(n-len(early)) {
		t.Fatalf("expected %d cancelled from now, got %d", n-len(early), got)
	}
	if err := r.CancelAllUnsent(ctx, programID); err != nil {
		t.Fatalf("cancel all: %v", err)
	}
	if got := count(); got != int64(n) {
		t.Fatalf("expected %d cancelled, got %d", n, got)
	}
	var row database.CampaignRecipient
	db.Where("id = ?", sent).First(&row)
	if row.CancelledAt != nil {
		t.Fatal("a sent row must not be cancelled")
	}
}

// TestGetAnonymousProgramIDsSkipsClosed checks the identity removal does not
// visit a closed program or a program that is not anonymous
func TestGetAnonymousProgramIDsSkipsClosed(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	open := createProgram(t, db, "open", nil)
	closed := createProgram(t, db, "closed", nil)
	createProgram(t, db, "named", nil)
	db.Model(&database.Program{}).Where("id IN ?", []string{open.String(), closed.String()}).Update("is_anonymous", true)
	db.Model(&database.Program{}).Where("id = ?", closed).Update("closed_at", time.Now())
	ids, err := r.GetAnonymousProgramIDs(ctx)
	if err != nil {
		t.Fatalf("ids: %v", err)
	}
	if len(ids) != 1 || *ids[0] != *open {
		t.Fatalf("ids = %v, want only the open anonymous program", ids)
	}
}

// TestRemoveIdentityOverBatches checks the identity removal changes every old
// sent row of the program over several batches and leaves other programs
func TestRemoveIdentityOverBatches(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "anon", nil)
	otherID := createProgram(t, db, "other", nil)
	campaign := ptrUUID()
	createHiddenCampaign(t, db, campaign, programID)
	otherCampaign := ptrUUID()
	createHiddenCampaign(t, db, otherCampaign, otherID)
	n := programIdentityBatch*2 + 3
	old := time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	rows := make([]*database.CampaignRecipient, 0, n+1)
	for i := 0; i < n+1; i++ {
		c := campaign
		if i == n {
			c = otherCampaign
		}
		rows = append(rows, &database.CampaignRecipient{
			ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
			CampaignID: c, RecipientID: ptrUUID(), AnonymizedID: ptrUUID(),
		})
	}
	if err := db.CreateInBatches(rows, 200).Error; err != nil {
		t.Fatalf("add sends: %v", err)
	}
	db.Model(&database.CampaignRecipient{}).Where("1 = 1").Update("sent_at", old)
	prev := WriteChunkPause
	WriteChunkPause = 0
	defer func() { WriteChunkPause = prev }()
	changed, err := r.RemoveIdentityOfSendsBefore(ctx, programID, time.Now().Add(-14*24*time.Hour))
	if err != nil {
		t.Fatalf("remove identity: %v", err)
	}
	if changed != int64(n) {
		t.Fatalf("rows changed = %d, want %d", changed, n)
	}
	var left int64
	db.Model(&database.CampaignRecipient{}).Where("recipient_id IS NOT NULL").Count(&left)
	if left != 1 {
		t.Fatalf("rows with a person = %d, want only the other program row", left)
	}
}

// TestProgramCancelUnsent checks both cancels touch only rows that are not
// sent, set updated_at, and the recipient cancel works over more recipients
// than one batch holds
func TestProgramCancelUnsent(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "cancel", nil)
	campaignID := ptrUUID()
	createHiddenCampaign(t, db, campaignID, programID)
	old := time.Now().Add(-24 * time.Hour)
	recipients := []*uuid.UUID{}
	rows := []*uuid.UUID{}
	for i := 0; i < programEnrollmentBatch+5; i++ {
		rid := ptrUUID()
		recipients = append(recipients, rid)
		rows = append(rows, addCampaignRecipient(t, db, campaignID, rid, nil, i == 0))
	}
	db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", campaignID).Update("updated_at", old)
	if err := r.CancelUnsentForProgramRecipients(ctx, programID, recipients); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var cancelled int64
	db.Model(&database.CampaignRecipient{}).Where("cancelled_at IS NOT NULL").Count(&cancelled)
	if cancelled != int64(len(recipients)-1) {
		t.Fatalf("cancelled %d, want %d", cancelled, len(recipients)-1)
	}
	row := database.CampaignRecipient{}
	db.Where("id = ?", rows[1]).First(&row)
	if row.UpdatedAt == nil || !row.UpdatedAt.After(old.Add(time.Hour)) {
		t.Fatalf("updated_at must move on a cancel: %v", row.UpdatedAt)
	}
	row = database.CampaignRecipient{}
	db.Where("id = ?", rows[0]).First(&row)
	if row.CancelledAt != nil {
		t.Fatal("a sent row must not be cancelled")
	}

	// a send planned at or after the end is cancelled, one before it is kept
	other := ptrUUID()
	createHiddenCampaign(t, db, other, programID)
	end := time.Now().Add(48 * time.Hour)
	before := addCampaignRecipient(t, db, other, ptrUUID(), nil, false)
	after := addCampaignRecipient(t, db, other, ptrUUID(), nil, false)
	db.Model(&database.CampaignRecipient{}).Where("id = ?", before).Update("send_at", utils.RFC3339UTC(end.Add(-time.Hour)))
	db.Model(&database.CampaignRecipient{}).Where("id = ?", after).Update("send_at", utils.RFC3339UTC(end))
	if err := r.CancelUnsentFrom(ctx, programID, end); err != nil {
		t.Fatalf("cancel from: %v", err)
	}
	row = database.CampaignRecipient{}
	db.Where("id = ?", before).First(&row)
	if row.CancelledAt != nil {
		t.Fatal("a send before the end must stay")
	}
	row = database.CampaignRecipient{}
	db.Where("id = ?", after).First(&row)
	if row.CancelledAt == nil {
		t.Fatal("a send at the end must be cancelled")
	}
}

// TestProgramHeldSendsAndSetSendAt checks the held sends are the open, unsent
// and not cancelled ones, and a move of the send time skips sent rows
func TestProgramHeldSendsAndSetSendAt(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "held", nil)
	open, closed := ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, open, programID)
	createHiddenCampaign(t, db, closed, programID)
	db.Model(&database.Campaign{}).Where("id = ?", closed).Update("closed_at", time.Now())
	held := addCampaignRecipient(t, db, open, ptrUUID(), nil, false)
	sent := addCampaignRecipient(t, db, open, ptrUUID(), nil, true)
	cancelled := addCampaignRecipient(t, db, open, ptrUUID(), nil, false)
	db.Model(&database.CampaignRecipient{}).Where("id = ?", cancelled).Update("cancelled_at", utils.NowRFC3339UTC())
	addCampaignRecipient(t, db, closed, ptrUUID(), nil, false)
	got, err := r.GetHeldSends(ctx, programID)
	if err != nil || len(got) != 1 || got[0].ID != *held {
		t.Fatalf("held sends: %v %+v", err, got)
	}
	at := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	if err := r.SetSendAt(ctx, []*uuid.UUID{held, sent, nil}, at); err != nil {
		t.Fatalf("set send at: %v", err)
	}
	row := database.CampaignRecipient{}
	db.Where("id = ?", held).First(&row)
	if row.SendAt == nil || !row.SendAt.Equal(at) {
		t.Fatalf("held send moved to %v, want %v", row.SendAt, at)
	}
	row = database.CampaignRecipient{}
	db.Where("id = ?", sent).First(&row)
	if row.SendAt != nil {
		t.Fatal("a sent row must not be moved")
	}
}

// TestDeliveredIgnoresCancelledAndClosedUnsent checks that a cancelled send and
// a send that never went out from a closed campaign do not use up a step, while
// a sent one and one still waiting in an open campaign do
func TestDeliveredIgnoresCancelledAndClosedUnsent(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	recipientID := ptrUUID()
	steps := map[string]*uuid.UUID{}
	for i, name := range []string{"sent", "waiting", "cancelled", "closedUnsent", "closedSent"} {
		stepID := createStep(t, db, programID, ptrUUID(), i)
		steps[name] = stepID
		campaignID := linkCampaign(t, db, programID, stepID, 0)
		createHiddenCampaign(t, db, campaignID, programID)
		closed := name == "closedUnsent" || name == "closedSent"
		if closed {
			db.Model(&database.Campaign{}).Where("id = ?", campaignID).Update("closed_at", time.Now().Add(-time.Minute).UTC())
		}
		sent := name == "sent" || name == "closedSent"
		crID := addCampaignRecipient(t, db, campaignID, recipientID, nil, sent)
		if name == "cancelled" {
			db.Model(&database.CampaignRecipient{}).Where("id = ?", crID).Update("cancelled_at", utils.NowRFC3339UTC())
		}
	}
	got, err := deliveredStepIDs(ctx, r, programID, recipientID, nil, 0)
	if err != nil {
		t.Fatalf("delivered: %v", err)
	}
	for name, stepID := range steps {
		want := name == "sent" || name == "waiting" || name == "closedSent"
		if got[*stepID] != want {
			t.Errorf("step %s delivered = %v, want %v", name, got[*stepID], want)
		}
	}
	deliveries, err := r.GetDeliveries(ctx, programID, nil)
	if err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	if len(deliveries) != 3 {
		t.Errorf("deliveries = %d, want 3", len(deliveries))
	}
}

// TestDeliveredMatchesPseudonymAfterIdentityRemoved checks that old sends of an
// anonymous program lose the person link but still count by pseudonym, and that
// unsent and recent rows keep it
func TestDeliveredMatchesPseudonymAfterIdentityRemoved(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "anon", nil)
	recipientID := ptrUUID()
	pseudonym := ptrUUID()
	oldStep := createStep(t, db, programID, ptrUUID(), 0)
	oldCampaign := linkCampaign(t, db, programID, oldStep, 0)
	createHiddenCampaign(t, db, oldCampaign, programID)
	oldRow := addCampaignRecipient(t, db, oldCampaign, recipientID, pseudonym, true)
	db.Model(&database.CampaignRecipient{}).Where("id = ?", oldRow).Updates(map[string]any{
		"sent_at":   utils.RFC3339UTC(time.Now().Add(-20 * 24 * time.Hour)),
		"lure_code": "OLDCODE1",
	})
	newStep := createStep(t, db, programID, ptrUUID(), 1)
	newCampaign := linkCampaign(t, db, programID, newStep, 0)
	createHiddenCampaign(t, db, newCampaign, programID)
	newRow := addCampaignRecipient(t, db, newCampaign, recipientID, pseudonym, true)
	unsentStep := createStep(t, db, programID, ptrUUID(), 2)
	unsentCampaign := linkCampaign(t, db, programID, unsentStep, 0)
	createHiddenCampaign(t, db, unsentCampaign, programID)
	unsentRow := addCampaignRecipient(t, db, unsentCampaign, recipientID, pseudonym, false)

	n, err := r.RemoveIdentityOfSendsBefore(ctx, programID, time.Now().Add(-14*24*time.Hour))
	if err != nil {
		t.Fatalf("remove identity: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows changed = %d, want 1", n)
	}
	var old database.CampaignRecipient
	db.Where("id = ?", oldRow).First(&old)
	if old.RecipientID != nil || old.AnonymizedID == nil {
		t.Fatal("old row must keep only the pseudonym")
	}
	// the lure code stays so the link works until the program closes
	if old.LureCode == nil || *old.LureCode != "OLDCODE1" {
		t.Fatalf("old row lure code = %v, want it kept", old.LureCode)
	}
	for _, id := range []*uuid.UUID{newRow, unsentRow} {
		var row database.CampaignRecipient
		db.Where("id = ?", id).First(&row)
		if row.RecipientID == nil {
			t.Fatal("recent and unsent rows must keep the person link")
		}
	}
	// without the pseudonym the old step looks undelivered, with it delivered
	got, err := deliveredStepIDs(ctx, r, programID, recipientID, nil, 0)
	if err != nil {
		t.Fatalf("delivered: %v", err)
	}
	if got[*oldStep] {
		t.Fatal("old step found by recipient id after the link was removed")
	}
	got, err = deliveredStepIDs(ctx, r, programID, recipientID, pseudonym, 0)
	if err != nil {
		t.Fatalf("delivered: %v", err)
	}
	if !got[*oldStep] || !got[*newStep] || !got[*unsentStep] {
		t.Fatalf("pseudonym match missed a step: %v", got)
	}
	send, err := r.GetPersonSend(ctx, oldCampaign, recipientID, pseudonym)
	if err != nil || send == nil || send.ID != *oldRow {
		t.Fatalf("person send by pseudonym = %v, %v", send, err)
	}
}

// TestStepCampaignCanBeReplaced checks that a second campaign can be linked to
// the same step and loop, and that the newest link comes first
func TestStepCampaignCanBeReplaced(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	stepID := createStep(t, db, programID, ptrUUID(), 0)
	first := linkCampaign(t, db, programID, stepID, 0)
	time.Sleep(5 * time.Millisecond)
	second := ptrUUID()
	if err := r.InsertProgramCampaign(ctx, programID, stepID, 0, second); err != nil {
		t.Fatalf("second link for the same step and loop: %v", err)
	}
	links, err := r.GetProgramCampaigns(ctx, programID, stepID, 0)
	if err != nil {
		t.Fatalf("links: %v", err)
	}
	if len(links) != 2 || *links[0].CampaignID != *second || *links[1].CampaignID != *first {
		t.Fatalf("links not newest first")
	}
	other, err := r.GetProgramCampaigns(ctx, programID, stepID, 1)
	if err != nil || len(other) != 0 {
		t.Fatalf("another loop must have no links, got %d", len(other))
	}
}

// TestReviveCancelledSend checks that a cancelled unsent row goes back in the
// queue with the new language stamp and a sent row is never changed
func TestReviveCancelledSend(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	campaignID := ptrUUID()
	createHiddenCampaign(t, db, campaignID, programID)
	cancelled := addCampaignRecipient(t, db, campaignID, ptrUUID(), nil, false)
	sent := addCampaignRecipient(t, db, campaignID, ptrUUID(), nil, true)
	stamp := utils.NowRFC3339UTC()
	for _, id := range []*uuid.UUID{cancelled, sent} {
		db.Model(&database.CampaignRecipient{}).Where("id = ?", id).
			Updates(map[string]any{"cancelled_at": stamp, "language": "fr"})
	}
	sendAt := time.Now().Add(time.Hour)
	german := "de"
	for _, id := range []*uuid.UUID{cancelled, sent} {
		if err := r.ReviveCancelledSend(ctx, id, sendAt, &german); err != nil {
			t.Fatalf("revive: %v", err)
		}
	}
	var row database.CampaignRecipient
	db.Where("id = ?", cancelled).First(&row)
	if row.CancelledAt != nil || row.SendAt == nil {
		t.Fatal("cancelled unsent row was not revived")
	}
	if row.Language == nil || *row.Language != "de" {
		t.Fatalf("a revived row must get the new stamp, got %v", row.Language)
	}
	var sentRow database.CampaignRecipient
	db.Where("id = ?", sent).First(&sentRow)
	if sentRow.CancelledAt == nil || sentRow.Language == nil || *sentRow.Language != "fr" {
		t.Fatal("a sent row must not be changed")
	}
	// a revive with no language clears the stamp, the template has none
	db.Model(&database.CampaignRecipient{}).Where("id = ?", cancelled).Update("cancelled_at", stamp)
	if err := r.ReviveCancelledSend(ctx, cancelled, sendAt, nil); err != nil {
		t.Fatalf("revive: %v", err)
	}
	row = database.CampaignRecipient{}
	db.Where("id = ?", cancelled).First(&row)
	if row.CancelledAt != nil || row.Language != nil {
		t.Fatalf("a revive with no language must store no stamp, got %v", row.Language)
	}
}

// deliveredStepIDs returns the steps a recipient has been given in a loop
func deliveredStepIDs(
	ctx context.Context,
	r *Program,
	programID *uuid.UUID,
	recipientID *uuid.UUID,
	anonymizedID *uuid.UUID,
	loopIndex int,
) (map[uuid.UUID]bool, error) {
	deliveries, err := r.GetLoopDeliveries(ctx, programID, recipientID, anonymizedID, loopIndex)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]bool, len(deliveries))
	for _, d := range deliveries {
		out[d.StepID] = true
	}
	return out, nil
}

// addProgramCampaign stores a hidden campaign of a program
func addProgramCampaign(t *testing.T, db *gorm.DB, programID *uuid.UUID) *uuid.UUID {
	t.Helper()
	camp := ptrUUID()
	if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + camp.String(), ProgramID: programID}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	return camp
}

// TestRemoveIdentityConcurrentDelete checks the identity removal of an
// anonymous program reaches every sent row when rows of its first batch are
// deleted while the write waits for them
func TestRemoveIdentityConcurrentDelete(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	camp := addProgramCampaign(t, db, programID)
	addSends(t, db, camp, 1000)
	sentAt := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	if err := db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", camp).
		Updates(map[string]any{"sent_at": utils.RFC3339UTC(sentAt), "anonymized_id": gorm.Expr("gen_random_uuid()")}).Error; err != nil {
		t.Fatalf("mark sent: %v", err)
	}
	victims := everySecond(t, db, &database.CampaignRecipient{}, "campaign_id", camp)
	var removed int64
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Where("id IN ?", victims).Delete(&database.CampaignRecipient{}).Error
	}, func() error {
		var err error
		removed, err = r.RemoveIdentityOfSendsBefore(ctx, programID, time.Now())
		return err
	})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	var linked int64
	if err := db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND recipient_id IS NOT NULL", camp).Count(&linked).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if linked != 0 || removed != int64(1000-len(victims)) {
		t.Fatalf("%d sends still name a person, %d removed", linked, removed)
	}
}
