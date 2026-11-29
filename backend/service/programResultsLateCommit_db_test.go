package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
)

// TestProgramFactsLateCommitCountedOnce proves the facts refresh on postgres
// never skips an event whose transaction commits after one with a higher
// seq. Transaction A adds a click and stays open, so it holds the lower seq;
// transaction B adds a click with a higher seq and commits. A refresh then
// reads the mark: it waits for A, so the mark never passes the open seq. Once
// A commits both clicks are counted, exactly once, also by later refreshes
// and the recheck. sqlite has one writer, an open insert there blocks every
// other insert, so the case does not exist.
func TestProgramFactsLateCommitCountedOnce(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	f := newResultsFixture(newProgramServiceTest(t))
	now := time.Now()
	first := f.sentTo(now.Add(-time.Hour))
	second := f.sentTo(now.Add(-time.Hour))
	if r := f.results(now); r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 0 {
		t.Fatalf("no click yet: %+v", r.Summary)
	}
	if f.keptFacts() == nil {
		t.Fatal("the facts must be kept")
	}
	visit := eventIDFor(data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)

	txA := f.db.Begin()
	committed := false
	defer func() {
		if !committed {
			txA.Rollback()
		}
	}()
	idA, created := uuid.New(), time.Now().UTC()
	if err := txA.Create(&database.CampaignEvent{
		ID: &idA, CreatedAt: &created, UpdatedAt: &created,
		CampaignID: &f.campaignID, RecipientID: &first, EventID: &visit,
	}).Error; err != nil {
		t.Fatalf("insert A: %v", err)
	}
	var seqA int64
	if err := txA.Raw("SELECT seq FROM campaign_events WHERE id = ?", idA).Scan(&seqA).Error; err != nil {
		t.Fatalf("seq A: %v", err)
	}
	f.event(second, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	var seqB int64
	if err := f.db.Raw("SELECT MAX(seq) FROM campaign_events").Scan(&seqB).Error; err != nil {
		t.Fatalf("seq B: %v", err)
	}
	if seqB <= seqA {
		t.Fatalf("B must hold the higher seq: A %d B %d", seqA, seqB)
	}

	// the refresh sees B and reads the mark, which waits for A
	type outcome struct {
		r   *ProgramResults
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		r, err := f.svc.programResults(f.ctx, nil, f.loadProgram(f.programID), now.Add(time.Second), nil, nil)
		done <- outcome{r, err}
	}()
	select {
	case o := <-done:
		t.Fatalf("the refresh must wait for the open insert, it returned %+v %v", o.r, o.err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := txA.Commit().Error; err != nil {
		t.Fatalf("commit A: %v", err)
	}
	committed = true
	var o outcome
	select {
	case o = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the refresh did not end after A committed")
	}
	if o.err != nil {
		t.Fatalf("refresh: %v", o.err)
	}
	if o.r.Summary.ClickedLink == nil || *o.r.Summary.ClickedLink != 2 {
		t.Fatalf("both clicks must be counted: %+v", o.r.Summary)
	}

	// a refresh with nothing new and the recheck count each click once
	r := f.results(now.Add(2 * time.Second))
	if r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 2 {
		t.Fatalf("second refresh: %+v", r.Summary)
	}
	kept := f.keptFacts()
	if kept == nil || kept.eventMark < seqB || kept.eventsUpToMark != 2 {
		t.Fatalf("facts must be kept up to seq %d with 2 events", seqB)
	}
	later := now.Add(programResultsNamedMaxAge + 3*time.Second)
	r = f.results(later)
	if r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 2 {
		t.Fatalf("after the recheck: %+v", r.Summary)
	}
	if f.keptFacts() != kept {
		t.Fatal("facts that match the database must be kept by the recheck")
	}
	sameResults(t, "after a late commit", f.coldResults(later), r)
}

// TestProgramFactsMarkTimeoutLosesNothing checks a refresh whose mark read
// gives up on an insert held open past the lock timeout returns without
// waiting for it, and that once the insert commits a refresh counts both
// clicks exactly once, as the cold read does
func TestProgramFactsMarkTimeoutLosesNothing(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	f := newResultsFixture(newProgramServiceTest(t))
	now := time.Now()
	first := f.sentTo(now.Add(-time.Hour))
	second := f.sentTo(now.Add(-time.Hour))
	if r := f.results(now); r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 0 {
		t.Fatalf("no click yet: %+v", r.Summary)
	}
	visit := eventIDFor(data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)

	txA := f.db.Begin()
	committed := false
	defer func() {
		if !committed {
			txA.Rollback()
		}
	}()
	idA, created := uuid.New(), time.Now().UTC()
	if err := txA.Create(&database.CampaignEvent{
		ID: &idA, CreatedAt: &created, UpdatedAt: &created,
		CampaignID: &f.campaignID, RecipientID: &first, EventID: &visit,
	}).Error; err != nil {
		t.Fatalf("insert A: %v", err)
	}
	f.event(second, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)

	start := time.Now()
	r, err := f.svc.programResults(f.ctx, nil, f.loadProgram(f.programID), now.Add(time.Second), nil, nil)
	if err != nil {
		t.Fatalf("refresh while A is open: %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the refresh took %v, the lock timeout must end its wait", took)
	}
	if r.Summary.ClickedLink == nil || *r.Summary.ClickedLink > 1 {
		t.Fatalf("only the committed click can count yet: %+v", r.Summary)
	}

	if err := txA.Commit().Error; err != nil {
		t.Fatalf("commit A: %v", err)
	}
	committed = true
	// the refresh waited the lock timeout, which makes it a slow compute
	// whose result is kept for programResultsNamedMinAge
	after := now.Add(programResultsNamedMinAge + 2*time.Second)
	r = f.results(after)
	if r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 2 {
		t.Fatalf("both clicks must be counted after A commits: %+v", r.Summary)
	}
	r = f.results(after.Add(time.Second))
	if r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 2 {
		t.Fatalf("a further refresh: %+v", r.Summary)
	}
	later := after.Add(programResultsNamedMaxAge + 2*time.Second)
	r = f.results(later)
	sameResults(t, "after a mark timeout", f.coldResults(later), r)
}
