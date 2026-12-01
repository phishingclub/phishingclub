package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// TestPauseBetweenWritesRespectsCancel checks the pause between chunked writes
// waits its time and ends early with the context error once the context ends
func TestPauseBetweenWritesRespectsCancel(t *testing.T) {
	// opened first, it sets the engine of the process the pause depends on
	db := newProgramTestDB(t)
	start := time.Now()
	if err := PauseBetweenWrites(context.Background()); err != nil {
		t.Fatalf("pause: %v", err)
	}
	took := time.Since(start)
	// postgres writes the chunks back to back, see writePacing
	if testdb.IsPostgres() && took >= WriteChunkPause {
		t.Fatalf("postgres paused for %v", took)
	}
	if !testdb.IsPostgres() && took < WriteChunkPause {
		t.Fatalf("pause took %v, want at least %v", took, WriteChunkPause)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	if err := PauseBetweenWrites(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause on an ended context: %v", err)
	}
	if took := time.Since(start); took >= WriteChunkPause {
		t.Fatalf("pause on an ended context took %v", took)
	}
	// a batched delete stops at the first pause of an ended context and keeps
	// the rows it did not reach
	camp, eventID := ptrUUID(), ptrUUID()
	addEvents(t, db, camp, eventID, deleteBatch*3)
	ctx, cancel = context.WithCancel(context.Background())
	db.Callback().Delete().After("gorm:delete").Register("zz_cancel_after_delete", func(*gorm.DB) { cancel() })
	where := clause.Eq{Column: clause.Column{Name: "campaign_id"}, Value: camp}
	err := deleteInBatches(ctx, db, &database.CampaignEvent{}, where, deleteBatch)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("delete on a cancelled context: %v", err)
	}
	if got := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", camp); got != int64(deleteBatch*2) {
		t.Fatalf("%d events left, want %d", got, deleteBatch*2)
	}
	// the delete of a campaign finishes also when its request ends, so the
	// campaign is never left half deleted
	if err := (&Campaign{DB: db}).DeleteEventsByCampaignID(ctx, camp); err != nil {
		t.Fatalf("campaign delete on a cancelled context: %v", err)
	}
	if got := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", camp); got != 0 {
		t.Fatalf("%d events left, want none", got)
	}
}

// TestDeleteBatchSizes checks a batched delete of sends starts with
// deleteBatchSends rows per write and a batched delete of events with
// deleteBatch rows, that a later write removes no fewer rows than the first
// and no more than deleteBatchMax, and that every row is deleted
func TestDeleteBatchSizes(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, eventID := ptrUUID(), ptrUUID()
	addSends(t, db, camp, deleteBatchSends*2+3)
	addEvents(t, db, camp, eventID, deleteBatch+3)
	writes := map[string][]int64{}
	db.Callback().Delete().After("gorm:delete").Register("zz_count_rows", func(tx *gorm.DB) {
		writes[tx.Statement.Table] = append(writes[tx.Statement.Table], tx.RowsAffected)
	})
	if err := (&CampaignRecipient{DB: db}).DeleteByCampaigID(ctx, camp); err != nil {
		t.Fatalf("delete sends: %v", err)
	}
	if err := (&Campaign{DB: db}).DeleteEventsByCampaignID(ctx, camp); err != nil {
		t.Fatalf("delete events: %v", err)
	}
	for table, want := range map[string]struct{ first, total int64 }{
		database.CAMPAIGN_RECIPIENT_TABLE_NAME: {deleteBatchSends, deleteBatchSends*2 + 3},
		database.CAMPAIGN_EVENT_TABLE:          {deleteBatch, deleteBatch + 3},
	} {
		got := writes[table]
		if len(got) < 2 || got[0] != want.first {
			t.Fatalf("%s writes %v, want a first write of %d", table, got, want.first)
		}
		total := int64(0)
		for i, n := range got {
			if n > deleteBatchMax || (i > 0 && i < len(got)-1 && n < want.first) {
				t.Fatalf("%s writes %v out of bounds", table, got)
			}
			total += n
		}
		if total != want.total {
			t.Fatalf("%s writes %v, want %d rows in all", table, got, want.total)
		}
	}
}

// TestWritePacer checks the pacer lets short runs of writes go on without a
// pause and pauses once the writes since the last pause took half of
// MaxBusyWait
func TestWritePacer(t *testing.T) {
	// sets the engine of the process the pause depends on
	newProgramTestDB(t)
	defer func(v time.Duration) { WriteChunkPause = v }(WriteChunkPause)
	WriteChunkPause = 30 * time.Millisecond
	ctx := context.Background()
	var p WritePacer
	if testdb.IsPostgres() {
		// postgres never pauses, see writePacing, an ended context still ends
		// the run
		start := time.Now()
		for i := 0; i < 5; i++ {
			if err := p.Pause(ctx); err != nil {
				t.Fatalf("pause: %v", err)
			}
			time.Sleep(MaxBusyWait / 2)
		}
		if took := time.Since(start); took >= 5*MaxBusyWait/2+WriteChunkPause {
			t.Fatalf("postgres paused, the run took %v", took)
		}
		ended, cancel := context.WithCancel(ctx)
		cancel()
		if err := p.Pause(ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("pause on an ended context: %v", err)
		}
		return
	}
	start := time.Now()
	for i := 0; i < 5; i++ {
		if err := p.Pause(ctx); err != nil {
			t.Fatalf("pause: %v", err)
		}
	}
	if took := time.Since(start); took >= WriteChunkPause {
		t.Fatalf("a short run paused for %v", took)
	}
	time.Sleep(MaxBusyWait / 2)
	start = time.Now()
	if err := p.Pause(ctx); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if took := time.Since(start); took < WriteChunkPause {
		t.Fatalf("a long run paused for %v, want at least %v", took, WriteChunkPause)
	}
	// the run starts again after a pause
	start = time.Now()
	if err := p.Pause(ctx); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if took := time.Since(start); took >= WriteChunkPause {
		t.Fatalf("the run after a pause paused for %v", took)
	}
	// an ended context ends a pause that is due
	time.Sleep(MaxBusyWait / 2)
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := p.Pause(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause on an ended context: %v", err)
	}
}

// storedEnrollment is an enrollment row as sqlite stores it, as text
type storedEnrollment struct {
	RoundStartAt *string
	NextDueAt    *string
	Status       string
	ExitedAt     *string
	MissingSince *string
	CompletedAt  *string
}

func readStoredEnrollment(t *testing.T, db *gorm.DB, id *uuid.UUID) storedEnrollment {
	t.Helper()
	row := storedEnrollment{}
	if err := db.Raw(
		"SELECT CAST(round_start_at AS TEXT) AS round_start_at, CAST(next_due_at AS TEXT) AS next_due_at, status, "+
			"CAST(exited_at AS TEXT) AS exited_at, CAST(missing_since AS TEXT) AS missing_since, "+
			"CAST(completed_at AS TEXT) AS completed_at FROM program_enrollments WHERE id = ?", id,
	).Scan(&row).Error; err != nil {
		t.Fatalf("read enrollment: %v", err)
	}
	return row
}

func (e storedEnrollment) text() string {
	return str(e.RoundStartAt) + "|" + str(e.NextDueAt) + "|" + e.Status + "|" + str(e.ExitedAt) + "|" +
		str(e.MissingSince) + "|" + str(e.CompletedAt)
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// TestPlanEnrollmentsMatchesRowUpdates checks the batched plan write stores the
// same values as one update per person, over more than one batch
func TestPlanEnrollmentsMatchesRowUpdates(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "plan", nil)
	const n = 2*programEnrollmentBatch + 50
	base := time.Date(2026, 3, 29, 0, 30, 0, 0, time.FixedZone("x", 2*3600))
	exited := time.Now().Add(-time.Hour)
	batched := []*database.ProgramEnrollment{}
	single := []*database.ProgramEnrollment{}
	for i := 0; i < 2*n+1; i++ {
		rid := ptrUUID()
		e := &database.ProgramEnrollment{
			ProgramID: programID, RecipientID: rid,
			Status: model.ProgramEnrollmentExited, ExitedAt: &exited, MissingSince: &exited,
		}
		switch {
		case i < n:
			batched = append(batched, e)
		case i < 2*n:
			single = append(single, e)
		}
		if err := r.InsertEnrollments(ctx, []*database.ProgramEnrollment{e}); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	untouchedBefore := readStoredEnrollment(t, db, func() *uuid.UUID {
		var e database.ProgramEnrollment
		db.Order("created_at desc").First(&e)
		return e.ID
	}())
	plans := []EnrollmentPlan{}
	for i, e := range batched {
		round := base.Add(time.Duration(i) * 37 * time.Minute)
		due := round.Add(time.Duration(i)*time.Second + 123456789*time.Nanosecond)
		plans = append(plans, EnrollmentPlan{ID: e.ID, RoundStartAt: round, NextDueAt: due})
		if err := r.UpdateEnrollmentFields(ctx, single[i].ID, map[string]any{
			"status":         model.ProgramEnrollmentActive,
			"exited_at":      nil,
			"missing_since":  nil,
			"round_start_at": round,
			"next_due_at":    due,
		}); err != nil {
			t.Fatalf("row update: %v", err)
		}
	}
	if err := r.PlanEnrollments(ctx, plans, map[string]any{
		"status":        model.ProgramEnrollmentActive,
		"exited_at":     nil,
		"missing_since": nil,
	}); err != nil {
		t.Fatalf("plan: %v", err)
	}
	for i := range batched {
		got := readStoredEnrollment(t, db, batched[i].ID).text()
		want := readStoredEnrollment(t, db, single[i].ID).text()
		if got != want {
			t.Fatalf("row %d: batched %s, per row %s", i, got, want)
		}
	}
	// a row not in the plan is not changed
	var last database.ProgramEnrollment
	db.Order("created_at desc").First(&last)
	if after := readStoredEnrollment(t, db, last.ID).text(); after != untouchedBefore.text() {
		t.Fatalf("a row outside the plan changed: %s", after)
	}
	// no shared fields only moves the times
	if err := r.PlanEnrollments(ctx, plans[:1], nil); err != nil {
		t.Fatalf("plan without shared fields: %v", err)
	}
	if err := r.PlanEnrollments(ctx, nil, nil); err != nil {
		t.Fatalf("empty plan: %v", err)
	}
}

// TestProgramWritesCommitPerChunk checks the enrollment insert and plan write
// commit every ProgramWriteChunk rows on their own: all rows over a chunk
// boundary are stored, and a failure in a later chunk keeps the earlier ones
func TestProgramWritesCommitPerChunk(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "chunks", nil)
	const n = ProgramWriteChunk + 1
	// the first row of the second chunk is refused
	if err := testdb.CreateFailTrigger(db, "refuse_insert", "BEFORE INSERT", "program_enrollments", "NEW.status = 'refused'", "insert refused"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	rows := make([]*database.ProgramEnrollment, 0, n)
	for i := 0; i < n; i++ {
		status := model.ProgramEnrollmentActive
		if i == ProgramWriteChunk {
			status = "refused"
		}
		rows = append(rows, &database.ProgramEnrollment{ProgramID: programID, RecipientID: ptrUUID(), Status: status})
	}
	if err := r.InsertEnrollments(ctx, rows); err == nil {
		t.Fatalf("expected the second chunk to fail")
	}
	count, err := r.CountEnrollments(ctx, programID)
	if err != nil || count != ProgramWriteChunk {
		t.Fatalf("the first chunk must stay stored: %d %v", count, err)
	}
	if err := testdb.DropFailTrigger(db, "refuse_insert", "program_enrollments"); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	// a retry of the rest stores it
	rows[ProgramWriteChunk].Status = model.ProgramEnrollmentActive
	if err := r.InsertEnrollments(ctx, rows[ProgramWriteChunk:]); err != nil {
		t.Fatalf("insert the rest: %v", err)
	}
	if count, err = r.CountEnrollments(ctx, programID); err != nil || count != n {
		t.Fatalf("expected every row stored: %d %v", count, err)
	}

	// the plan write over the boundary: the last row is refused, the first
	// chunk keeps its new plan and the last row its old one
	if err := testdb.CreateFailTrigger(db, "refuse_plan", "BEFORE UPDATE", "program_enrollments", "OLD.position = 7", "plan refused"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	// the trigger refuses updates of the row only once it holds 7
	if err := r.UpdateEnrollmentFields(ctx, rows[n-1].ID, map[string]any{"position": 7}); err != nil {
		t.Fatalf("set position: %v", err)
	}
	base := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	plans := make([]EnrollmentPlan, 0, n)
	for _, e := range rows {
		plans = append(plans, EnrollmentPlan{ID: e.ID, RoundStartAt: base, NextDueAt: base})
	}
	if err := r.PlanEnrollments(ctx, plans, nil); err == nil {
		t.Fatalf("expected the second plan chunk to fail")
	}
	want := readStoredEnrollment(t, db, rows[0].ID).NextDueAt
	if want == nil {
		t.Fatalf("the first chunk must keep its plan")
	}
	if got := readStoredEnrollment(t, db, rows[ProgramWriteChunk-1].ID).NextDueAt; got == nil || *got != *want {
		t.Fatalf("the last row of the first chunk must keep its plan: %v", got)
	}
	if got := readStoredEnrollment(t, db, rows[n-1].ID).NextDueAt; got != nil {
		t.Fatalf("the refused row must keep its old plan, got %s", *got)
	}
}

// TestPauseAfterWrite checks the wait after a write follows the time the
// write took, between WriteChunkPause and MaxBusyWait, and that there is no
// wait when WriteChunkPause is zero
func TestPauseAfterWrite(t *testing.T) {
	// sets the engine of the process the pause depends on
	newProgramTestDB(t)
	defer func(v time.Duration) { WriteChunkPause = v }(WriteChunkPause)
	WriteChunkPause = 0
	start := time.Now()
	if err := PauseAfterWrite(context.Background(), time.Hour); err != nil || time.Since(start) > 20*time.Millisecond {
		t.Fatalf("no wait expected without a pause: %v %s", err, time.Since(start))
	}
	WriteChunkPause = 30 * time.Millisecond
	if testdb.IsPostgres() {
		// postgres writes the chunks back to back, see writePacing
		start := time.Now()
		for _, took := range []time.Duration{0, 60 * time.Millisecond, time.Second} {
			if err := PauseAfterWrite(context.Background(), took); err != nil {
				t.Fatalf("pause: %v", err)
			}
		}
		if d := time.Since(start); d > 20*time.Millisecond {
			t.Fatalf("postgres waited %s between writes", d)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := PauseAfterWrite(ctx, time.Second); err == nil {
			t.Fatal("expected the context error")
		}
		return
	}
	for _, c := range []struct {
		took, min, max time.Duration
	}{
		{0, 30 * time.Millisecond, 80 * time.Millisecond},
		{60 * time.Millisecond, 60 * time.Millisecond, 150 * time.Millisecond},
		{time.Second, MaxBusyWait, MaxBusyWait + 100*time.Millisecond},
	} {
		start := time.Now()
		if err := PauseAfterWrite(context.Background(), c.took); err != nil {
			t.Fatalf("pause: %v", err)
		}
		if d := time.Since(start); d < c.min || d > c.max {
			t.Fatalf("took %s: waited %s, want between %s and %s", c.took, d, c.min, c.max)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := PauseAfterWrite(ctx, time.Second); err == nil {
		t.Fatal("expected the context error")
	}
}

// TestInsertEnrollmentsSkipsEnrolled checks a list planned from an older read
// stores the new people and skips a person enrolled in between
func TestInsertEnrollmentsSkipsEnrolled(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "insert", nil)
	enrolled, joiner := ptrUUID(), ptrUUID()
	first := &database.ProgramEnrollment{ProgramID: programID, RecipientID: enrolled, Status: model.ProgramEnrollmentCompleted}
	if err := r.InsertEnrollments(ctx, []*database.ProgramEnrollment{first}); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	stale := []*database.ProgramEnrollment{
		{ProgramID: programID, RecipientID: enrolled, Status: model.ProgramEnrollmentActive},
		{ProgramID: programID, RecipientID: joiner, Status: model.ProgramEnrollmentActive},
	}
	if err := r.InsertEnrollments(ctx, stale); err != nil {
		t.Fatalf("stale insert: %v", err)
	}
	rows, err := r.GetEnrollmentPlansByProgramID(ctx, programID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected two enrollments, got %d %v", len(rows), err)
	}
	for _, e := range rows {
		if *e.RecipientID == *enrolled && e.Status != model.ProgramEnrollmentCompleted {
			t.Fatal("the enrolled person must keep their enrollment")
		}
	}
}

// TestEnrollmentStatusGuards checks the guarded writes change a person only in
// the status they were planned from
func TestEnrollmentStatusGuards(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "guards", nil)
	active := &database.ProgramEnrollment{ProgramID: programID, RecipientID: ptrUUID(), Status: model.ProgramEnrollmentActive}
	done := &database.ProgramEnrollment{ProgramID: programID, RecipientID: ptrUUID(), Status: model.ProgramEnrollmentCompleted}
	if err := r.InsertEnrollments(ctx, []*database.ProgramEnrollment{active, done}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := r.UpdateEnrollmentsFields(ctx, []*uuid.UUID{active.ID, done.ID}, map[string]any{
		"status": model.ProgramEnrollmentExited,
	}, model.ProgramEnrollmentActive); err != nil {
		t.Fatalf("update: %v", err)
	}
	exited, err := r.GetRecipientsWithStatus(ctx, programID, []*uuid.UUID{active.RecipientID, done.RecipientID}, model.ProgramEnrollmentExited)
	if err != nil || len(exited) != 1 || *exited[0] != *active.RecipientID {
		t.Fatalf("expected only the active person exited, got %v %v", exited, err)
	}
	if err := r.PlanEnrollments(ctx, []EnrollmentPlan{{ID: done.ID, RoundStartAt: time.Now(), NextDueAt: time.Now()}},
		map[string]any{"status": model.ProgramEnrollmentActive}, model.ProgramEnrollmentExited); err != nil {
		t.Fatalf("plan: %v", err)
	}
	var row database.ProgramEnrollment
	db.Where("id = ?", done.ID).First(&row)
	if row.Status != model.ProgramEnrollmentCompleted || row.NextDueAt != nil {
		t.Fatalf("a completed person must not be planned as a returning one, got %s %v", row.Status, row.NextDueAt)
	}
}

// TestProgramEnrollmentMigrateCreatesIndexes checks migrate creates the
// enrollment indexes and the unsent indexes of the program sends
func TestProgramEnrollmentMigrateCreatesIndexes(t *testing.T) {
	db := newProgramTestDB(t)
	if err := (database.ProgramEnrollment{}).Migrate(db); err != nil {
		t.Fatalf("migrate enrollments: %v", err)
	}
	if err := (database.CampaignRecipient{}).Migrate(db); err != nil {
		t.Fatalf("migrate sends: %v", err)
	}
	has := func(name string) bool {
		ok, err := testdb.HasIndex(db, name)
		if err != nil {
			t.Fatalf("index %s: %v", name, err)
		}
		return ok
	}
	for _, name := range []string{
		"idx_program_enrollments_status_due",
		"idx_program_enrollments_program_status_due",
		"idx_program_enrollments_program_recipient",
		"idx_campaign_recipients_unsent_campaign",
		"idx_campaign_recipients_campaign_send_at",
	} {
		if !has(name) {
			t.Fatalf("%s must exist", name)
		}
	}
	// a second run changes nothing
	if err := (database.ProgramEnrollment{}).Migrate(db); err != nil {
		t.Fatalf("migrate again: %v", err)
	}
}

// TestReleaseUnlinkedSendsOfRecipientPlan checks the release of the sends of
// a removed person finds the rows through the pseudonym index. The recipient
// index holds every unlinked row under the null value, so a read through it
// walks all of them inside the write.
func TestReleaseUnlinkedSendsOfRecipientPlan(t *testing.T) {
	db := newProgramTestDB(t)
	if err := (database.CampaignRecipient{}).Migrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	programID := createProgram(t, db, "p", nil)
	campaign := ptrUUID()
	createHiddenCampaign(t, db, campaign, programID)
	recipient := ptrUUID()
	pseudonym := ptrUUID()
	if err := db.Create(&database.ProgramEnrollment{
		ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
		ProgramID: programID, RecipientID: recipient, AnonymizedID: pseudonym,
	}).Error; err != nil {
		t.Fatalf("enroll: %v", err)
	}
	row := addCampaignRecipient(t, db, campaign, nil, pseudonym, true)
	if err := db.Model(&database.CampaignRecipient{}).Where("id = ?", row).
		Update("message_id", "m1").Error; err != nil {
		t.Fatalf("message id: %v", err)
	}
	var stmt string
	traced := db.Session(&gorm.Session{Logger: planLogger{Interface: logger.Default.LogMode(logger.Silent), sql: &stmt}})
	if err := (&Program{DB: traced}).ReleaseUnlinkedSendsOfRecipient(ctx, recipient); err != nil {
		t.Fatalf("release: %v", err)
	}
	var left int64
	db.Model(&database.CampaignRecipient{}).Where("id = ? AND message_id IS NOT NULL", row).Count(&left)
	if left != 0 {
		t.Fatalf("the message id of the unlinked send must be released")
	}
	plan := explainPlan(t, db, stmt)
	if strings.Contains(plan, "idx_campaign_recipients_recipient_id") {
		t.Fatalf("the release must not read the recipient index, plan: %s", plan)
	}
	if !strings.Contains(plan, "campaign_recipients USING INDEX idx_campaign_recipients_anonymized_id") &&
		!strings.Contains(plan, "campaign_recipients USING COVERING INDEX idx_campaign_recipients_anonymized_id") {
		t.Fatalf("the release must find the rows through the pseudonym index, plan: %s", plan)
	}
}

// TestProgramClearEnrollmentPseudonymsChunked checks the pseudonyms of a
// program are cleared in writes of at most ProgramWriteChunk rows, and the
// pseudonyms of another program stay
func TestProgramClearEnrollmentPseudonymsChunked(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "clear", nil)
	otherID := createProgram(t, db, "keep", nil)
	const n = 2*ProgramWriteChunk + 7
	rows := []*database.ProgramEnrollment{}
	for i := 0; i < n+1; i++ {
		pid := programID
		if i == n {
			pid = otherID
		}
		pseudonym := uuid.New()
		rows = append(rows, &database.ProgramEnrollment{
			ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
			ProgramID: pid, RecipientID: ptrUUID(), Status: model.ProgramEnrollmentStopped,
			AnonymizedID: &pseudonym,
		})
	}
	if err := db.CreateInBatches(rows, 200).Error; err != nil {
		t.Fatalf("enroll: %v", err)
	}
	writes := []int64{}
	if err := db.Callback().Update().After("gorm:update").Register("test:count_clear", func(tx *gorm.DB) {
		if tx.Statement.Table == database.PROGRAM_ENROLLMENT_TABLE {
			writes = append(writes, tx.Statement.RowsAffected)
		}
	}); err != nil {
		t.Fatalf("callback: %v", err)
	}
	if err := r.ClearEnrollmentPseudonyms(ctx, programID, false); err != nil {
		t.Fatalf("clear: %v", err)
	}
	_ = db.Callback().Update().Remove("test:count_clear")
	if len(writes) != 3 {
		t.Fatalf("writes = %v, want 3 chunks", writes)
	}
	for _, w := range writes {
		if w > ProgramWriteChunk {
			t.Fatalf("a write changed %d rows, more than %d", w, ProgramWriteChunk)
		}
	}
	var left, kept int64
	db.Model(&database.ProgramEnrollment{}).Where("program_id = ? AND anonymized_id IS NOT NULL", programID).Count(&left)
	db.Model(&database.ProgramEnrollment{}).Where("program_id = ? AND anonymized_id IS NOT NULL", otherID).Count(&kept)
	if left != 0 || kept != 1 {
		t.Fatalf("left %d pseudonyms, kept %d of the other program", left, kept)
	}
	// a second run finds nothing and is fine
	if err := r.ClearEnrollmentPseudonyms(ctx, programID, false); err != nil {
		t.Fatalf("clear again: %v", err)
	}
}

// TestGetDueEnrollmentsSkipsStoppedPrograms checks that due rows of paused,
// closed and ended programs do not fill the batch, so they do not take the
// places of other programs, while a program that ends later is read
func TestGetDueEnrollmentsSkipsStoppedPrograms(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	now := time.Now()
	cases := []struct {
		name   string
		column string
		value  any
		due    bool
	}{
		{"running", "", nil, true},
		{"paused", "paused_at", now, false},
		{"closed", "closed_at", now, false},
		{"ended", "end_at", now.Add(-time.Minute).UTC(), false},
		{"ends later", "end_at", now.Add(time.Hour).UTC(), true},
	}
	want := map[uuid.UUID]string{}
	for _, c := range cases {
		p := createProgram(t, db, c.name, nil)
		if c.column != "" {
			db.Model(&database.Program{}).Where("id = ?", p).Update(c.column, c.value)
		}
		if c.due {
			want[*p] = c.name
		}
		enroll(t, db, p, now.Add(-time.Hour), nil)
	}
	due, err := r.GetDueEnrollments(ctx, now, 10)
	if err != nil {
		t.Fatalf("due: %v", err)
	}
	got := map[uuid.UUID]bool{}
	for _, e := range due {
		got[*e.ProgramID] = true
	}
	if len(due) != len(want) || len(got) != len(want) {
		t.Fatalf("due rows = %d, want one of each of %v", len(due), want)
	}
	for id, name := range want {
		if !got[id] {
			t.Fatalf("the %s program is missing from the due rows", name)
		}
	}
}

// enroll stores an active enrollment of a new person of the program, due at
// due, and returns the person
func enroll(t *testing.T, db *gorm.DB, programID *uuid.UUID, due time.Time, missingSince *time.Time) *uuid.UUID {
	t.Helper()
	recipientID := ptrUUID()
	d := due.UTC()
	e := &database.ProgramEnrollment{
		ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
		ProgramID: programID, RecipientID: recipientID, NextDueAt: &d, Status: "active",
		MissingSince: missingSince,
	}
	if err := db.Create(e).Error; err != nil {
		t.Fatalf("enroll: %v", err)
	}
	return recipientID
}

// TestGetDueEnrollmentsSkipsDraftScheduledAndMissing checks that drafts,
// programs with a start in the future and people missing from the groups are
// not advanced
func TestGetDueEnrollmentsSkipsDraftScheduledAndMissing(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	running := createProgram(t, db, "running", nil)
	draft := createProgram(t, db, "draft", nil)
	scheduled := createProgram(t, db, "scheduled", nil)
	now := time.Now()
	db.Model(&database.Program{}).Where("id = ?", draft).Update("start_at", nil)
	db.Model(&database.Program{}).Where("id = ?", scheduled).Update("start_at", now.Add(time.Hour).UTC())
	past := now.Add(-time.Hour)
	wanted := enroll(t, db, running, past, nil)
	missing := now.Add(-time.Minute).UTC()
	enroll(t, db, running, past, &missing)
	enroll(t, db, draft, past, nil)
	enroll(t, db, scheduled, past, nil)

	due, err := r.GetDueEnrollments(ctx, now, 10)
	if err != nil {
		t.Fatalf("due: %v", err)
	}
	if len(due) != 1 || *due[0].RecipientID != *wanted {
		t.Fatalf("due rows = %d, want only the present person of the running program", len(due))
	}
	active, err := r.GetActivePrograms(ctx, now)
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	if len(active) != 1 || active[0].ID.MustGet() != *running {
		t.Fatalf("active programs = %d, want only the running one", len(active))
	}
}

// TestBatchedDeleteConcurrentDelete checks a batched delete removes every
// matching row when another writer deletes rows of the batch while the
// delete waits for them: the short batch does not end the loop
func TestBatchedDeleteConcurrentDelete(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, eventID := ptrUUID(), ptrUUID()
	addEvents(t, db, camp, eventID, 20)
	victims := everySecond(t, db, &database.CampaignEvent{}, "campaign_id", camp)
	byCampaign := clause.Eq{Column: clause.Column{Name: "campaign_id"}, Value: camp}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Where("id IN ?", victims).Delete(&database.CampaignEvent{}).Error
	}, func() error {
		return deleteInBatches(ctx, db, &database.CampaignEvent{}, byCampaign, 10)
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if left := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", camp); left != 0 {
		t.Fatalf("%d events left", left)
	}
}

// addEnrollments stores n active enrollments of a program with a pseudonym
// and a send time each and returns their ids in the order they were added
func addEnrollments(t *testing.T, db *gorm.DB, programID *uuid.UUID, n int) []*uuid.UUID {
	t.Helper()
	rows := make([]*database.ProgramEnrollment, 0, n)
	ids := make([]*uuid.UUID, 0, n)
	due := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	for i := 0; i < n; i++ {
		id := ptrUUID()
		ids = append(ids, id)
		rows = append(rows, &database.ProgramEnrollment{
			ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
			ProgramID: programID, RecipientID: ptrUUID(), Status: model.ProgramEnrollmentActive,
			AnonymizedID: ptrUUID(), NextDueAt: &due, LastSendAt: &due,
		})
	}
	if err := db.CreateInBatches(rows, 500).Error; err != nil {
		t.Fatalf("add enrollments: %v", err)
	}
	return ids
}

// TestClearEnrollmentPseudonymsConcurrentDelete checks the anonymization of
// a closed anonymous program clears every pseudonym and send time when
// enrollments of the first batch are deleted while the write waits for them
func TestClearEnrollmentPseudonymsConcurrentDelete(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	addEnrollments(t, db, programID, 1000)
	victims := everySecond(t, db, &database.ProgramEnrollment{}, "program_id", programID)
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Where("id IN ?", victims).Delete(&database.ProgramEnrollment{}).Error
	}, func() error {
		return r.ClearEnrollmentPseudonyms(ctx, programID, true)
	})
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	var left int64
	if err := db.Model(&database.ProgramEnrollment{}).
		Where("program_id = ? AND (anonymized_id IS NOT NULL OR next_due_at IS NOT NULL OR last_send_at IS NOT NULL)", programID).
		Count(&left).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if left != 0 {
		t.Fatalf("%d enrollments still hold a pseudonym or a send time", left)
	}
}
