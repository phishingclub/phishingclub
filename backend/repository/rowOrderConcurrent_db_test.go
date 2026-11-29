package repository

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The tests in this file run a batched write while another transaction holds
// a row of its first batch, the way a second writer does on postgres, where
// writers do not wait for each other as on sqlite. They are postgres only.

// waitForLockWaiters waits until n sessions of the test database wait for a
// lock
func waitForLockWaiters(t *testing.T, db *gorm.DB, n int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := db.Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting).Error; err != nil {
			t.Fatalf("lock waiters: %v", err)
		}
		if waiting >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no %d sessions came to wait for a lock", n)
}

// whileHeld begins a transaction, runs hold in it, starts write, waits until
// write waits for the rows hold locked, commits and returns the error of
// write
func whileHeld(t *testing.T, db *gorm.DB, hold func(tx *gorm.DB) error, write func() error) error {
	t.Helper()
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin: %v", tx.Error)
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()
	if err := hold(tx); err != nil {
		t.Fatalf("hold: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	waitForLockWaiters(t, db, 1)
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit: %v", err)
	}
	committed = true
	select {
	case err := <-done:
		return err
	case <-time.After(60 * time.Second):
		t.Fatal("the write did not end")
		return nil
	}
}

// everySecond returns every second id of the rows of the table that match
// the column, in the order they are stored. Whatever order a batch finds the
// rows in, about half of a batch is among them.
func everySecond(t *testing.T, db *gorm.DB, table any, column string, value any) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	if err := db.Model(table).
		Where(clause.Eq{Column: clause.Column{Name: column}, Value: value}).
		Order("ctid").Pluck("id", &ids).Error; err != nil {
		t.Fatalf("ids: %v", err)
	}
	out := make([]uuid.UUID, 0, len(ids)/2)
	for i := 0; i < len(ids); i += 2 {
		out = append(out, ids[i])
	}
	return out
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

// TestStopEnrollmentsKeepsConcurrentCompletion checks a program close that
// stops the active enrollments leaves the enrollments the scheduler completed
// while the close waited for them as completed, and stops every other one
func TestStopEnrollmentsKeepsConcurrentCompletion(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	addEnrollments(t, db, programID, 20)
	done := everySecond(t, db, &database.ProgramEnrollment{}, "program_id", programID)
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Model(&database.ProgramEnrollment{}).Where("id IN ?", done).
			Updates(map[string]any{"status": model.ProgramEnrollmentCompleted, "completed_at": utils.NowRFC3339UTC()}).Error
	}, func() error {
		return r.StopEnrollments(ctx, programID)
	})
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	var completed int64
	if err := db.Model(&database.ProgramEnrollment{}).
		Where("id IN ? AND status = ?", done, model.ProgramEnrollmentCompleted).Count(&completed).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if completed != int64(len(done)) {
		t.Fatalf("%d of %d completed enrollments are still completed", completed, len(done))
	}
	var active int64
	if err := db.Model(&database.ProgramEnrollment{}).
		Where("program_id = ? AND status = ?", programID, model.ProgramEnrollmentActive).Count(&active).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if active != 0 {
		t.Fatalf("%d enrollments still active", active)
	}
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

// TestCancelAllUnsentSkipsConcurrentClaim checks a program close that
// cancels the unsent sends does not cancel the sends the sender took while
// the cancel waited for them, so no row ends both sent and cancelled, and
// still cancels every other one
func TestCancelAllUnsentSkipsConcurrentClaim(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	programID := createProgram(t, db, "p", nil)
	camp := addProgramCampaign(t, db, programID)
	addSends(t, db, camp, 1200)
	taken := everySecond(t, db, &database.CampaignRecipient{}, "campaign_id", camp)
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		now := utils.NowRFC3339UTC()
		return tx.Model(&database.CampaignRecipient{}).Where("id IN ?", taken).
			Updates(map[string]any{"last_attempt_at": now, "sent_at": now}).Error
	}, func() error {
		return r.CancelAllUnsent(ctx, programID)
	})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var both int64
	if err := db.Model(&database.CampaignRecipient{}).
		Where("sent_at IS NOT NULL AND cancelled_at IS NOT NULL").Count(&both).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if both != 0 {
		t.Fatalf("%d sends are both sent and cancelled", both)
	}
	var open int64
	if err := db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND sent_at IS NULL AND cancelled_at IS NULL", camp).Count(&open).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if open != 0 {
		t.Fatalf("%d unsent sends not cancelled", open)
	}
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

// TestEventMarkLockTimeout checks a mark read that waits on an open event
// insert gives up after the lock timeout with the mark read before, that the
// reads which come meanwhile share one wait, and that the next read after the
// commit sees the event
func TestEventMarkLockTimeout(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	r := &Program{DB: db}
	camp, eventID := ptrUUID(), ptrUUID()
	addEvents(t, db, camp, eventID, 3)
	before, err := r.LatestCampaignEventRowID(ctx)
	if err != nil || before <= 0 {
		t.Fatalf("first mark %d: %v", before, err)
	}

	tx := db.Begin()
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()
	if err := tx.Create(&database.CampaignEvent{
		ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
		CampaignID: camp, RecipientID: ptrUUID(), EventID: eventID,
	}).Error; err != nil {
		t.Fatalf("open insert: %v", err)
	}

	const readers = 4
	marks := make([]int64, readers)
	errs := make([]error, readers)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			marks[i], errs[i] = r.LatestCampaignEventRowID(ctx)
		}(i)
	}
	waitForLockWaiters(t, db, 1)
	time.Sleep(300 * time.Millisecond)
	var waiting int
	if err := db.Raw(`SELECT count(*) FROM pg_locks l JOIN pg_database d ON d.oid = l.database
		WHERE d.datname = current_database() AND l.locktype = 'advisory' AND NOT l.granted`).Scan(&waiting).Error; err != nil {
		t.Fatalf("advisory waiters: %v", err)
	}
	if waiting != 1 {
		t.Fatalf("%d mark reads wait for the lock, want one shared read", waiting)
	}
	wg.Wait()
	took := time.Since(start)
	for i := 0; i < readers; i++ {
		if errs[i] != nil {
			t.Fatalf("read %d: %v", i, errs[i])
		}
		if marks[i] != before {
			t.Fatalf("read %d gave %d, want the mark read before %d", i, marks[i], before)
		}
	}
	if took > 6*time.Second {
		t.Fatalf("the reads took %v, the lock timeout must end them", took)
	}

	// an event insert does not wait behind a read that gave up
	if err := db.Create(&database.CampaignEvent{
		ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
		CampaignID: camp, RecipientID: ptrUUID(), EventID: eventID,
	}).Error; err != nil {
		t.Fatalf("insert after the timeout: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit: %v", err)
	}
	committed = true
	after, err := r.LatestCampaignEventRowID(ctx)
	if err != nil {
		t.Fatalf("mark after commit: %v", err)
	}
	var max int64
	if err := db.Raw("SELECT MAX(seq) FROM campaign_events").Scan(&max).Error; err != nil {
		t.Fatalf("max: %v", err)
	}
	if after != max {
		t.Fatalf("mark after commit %d, want %d", after, max)
	}

	// a repository bound to a transaction may not read the mark
	err = db.Transaction(func(tx *gorm.DB) error {
		_, err := (&Program{DB: tx}).LatestCampaignEventRowID(ctx)
		return err
	})
	if err == nil {
		t.Fatal("a mark read inside a transaction must be refused")
	}
}

// TestPacedWalkIndexes checks on postgres the paced anonymize walks read an
// index in walk order from the cursor on: the events by campaign, event and
// seq, the unlinked sends with a code by campaign and id, so no chunk reads
// the rest of the campaign again
func TestPacedWalkIndexes(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	if err := (database.CampaignRecipient{}).Migrate(db); err != nil {
		t.Fatalf("migrate sends: %v", err)
	}
	camp, eventID := ptrUUID(), ptrUUID()
	addEvents(t, db, camp, eventID, 50)
	addSends(t, db, camp, 50)
	plan := func(query string, args ...any) string {
		t.Helper()
		var lines []string
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
				return err
			}
			if err := tx.Exec("SET LOCAL enable_sort = off").Error; err != nil {
				return err
			}
			return tx.Raw("EXPLAIN "+query, args...).Scan(&lines).Error
		})
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	events := plan(`SELECT seq AS row_id, event_id FROM campaign_events
		WHERE campaign_id = ? AND (event_id, seq) > (?, ?)
		ORDER BY event_id, seq LIMIT 500`, camp, eventID.String(), 7)
	if !strings.Contains(events, "idx_campaign_events_campaign_event_seq") || strings.Contains(events, "Sort") {
		t.Fatalf("the event walk does not read idx_campaign_events_campaign_event_seq in order:\n%s", events)
	}
	sends := plan(`SELECT id FROM campaign_recipients
		WHERE campaign_id = ? AND (recipient_id IS NULL AND (lure_code IS NOT NULL OR message_id IS NOT NULL)) AND id > ?
		ORDER BY id LIMIT 500`, camp, uuid.Nil)
	if !strings.Contains(sends, "idx_campaign_recipients_unlinked_code") || strings.Contains(sends, "Sort") {
		t.Fatalf("the unlinked send walk does not read idx_campaign_recipients_unlinked_code in order:\n%s", sends)
	}
}
