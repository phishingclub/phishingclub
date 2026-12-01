package service

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/vo"
)

// TestTemplateRenameRefreshesAnonymousResults checks the cached results of an
// anonymous program show a renamed template once the template service
// forgets them, without waiting for the day to change
func TestTemplateRenameRefreshesAnonymousResults(t *testing.T) {
	f := newAnonymizeFixture(t)
	f.setProgram(f.programID, map[string]any{"is_anonymous": true})
	var step database.ProgramStep
	if err := f.db.Where("program_id = ? AND position = 0", f.programID).First(&step).Error; err != nil {
		t.Fatalf("template: %v", err)
	}
	templateID := *step.CampaignTemplateID
	// the results name a campaign by the template it sent
	f.db.Model(&database.Campaign{}).Where("id = ?", f.campaigns[0]).Update("campaign_template_id", templateID)
	if before := f.resultsJSON(); strings.Contains(before, "Renamed lure") {
		t.Fatalf("the fixture must not hold the new name: %s", before)
	}
	f.db.Model(&database.CampaignTemplate{}).Where("id = ?", templateID).Update("name", "Renamed lure")
	if cached := f.resultsJSON(); strings.Contains(cached, "Renamed lure") {
		t.Fatal("the cached anonymous results are expected to be kept until told")
	}
	f.svc.ForgetTemplateResults(&templateID)
	if after := f.resultsJSON(); !strings.Contains(after, "Renamed lure") {
		t.Fatalf("the results must show the new name: %s", after)
	}
	// a template no program uses leaves the results cached
	other := uuid.New()
	f.svc.ForgetTemplateResults(&other)
	var nilProgram *Program
	nilProgram.ForgetTemplateResults(&templateID)
}

// TestProgramTemplateDeletedAfterClose checks a closed program keeps its
// results once a template it used is removed from it
func TestProgramTemplateDeletedAfterClose(t *testing.T) {
	p := newProgramWriteTest(t)
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopComplete)
	stepID := p.step(programID, 0, true)
	templateID := p.stepTemplate(stepID)
	campaignID := p.stepCampaign(programID, stepID, 0)
	p.db.Model(&database.Campaign{}).Where("id = ?", campaignID).Update("campaign_template_id", templateID)
	for i := 0; i < 6; i++ {
		p.send(campaignID, p.recipient("p"+string(rune('a'+i))+"@example.com"), true)
	}
	p.setProgram(programID, map[string]any{"closed_at": time.Now().UTC()})
	if names, _ := p.svc.ProgramRepository.GetNamesByCampaignTemplateID(p.ctx, &templateID); len(names) != 0 {
		t.Fatalf("a closed program must not block the delete: %v", names)
	}
	// the template delete removes the closed program's step, then the
	// template and the campaign link to it
	if err := p.svc.ProgramRepository.RemoveCampaignTemplateFromClosedPrograms(p.ctx, &templateID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	p.db.Model(&database.Campaign{}).Where("id = ?", campaignID).Update("campaign_template_id", nil)
	p.db.Where("id = ?", templateID).Delete(&database.CampaignTemplate{})

	results, err := p.svc.GetResults(p.ctx, session, &programID, "")
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	if *results.Summary.Sent != 6 || len(results.Templates) != 1 || results.Templates[0].Name != programDeletedTemplateName {
		t.Fatalf("results after the delete: %+v %+v", results.Summary, results.Templates)
	}
	if _, err := p.svc.GetRecipientsView(p.ctx, session, &programID, &vo.QueryArgs{}); err != nil {
		t.Fatalf("people after the delete: %v", err)
	}
}

// TestProgramResultsAfterAnonymousClose checks the results of an anonymous
// program stay after close, when its pseudonyms are gone
func TestProgramResultsAfterAnonymousClose(t *testing.T) {
	p := newProgramLifecycleTest(t)
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"is_anonymous": true})
	stepID := p.step(programID, 0, true)
	campaignID := p.stepCampaign(programID, stepID, 0)
	// two months back is always in a whole settled month
	sentAt := time.Now().UTC().AddDate(0, -2, 0)
	for i := 0; i < 6; i++ {
		rid := p.recipient(uuid.NewString() + "@example.com")
		e := p.enroll(programID, rid, 0)
		pseudonym := uuid.New()
		p.setEnrollment(e.ID, map[string]any{"anonymized_id": pseudonym})
		id := p.sendAt(campaignID, rid, sentAt, true)
		p.db.Model(&database.CampaignRecipient{}).Where("id = ?", id).
			Updates(map[string]any{"sent_at": sentAt, "anonymized_id": pseudonym})
	}
	open, err := p.svc.programResults(p.ctx, session, p.loadProgram(programID), time.Now(), nil, nil)
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	if open.Closed || open.Summary.Recipients != 6 || *open.Summary.Sent != 6 {
		t.Fatalf("expected 6 recipients sent to while open: %+v", open.Summary)
	}
	if err := p.svc.closeWait(p.ctx, session, &programID); err != nil {
		t.Fatalf("close: %v", err)
	}
	closed, err := p.svc.programResults(p.ctx, session, p.loadProgram(programID), time.Now(), nil, nil)
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	if !closed.Closed || *closed.Summary.Sent != 6 {
		t.Fatalf("a closed program keeps its results: closed=%v %+v", closed.Closed, closed.Summary)
	}
	if closed.Months[0].Sent == nil || *closed.Months[0].Sent != 6 {
		t.Fatalf("the results stay after close: %+v", closed.Months[0])
	}
}

// TestProgramAnonymousFunnelCountsSettledSends checks the anonymous results
// count the sends of every step of a program, by pseudonym, and leave out
// sends whose month has not settled
func TestProgramAnonymousFunnelCountsSettledSends(t *testing.T) {
	p := newProgramLifecycleTest(t)
	session := authorizedSession(t)
	programID := p.program(model.ProgramLoopComplete)
	p.setProgram(programID, map[string]any{"is_anonymous": true})
	step1 := p.step(programID, 0, true)
	step2 := p.step(programID, 1, true)
	campaign1 := p.stepCampaign(programID, step1, 0)
	campaign2 := p.stepCampaign(programID, step2, 0)
	settled := time.Now().UTC().AddDate(0, -2, 0)
	fresh := time.Now().UTC().Add(-time.Hour)
	addSend := func(campaignID, rid, pseudonym uuid.UUID, at time.Time) {
		id := p.sendAt(campaignID, rid, at, true)
		p.db.Model(&database.CampaignRecipient{}).Where("id = ?", id).
			Updates(map[string]any{"sent_at": at, "anonymized_id": pseudonym})
	}
	for i := 0; i < 6; i++ {
		rid := p.recipient(uuid.NewString() + "@example.com")
		pseudonym := uuid.New()
		addSend(campaign1, rid, pseudonym, settled)
		addSend(campaign2, rid, pseudonym, settled.Add(time.Hour))
	}
	// a person sent only an hour ago is not counted yet
	addSend(campaign1, p.recipient("fresh@example.com"), uuid.New(), fresh)

	results, err := p.svc.GetResults(p.ctx, session, &programID, "")
	if err != nil {
		t.Fatalf("results: %v", err)
	}
	if sum := results.Summary; *sum.Sent != 12 || sum.SentTotal != 12 {
		t.Fatalf("expected the 12 settled sends counted, got %+v", sum)
	}
}
