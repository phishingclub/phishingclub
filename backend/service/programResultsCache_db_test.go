package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
)

// resultsFixture is a started program with one step campaign
type resultsFixture struct {
	*programTest
	programID  uuid.UUID
	campaignID uuid.UUID
}

func newResultsFixture(p *programTest) *resultsFixture {
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	return &resultsFixture{programTest: p, programID: programID, campaignID: p.stepCampaign(programID, stepID, 0)}
}

// sentTo adds a sent message to a new recipient, sent at the given time
func (f *resultsFixture) sentTo(at time.Time) uuid.UUID {
	f.t.Helper()
	rid := f.recipient(uuid.NewString() + "@example.com")
	id := f.send(f.campaignID, rid, true)
	if err := f.db.Model(&database.CampaignRecipient{}).Where("id = ?", id).Update("sent_at", at.UTC()).Error; err != nil {
		f.t.Fatalf("set sent_at: %v", err)
	}
	return rid
}

func (f *resultsFixture) event(recipientID uuid.UUID, name string) {
	f.t.Helper()
	if cache.EventIDByName[name] == nil {
		id := uuid.New()
		cache.EventIDByName[name] = &id
	}
	now := time.Now().UTC()
	id := uuid.New()
	f.create(&database.CampaignEvent{
		ID: &id, CreatedAt: &now, UpdatedAt: &now,
		CampaignID: &f.campaignID, RecipientID: &recipientID, EventID: cache.EventIDByName[name],
	})
}

func (f *resultsFixture) results(now time.Time) *ProgramResults {
	f.t.Helper()
	r, err := f.svc.programResults(f.ctx, nil, f.loadProgram(f.programID), now, nil, nil)
	if err != nil {
		f.t.Fatalf("results: %v", err)
	}
	return r
}

// TestProgramResultsCacheNamed checks that a named program result is reused
// until an event or a newer send is added on its campaigns or the program is
// invalidated, and that a caller can not change the cached copy
func TestProgramResultsCacheNamed(t *testing.T) {
	f := newResultsFixture(newProgramServiceTest(t))
	now := time.Now()
	rid := f.sentTo(now.Add(-time.Hour))
	if got := f.results(now).Summary.SentTotal; got != 1 {
		t.Fatalf("sent total %d, want 1", got)
	}
	// a send that is not newer than the newest send, without an event, is not
	// seen while the result is cached
	f.sentTo(now.Add(-time.Hour))
	first := f.results(now)
	if first.Summary.SentTotal != 1 {
		t.Fatalf("cached sent total %d, want 1", first.Summary.SentTotal)
	}
	first.Summary.SentTotal = 99
	first.Months[0].Name = "changed"
	if again := f.results(now); again.Summary.SentTotal != 1 || again.Months[0].Name == "changed" {
		t.Fatal("a caller changed the cached result")
	}
	// a quick result is computed again right after a new event
	f.event(rid, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	r := f.results(now.Add(time.Second))
	if r.Summary.SentTotal != 2 || r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 1 {
		t.Fatalf("after event: sent %d clicked %v", r.Summary.SentTotal, r.Summary.ClickedLink)
	}
	// a newer send is seen without any event
	f.sentTo(now)
	if got := f.results(now.Add(2 * time.Second)).Summary.SentTotal; got != 3 {
		t.Fatalf("after a new send sent total %d, want 3", got)
	}
	// an invalidation drops the result
	f.sentTo(now.Add(-time.Hour))
	f.svc.invalidateResults(&f.programID)
	if got := f.results(now).Summary.SentTotal; got != 4 {
		t.Fatalf("after invalidate sent total %d, want 4", got)
	}
	// the result is computed again once it is too old
	f.sentTo(now.Add(-time.Hour))
	if got := f.results(now.Add(programResultsNamedMaxAge + time.Second)).Summary.SentTotal; got != 5 {
		t.Fatalf("after max age sent total %d, want 5", got)
	}
}

// TestProgramResultsCacheSlowMinAge checks that a result that was slow to
// compute is kept for the minimum age even when new events and sends arrive
func TestProgramResultsCacheSlowMinAge(t *testing.T) {
	f := newResultsFixture(newProgramServiceTest(t))
	now := time.Now()
	rid := f.sentTo(now.Add(-time.Hour))
	if got := f.results(now).Summary.SentTotal; got != 1 {
		t.Fatalf("sent total %d, want 1", got)
	}
	// mark the cached computation as slow
	f.svc.resultsCache.mu.Lock()
	for _, e := range f.svc.resultsCache.entries {
		e.took = programResultsSlowCompute + time.Second
	}
	f.svc.resultsCache.mu.Unlock()
	f.event(rid, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	f.sentTo(now)
	if got := f.results(now.Add(time.Second)).Summary.SentTotal; got != 1 {
		t.Fatalf("within the minimum age sent total %d, want 1", got)
	}
	r := f.results(now.Add(programResultsNamedMinAge))
	if r.Summary.SentTotal != 2 || r.Summary.ClickedLink == nil || *r.Summary.ClickedLink != 1 {
		t.Fatalf("after the minimum age: sent %d clicked %v", r.Summary.SentTotal, r.Summary.ClickedLink)
	}
}

// TestProgramResultsCacheAnonymousDay checks that an anonymous program result
// holds for the day and is computed again on the next day
func TestProgramResultsCacheAnonymousDay(t *testing.T) {
	f := newResultsFixture(newProgramServiceTest(t))
	if err := f.db.Model(&database.Program{}).Where("id = ?", f.programID).Update("is_anonymous", true).Error; err != nil {
		t.Fatalf("set anonymous: %v", err)
	}
	day := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	old := day.AddDate(0, 0, -10)
	for i := 0; i < 6; i++ {
		f.sentTo(old)
	}
	if got := f.results(day).Summary.SentTotal; got != 6 {
		t.Fatalf("sent total %d, want 6", got)
	}
	// a send and an event later the same day do not change the day's result
	rid := f.sentTo(old)
	f.event(rid, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	if got := f.results(day.Add(5 * time.Hour)).Summary.SentTotal; got != 6 {
		t.Fatalf("same day sent total %d, want 6", got)
	}
	// the next day counts again
	if got := f.results(day.AddDate(0, 0, 1)).Summary.SentTotal; got != 7 {
		t.Fatalf("next day sent total %d, want 7", got)
	}
}

// TestProgramResultsCacheIsolation checks that programs and periods never
// share a cached result
func TestProgramResultsCacheIsolation(t *testing.T) {
	p := newProgramServiceTest(t)
	a := newResultsFixture(p)
	b := newResultsFixture(p)
	now := time.Now()
	a.sentTo(now.Add(-time.Hour))
	for i := 0; i < 3; i++ {
		b.sentTo(now.Add(-48 * time.Hour))
	}
	if got := a.results(now).Summary.SentTotal; got != 1 {
		t.Fatalf("program a sent %d, want 1", got)
	}
	if got := b.results(now).Summary.SentTotal; got != 3 {
		t.Fatalf("program b sent %d, want 3", got)
	}
	from := now.Add(-24 * time.Hour)
	r, err := p.svc.programResults(p.ctx, nil, p.loadProgram(b.programID), now, &from, nil)
	if err != nil {
		t.Fatalf("period: %v", err)
	}
	if r.Summary.SentTotal != 0 {
		t.Fatalf("period sent %d, want 0", r.Summary.SentTotal)
	}
	if got := b.results(now).Summary.SentTotal; got != 3 {
		t.Fatalf("program b after period sent %d, want 3", got)
	}
}

// TestProgramResultsNoSendsInDatabase checks results are read again while no
// send in the whole database has a sent time, the empty sent mark sets no
// lower bound, and the first send after it is seen
func TestProgramResultsNoSendsInDatabase(t *testing.T) {
	f := newResultsFixture(newProgramServiceTest(t))
	now := time.Now()
	mark, err := f.svc.ProgramRepository.LatestSentAt(f.ctx)
	if err != nil || mark != "" {
		t.Fatalf("sent mark %q %v, want empty", mark, err)
	}
	for i := 0; i < 2; i++ {
		if got := f.results(now.Add(time.Duration(i) * time.Second)).Summary.SentTotal; got != 0 {
			t.Fatalf("read %d: sent total %d, want 0", i, got)
		}
	}
	has, err := f.svc.ProgramRepository.HasProgramSendsAfter(f.ctx, &f.programID, "")
	if err != nil || has {
		t.Fatalf("sends after the empty mark: %v %v", has, err)
	}
	f.sentTo(now.Add(-time.Hour))
	has, err = f.svc.ProgramRepository.HasProgramSendsAfter(f.ctx, &f.programID, "")
	if err != nil || !has {
		t.Fatalf("send after the empty mark not found: %v %v", has, err)
	}
	rows := 0
	if err := f.svc.ProgramRepository.EachSentRowAfter(f.ctx, &f.programID, "", func(*repository.ProgramSendRow) error {
		rows++
		return nil
	}); err != nil || rows != 1 {
		t.Fatalf("rows after the empty mark %d %v, want 1", rows, err)
	}
	if got := f.results(now.Add(2 * time.Second)).Summary.SentTotal; got != 1 {
		t.Fatalf("after the first send sent total %d, want 1", got)
	}
}

// resultsEntries returns the cached result entries of the fixture program
func (f *resultsFixture) resultsEntries() []*programResultsEntry {
	f.svc.resultsCache.mu.Lock()
	defer f.svc.resultsCache.mu.Unlock()
	out := []*programResultsEntry{}
	for k, e := range f.svc.resultsCache.entries {
		if k.program == f.programID {
			out = append(out, e)
		}
	}
	return out
}

// TestProgramResultsEntryNamesFacts checks a cached result names the facts it
// was computed from instead of holding them, so facts the cache drops are
// freed, and that a result computed from facts read again is not reused
func TestProgramResultsEntryNamesFacts(t *testing.T) {
	f := newResultsFixture(newProgramServiceTest(t))
	now := time.Now()
	f.sentTo(now.Add(-time.Hour))
	f.results(now)
	kept := f.keptFacts()
	entries := f.resultsEntries()
	if kept == nil || len(entries) != 1 || entries[0].factsLoad != kept.load || kept.load == 0 {
		t.Fatalf("the entry must name the kept facts, entries %d", len(entries))
	}
	// the facts are pushed out of the cache, as by other programs
	f.svc.resultsCache.mu.Lock()
	delete(f.svc.resultsCache.facts, f.programID)
	f.svc.resultsCache.mu.Unlock()
	if got := f.results(now.Add(time.Second)).Summary.SentTotal; got != 1 {
		t.Fatalf("sent total %d, want 1", got)
	}
	again := f.keptFacts()
	if again == nil || again.load == kept.load {
		t.Fatal("the facts must be read again with a new load number")
	}
	entries = f.resultsEntries()
	if len(entries) != 1 || entries[0].factsLoad != again.load {
		t.Fatal("the result must be computed again from the facts read again")
	}
}

// TestProgramFactsBackgroundNotKept checks facts read for background work
// are not kept, and that using kept facts from background work does not
// count as a use
func TestProgramFactsBackgroundNotKept(t *testing.T) {
	c := &programResultsCache{}
	now := time.Now()
	st := newProgramFactsStore(uuid.New(), false)
	c.keepFacts(st, now, true)
	if _, ok := c.facts[st.program]; ok {
		t.Fatal("facts read for background work must not be kept")
	}
	c.keepFacts(st, now, false)
	c.keepFacts(st, now.Add(time.Hour), true)
	if c.facts[st.program] != st || !st.used.Equal(now) {
		t.Fatal("background work must keep kept facts without counting a use")
	}

	f := newResultsFixture(newProgramServiceTest(t))
	f.sentTo(now.Add(-time.Hour))
	ctx := withProgramFactsBackground(f.ctx)
	r, err := f.svc.programResults(ctx, nil, f.loadProgram(f.programID), now, nil, nil)
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	if r.Summary.SentTotal != 1 {
		t.Fatalf("sent total %d, want 1", r.Summary.SentTotal)
	}
	if f.keptFacts() != nil {
		t.Fatal("the background report run must not keep the facts it read")
	}
}
