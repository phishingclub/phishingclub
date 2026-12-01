package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
)

// TestProgramReportWaitsForAnonymize checks the automated report of a
// program is not sent while an Anonymize All of it runs and goes out once the
// run finished
func TestProgramReportWaitsForAnonymize(t *testing.T) {
	f := newAnonymizeFixture(t)
	session := authorizedSession(t)
	if err := f.db.AutoMigrate(&database.Option{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	optionID := uuid.New()
	f.create(&database.Option{ID: &optionID, Key: data.OptionKeyReportPDFEnabled, Value: "true"})
	f.svc.OptionService = &Option{Common: f.svc.Common, OptionRepository: &repository.Option{DB: f.db}}
	f.setProgram(f.programID, map[string]any{
		"report_enabled": true,
		"start_at":       time.Now().UTC().AddDate(0, -4, 0),
		"started_at":     time.Now().UTC().AddDate(0, -4, 0),
	})
	if err := f.svc.closeWait(f.ctx, session, &f.programID); err != nil {
		t.Fatalf("close: %v", err)
	}
	// the report is not set up, so a try fails and waits to retry
	tried := func() bool {
		f.svc.reports.mu.Lock()
		defer f.svc.reports.mu.Unlock()
		_, ok := f.svc.reports.retryAt[f.programID]
		return ok
	}
	f.linkAll()
	f.begin()
	f.svc.sendDueReports(f.ctx, session, time.Now())
	if tried() {
		t.Fatal("a report must wait while the program is being anonymized")
	}
	if err := f.svc.anonymizeWait(f.ctx, session, &f.programID); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	f.svc.sendDueReports(f.ctx, session, time.Now())
	if !tried() {
		t.Fatal("the report must be tried once the run finished")
	}
}

// TestSendProgramReportFailuresAudited checks a report that is not set up and
// an anonymous report that is not whole months each write a failed event,
// once per period
func TestSendProgramReportFailuresAudited(t *testing.T) {
	p := newProgramServiceTest(t)
	buf := p.withAuditBuffer()
	session := authorizedSession(t)
	now := time.Now()
	from := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

	notSetUp := p.loadProgram(p.program(model.ProgramLoopComplete))
	for i := 0; i < 2; i++ {
		if err := p.svc.sendProgramReport(p.ctx, session, notSetUp, from, to, now); err == nil {
			t.Fatal("expected the report to fail without delivery set up")
		}
	}
	anonID := p.program(model.ProgramLoopComplete)
	p.setProgram(anonID, map[string]any{"is_anonymous": true})
	anon := p.loadProgram(anonID)
	if err := p.svc.sendProgramReport(p.ctx, session, anon, from.Add(24*time.Hour), to, now); err == nil {
		t.Fatal("expected a part month anonymous report to be refused")
	}

	ev := auditEventsNamed(t, buf.String(), "Program.SendReport")
	if len(ev) != 2 {
		t.Fatalf("expected one failed event per program and period, got %d: %v", len(ev), ev)
	}
	first := eventDetails(t, ev[0])
	if ev[0]["result"] != "failed" || first["id"] != notSetUp.ID.MustGet().String() || first["reason"] != "notSetUp" {
		t.Fatalf("not set up event: %v", ev[0])
	}
	second := eventDetails(t, ev[1])
	if ev[1]["result"] != "failed" || second["id"] != anonID.String() || second["errorClass"] != "validation" {
		t.Fatalf("whole month event: %v", ev[1])
	}
}
