package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/database/dbengine"
	"github.com/phishingclub/phishingclub/ipdata"
	"github.com/phishingclub/phishingclub/middleware"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/proxy"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// pageFixture serves the phishing pages of sends on a temp SQLite database
type pageFixture struct {
	t          *testing.T
	db         *gorm.DB
	server     *Server
	now        time.Time
	domain     *database.Domain
	templateID uuid.UUID
}

// the page a send renders, with personal fields
const pageContent = `<p>Hi [{{.FirstName}}] [{{.LastName}}] [{{.Email}}] [{{.Position}}] [{{.Department}}]</p>`

func newPageFixture(t *testing.T) *pageFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dsn := filepath.Join(t.TempDir(), "page.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Identifier{},
		&database.Company{},
		&database.Domain{},
		&database.Page{},
		&database.Email{},
		&database.CampaignTemplate{},
		&database.ResourceTag{},
		&database.CampaignTemplateLanguage{},
		&database.Campaign{},
		&database.CampaignLanguageRoute{},
		&database.CampaignRecipient{},
		&database.CampaignEvent{},
		&database.CampaignWebhook{},
		&database.Recipient{},
		&database.Program{},
		&database.ProgramLanguageRoute{},
		&database.ProgramEnrollment{},
		&database.AllowDeny{},
		&database.Event{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, name := range []string{
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ,
		data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA,
		data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_DENY_PAGE_VISITED,
	} {
		if cache.EventIDByName[name] == nil {
			id := uuid.New()
			cache.EventIDByName[name] = &id
			cache.EventNameByID[id.String()] = name
		}
	}
	log := zap.NewNop().Sugar()
	repos := &Repositories{
		Identifier:        &repository.Identifier{DB: db},
		Campaign:          &repository.Campaign{DB: db},
		CampaignRecipient: &repository.CampaignRecipient{DB: db},
		CampaignTemplate:  &repository.CampaignTemplate{DB: db},
		Recipient:         &repository.Recipient{DB: db},
		Program:           &repository.Program{DB: db},
		Page:              &repository.Page{DB: db},
		Email:             &repository.Email{DB: db},
	}
	services := &Services{
		Template: &service.Template{Common: service.Common{Logger: log}},
		Campaign: &service.Campaign{
			Common:                      service.Common{Logger: log},
			CampaignRepository:          repos.Campaign,
			CampaignRecipientRepository: repos.CampaignRecipient,
			RecipientRepository:         repos.Recipient,
		},
	}
	f := &pageFixture{
		t:      t,
		db:     db,
		now:    time.Now().UTC(),
		domain: &database.Domain{Name: "phish.test"},
		server: &Server{db: db, logger: log, repositories: repos, services: services},
	}
	urlID, stateID, pageID, emailID, templateID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.create(&database.Identifier{ID: &urlID, Name: "id"})
	f.create(&database.Identifier{ID: &stateID, Name: "st"})
	f.create(&database.Page{ID: &pageID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "landing", Content: pageContent})
	f.create(&database.Email{
		ID: &emailID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "email", Content: "<p>mail</p>",
		MailFrom: "it@phish.test", Subject: "Hello", From: "IT <it@phish.test>",
	})
	f.create(&database.CampaignTemplate{
		ID: &templateID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "template", IsUsable: true,
		URLIdentifierID: &urlID, StateIdentifierID: &stateID, LandingPageID: &pageID, EmailID: &emailID,
	})
	f.templateID = templateID
	return f
}

func (f *pageFixture) create(row any) {
	f.t.Helper()
	if err := f.db.Create(row).Error; err != nil {
		f.t.Fatalf("create %T: %v", row, err)
	}
}

// program creates a started program
func (f *pageFixture) program(anonymous bool, closed bool) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	started := f.now.Add(-60 * 24 * time.Hour)
	row := &database.Program{
		ID: &id, CreatedAt: &started, UpdatedAt: &started, Name: "program " + id.String(),
		StartAt: &started, StartedAt: &started, IsAnonymous: anonymous,
	}
	if closed {
		row.ClosedAt = &f.now
	}
	f.create(row)
	return id
}

// campaign creates an open campaign of the template, hidden in programID
// when it is set, closed when closed is set
func (f *pageFixture) campaign(programID *uuid.UUID, anonymous bool, closed bool) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	row := &database.Campaign{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "campaign " + id.String(),
		CampaignTemplateID: &f.templateID, ProgramID: programID, IsAnonymous: anonymous,
	}
	if closed {
		at := f.now.Add(-time.Hour)
		row.ClosedAt = &at
	}
	f.create(row)
	return id
}

// send creates a send of the campaign to a new recipient, sent 20 days ago.
// linked keeps the person link, else only the pseudonym is left.
func (f *pageFixture) send(campaignID uuid.UUID, linked bool) (sendID, recipientID, pseudonym uuid.UUID) {
	f.t.Helper()
	recipientID, pseudonym, sendID = uuid.New(), uuid.New(), uuid.New()
	email := "alice." + recipientID.String()[:8] + "@example.com"
	f.create(&database.Recipient{
		ID: &recipientID, CreatedAt: &f.now, UpdatedAt: &f.now, Email: &email,
		FirstName: "Alice", LastName: "Smith", Position: "Clerk", Department: "Finance",
	})
	sentAt := f.now.Add(-20 * 24 * time.Hour)
	row := &database.CampaignRecipient{
		ID: &sendID, CreatedAt: &sentAt, UpdatedAt: &sentAt, SentAt: &sentAt,
		CampaignID: &campaignID, AnonymizedID: &pseudonym,
	}
	if linked {
		row.RecipientID = &recipientID
	}
	f.create(row)
	f.enroll(campaignID, recipientID, pseudonym)
	return sendID, recipientID, pseudonym
}

// enroll adds the enrollment of the recipient that carries the pseudonym in
// the program of the campaign, none for a campaign of no program
func (f *pageFixture) enroll(campaignID, recipientID, pseudonym uuid.UUID) {
	f.t.Helper()
	var campaign database.Campaign
	if err := f.db.Where("id = ?", campaignID).First(&campaign).Error; err != nil {
		f.t.Fatalf("load campaign: %v", err)
	}
	if campaign.ProgramID == nil {
		return
	}
	id := uuid.New()
	f.create(&database.ProgramEnrollment{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now,
		ProgramID: campaign.ProgramID, RecipientID: &recipientID,
		Status: "active", AnonymizedID: &pseudonym,
	})
}

// visit requests the landing page of a send, a POST submits a password
func (f *pageFixture) visit(method string, sendID uuid.UUID) (*httptest.ResponseRecorder, bool) {
	f.t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	var body *strings.Reader
	if method == http.MethodPost {
		body = strings.NewReader("password=hunter2-secret")
	} else {
		body = strings.NewReader("")
	}
	c.Request = httptest.NewRequest(method, "https://phish.test/login?id="+sendID.String(), body)
	if method == http.MethodPost {
		c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	c.Request.RemoteAddr = "192.0.2.10:40000"
	served, err := f.server.checkAndServePhishingPage(c, f.domain)
	if err != nil {
		f.t.Fatalf("serve: %v", err)
	}
	return w, served
}

func (f *pageFixture) events(campaignID uuid.UUID) []database.CampaignEvent {
	f.t.Helper()
	rows := []database.CampaignEvent{}
	if err := f.db.Where("campaign_id = ?", campaignID).Find(&rows).Error; err != nil {
		f.t.Fatalf("events: %v", err)
	}
	return rows
}

func eventsNamed(rows []database.CampaignEvent, name string) []database.CampaignEvent {
	out := []database.CampaignEvent{}
	for _, r := range rows {
		if r.EventID != nil && *r.EventID == *cache.EventIDByName[name] {
			out = append(out, r)
		}
	}
	return out
}

// TestAnonymousProgramOldLinkServes checks a send of an anonymous program that
// lost its person link after 14 days still serves its page, with every
// personal field empty, and records the click and the submit on its
// pseudonym only, with no identity and no submitted data
func TestAnonymousProgramOldLinkServes(t *testing.T) {
	f := newPageFixture(t)
	programID := f.program(true, false)
	campaignID := f.campaign(&programID, true, false)
	sendID, _, pseudonym := f.send(campaignID, false)

	w, served := f.visit(http.MethodGet, sendID)
	if !served || w.Code != http.StatusOK {
		t.Fatalf("the page must be served, got %v %d", served, w.Code)
	}
	if body := w.Body.String(); !strings.Contains(body, "Hi [] [] [] [] []") || strings.Contains(body, "Alice") || strings.Contains(body, "@example.com") {
		t.Fatalf("personal fields must render empty, got %q", body)
	}
	if w, served := f.visit(http.MethodPost, sendID); !served || w.Code != http.StatusOK {
		t.Fatalf("the submit must be served, got %v %d", served, w.Code)
	}
	rows := f.events(campaignID)
	for _, name := range []string{data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED, data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA, data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ} {
		if len(eventsNamed(rows, name)) == 0 {
			t.Fatalf("no %s event recorded", name)
		}
	}
	// the message read event is recorded once, deduplicated on the pseudonym
	if n := len(eventsNamed(rows, data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ)); n != 1 {
		t.Fatalf("message read recorded %d times, want 1", n)
	}
	for _, r := range rows {
		if r.RecipientID != nil || r.AnonymizedID == nil || *r.AnonymizedID != pseudonym {
			t.Fatalf("an event must carry the pseudonym only: %+v", r)
		}
		if r.IPAddress != "" || r.UserAgent != "" || r.Data != "" || r.Metadata != "" {
			t.Fatalf("an event must carry no identity or data: %+v", r)
		}
	}
	// the notable event is written alone and the person link stays removed
	var send database.CampaignRecipient
	if err := f.db.Where("id = ?", sendID).First(&send).Error; err != nil {
		t.Fatalf("load send: %v", err)
	}
	if send.RecipientID != nil || send.NotableEventID == nil ||
		*send.NotableEventID != *cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA] {
		t.Fatalf("send after the visits: %+v", send)
	}
}

// TestUnlinkedSendOutsideAnonymousProgramStops checks every other send without
// a person link still stops before any page or event: a normal anonymous
// campaign, a closed normal anonymized campaign, a named program and a closed
// anonymous program
func TestUnlinkedSendOutsideAnonymousProgramStops(t *testing.T) {
	f := newPageFixture(t)
	named := f.program(false, false)
	closedProgram := f.program(true, true)
	cases := map[string]uuid.UUID{
		"open anonymous campaign":   f.campaign(nil, true, false),
		"closed anonymous campaign": f.campaign(nil, true, true),
		"named program":             f.campaign(&named, false, false),
		"closed anonymous program":  f.campaign(&closedProgram, true, false),
	}
	for name, campaignID := range cases {
		sendID, _, _ := f.send(campaignID, false)
		w, served := f.visit(http.MethodGet, sendID)
		if served || w.Body.Len() != 0 {
			t.Fatalf("%s: an unlinked send must not be served, got %v %q", name, served, w.Body.String())
		}
		if rows := f.events(campaignID); len(rows) != 0 {
			t.Fatalf("%s: no event may be recorded, got %d", name, len(rows))
		}
	}
}

// TestLinkedSendsServeAsBefore checks a named program send renders the person
// and records events on the recipient, and an anonymous program send within
// its first 14 days records on the pseudonym, as before
func TestLinkedSendsServeAsBefore(t *testing.T) {
	f := newPageFixture(t)
	named := f.program(false, false)
	campaignID := f.campaign(&named, false, false)
	sendID, recipientID, _ := f.send(campaignID, true)
	w, served := f.visit(http.MethodGet, sendID)
	want := "Hi [Alice] [Smith] [alice." + recipientID.String()[:8] + "@example.com] [Clerk] [Finance]"
	if !served || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("a named send renders the person, got %v %q", served, w.Body.String())
	}
	rows := f.events(campaignID)
	if len(eventsNamed(rows, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)) != 1 {
		t.Fatalf("named visit not recorded: %+v", rows)
	}
	for _, r := range rows {
		if r.RecipientID == nil || *r.RecipientID != recipientID || r.AnonymizedID != nil {
			t.Fatalf("a named event carries the recipient: %+v", r)
		}
	}

	anon := f.program(true, false)
	anonCampaign := f.campaign(&anon, true, false)
	anonSend, _, pseudonym := f.send(anonCampaign, true)
	if _, served := f.visit(http.MethodGet, anonSend); !served {
		t.Fatal("a recent anonymous program send must be served")
	}
	for _, r := range f.events(anonCampaign) {
		if r.RecipientID != nil || r.AnonymizedID == nil || *r.AnonymizedID != pseudonym {
			t.Fatalf("an anonymous event carries the pseudonym only: %+v", r)
		}
	}
}

// TestUnlinkedSendOfGonePersonStops checks the link of an unlinked anonymous
// program send stops when its person was deleted or disabled by SCIM, as in a
// normal campaign, while the send of a person still enrolled is served
func TestUnlinkedSendOfGonePersonStops(t *testing.T) {
	f := newPageFixture(t)
	programID := f.program(true, false)
	campaignID := f.campaign(&programID, true, false)

	// a deleted recipient: its enrollments and its row are removed
	deleted, deletedRecipient, _ := f.send(campaignID, false)
	if err := f.db.Where("recipient_id = ?", deletedRecipient).Delete(&database.ProgramEnrollment{}).Error; err != nil {
		t.Fatalf("remove enrollment: %v", err)
	}
	if err := f.db.Where("id = ?", deletedRecipient).Delete(&database.Recipient{}).Error; err != nil {
		t.Fatalf("delete recipient: %v", err)
	}
	// a SCIM disabled recipient keeps its enrollment
	disabled, disabledRecipient, _ := f.send(campaignID, false)
	if err := f.db.Model(&database.Recipient{}).Where("id = ?", disabledRecipient).
		Update("scim_soft_deleted_at", f.now).Error; err != nil {
		t.Fatalf("disable recipient: %v", err)
	}
	for name, sendID := range map[string]uuid.UUID{"deleted": deleted, "scim disabled": disabled} {
		w, served := f.visit(http.MethodGet, sendID)
		if served || w.Body.Len() != 0 {
			t.Fatalf("%s: the link must stop, got %v %q", name, served, w.Body.String())
		}
	}
	if rows := f.events(campaignID); len(rows) != 0 {
		t.Fatalf("no event may be recorded for a gone person, got %d", len(rows))
	}
	// a person still enrolled is served
	kept, _, _ := f.send(campaignID, false)
	if w, served := f.visit(http.MethodGet, kept); !served || w.Code != http.StatusOK {
		t.Fatalf("an enrolled person must be served, got %v %d", served, w.Code)
	}
}

// TestLinkedAnonymousReadRecordedOnce checks the message read event of a
// linked send of an anonymous campaign is recorded once over many visits,
// and that of a normal campaign too
func TestLinkedAnonymousReadRecordedOnce(t *testing.T) {
	f := newPageFixture(t)
	anon := f.program(true, false)
	named := f.program(false, false)
	for name, campaignID := range map[string]uuid.UUID{
		"anonymous program":  f.campaign(&anon, true, false),
		"named program":      f.campaign(&named, false, false),
		"anonymous campaign": f.campaign(nil, true, false),
	} {
		sendID, _, _ := f.send(campaignID, true)
		for i := 0; i < 3; i++ {
			if _, served := f.visit(http.MethodGet, sendID); !served {
				t.Fatalf("%s: the page must be served", name)
			}
		}
		rows := f.events(campaignID)
		if n := len(eventsNamed(rows, data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ)); n != 1 {
			t.Fatalf("%s: message read recorded %d times, want 1", name, n)
		}
		if n := len(eventsNamed(rows, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)); n != 3 {
			t.Fatalf("%s: page visit recorded %d times, want 3", name, n)
		}
	}
}

// setLandingContent replaces the shared template's landing page content, so a
// test can serve a page that uses a given template function
func (f *pageFixture) setLandingContent(content string) {
	f.t.Helper()
	if err := f.db.Model(&database.Page{}).Where("name = ?", "landing").
		Update("content", content).Error; err != nil {
		f.t.Fatalf("set landing content: %v", err)
	}
}

// TestUnlinkedSendOfLivePageServesExpired checks a device code or remote
// browser page is never served to a send that lost its person link: a clean
// 410 expired page is served and nothing is stored, while a linked send of the
// same page still renders
func TestUnlinkedSendOfLivePageServesExpired(t *testing.T) {
	for _, content := range []string{
		`<p>code {{MicrosoftDeviceCode}}</p>`,
		`<p>{{RemoteBrowserScript "rb"}}</p>`,
	} {
		f := newPageFixture(t)
		f.setLandingContent(content)
		programID := f.program(true, false)
		campaignID := f.campaign(&programID, true, false)
		unlinked, _, _ := f.send(campaignID, false)
		w, served := f.visit(http.MethodGet, unlinked)
		if !served || w.Code != http.StatusGone {
			t.Fatalf("%q: an unlinked live page must serve the expired page, got %v %d", content, served, w.Code)
		}
		if !strings.Contains(strings.ToLower(w.Body.String()), "expired") {
			t.Fatalf("%q: expired page body, got %q", content, w.Body.String())
		}
		if rows := f.events(campaignID); len(rows) != 0 {
			t.Fatalf("%q: no event may be recorded, got %d", content, len(rows))
		}
		// a linked send of the same page still renders
		linked, _, _ := f.send(campaignID, true)
		if w, served := f.visit(http.MethodGet, linked); !served || w.Code != http.StatusOK {
			t.Fatalf("%q: a linked send must still render, got %v %d", content, served, w.Code)
		}
	}
}

// livePage is a page that starts a device code session for the person
const livePage = `<p>{{MicrosoftDeviceCode .}}</p>`

// page adds a page with the given content and returns its id
func (f *pageFixture) page(name string, content string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.create(&database.Page{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: name + " " + id.String(), Content: content})
	return id
}

// setCampaignPages sets the evasion and deny pages of a campaign
func (f *pageFixture) setCampaignPages(campaignID uuid.UUID, evasion *uuid.UUID, deny *uuid.UUID) {
	f.t.Helper()
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID).
		Updates(map[string]any{"evasion_page_id": evasion, "deny_page_id": deny}).Error; err != nil {
		f.t.Fatalf("set pages: %v", err)
	}
}

func (f *pageFixture) loadCampaign(campaignID uuid.UUID) *model.Campaign {
	f.t.Helper()
	campaign, err := f.server.repositories.Campaign.GetByID(f.t.Context(), &campaignID, &repository.CampaignOption{})
	if err != nil {
		f.t.Fatalf("load campaign: %v", err)
	}
	return campaign
}

func (f *pageFixture) loadTemplate() *model.CampaignTemplate {
	f.t.Helper()
	t, err := f.server.repositories.CampaignTemplate.GetByID(f.t.Context(), &f.templateID, &repository.CampaignTemplateOption{})
	if err != nil {
		f.t.Fatalf("load template: %v", err)
	}
	return t
}

// TestLivePageCheckReadsEvasionAndDenyPages checks the live page check reads
// the evasion and deny pages of the campaign as well as the template pages
func TestLivePageCheckReadsEvasionAndDenyPages(t *testing.T) {
	f := newPageFixture(t)
	programID := f.program(true, false)
	campaignID := f.campaign(&programID, true, false)
	plain := f.page("plain", "<p>wait</p>")
	live := f.page("live", livePage)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "https://phish.test/", nil)
	for _, tc := range []struct {
		name    string
		evasion *uuid.UUID
		deny    *uuid.UUID
		want    bool
	}{
		{"no pages", nil, nil, false},
		{"plain pages", &plain, &plain, false},
		{"live evasion page", &live, &plain, true},
		{"live deny page", nil, &live, true},
	} {
		f.setCampaignPages(campaignID, tc.evasion, tc.deny)
		got, err := f.server.templateUsesLiveRecipientFuncs(c, f.loadTemplate(), f.loadCampaign(campaignID))
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %v %v, want %v", tc.name, got, err, tc.want)
		}
	}
}

// TestUnlinkedSendLiveEvasionPageExpires checks an unlinked send of an
// anonymous program whose evasion page uses a live function gets the clean
// expired page and no event
func TestUnlinkedSendLiveEvasionPageExpires(t *testing.T) {
	f := newPageFixture(t)
	programID := f.program(true, false)
	campaignID := f.campaign(&programID, true, false)
	live := f.page("live", livePage)
	plain := f.page("deny", "<p>no</p>")
	f.setCampaignPages(campaignID, &live, &plain)
	sendID, _, _ := f.send(campaignID, false)
	w, served := f.visit(http.MethodGet, sendID)
	if !served || w.Code != http.StatusGone {
		t.Fatalf("expected the expired page, got %v %d", served, w.Code)
	}
	if rows := f.events(campaignID); len(rows) != 0 {
		t.Fatalf("no event may be recorded, got %d", len(rows))
	}
}

// TestUnlinkedSendLiveDenyPageExpires checks the deny page an allow or deny
// list serves to an unlinked send of an anonymous program is the clean
// expired page when it uses a live function
func TestUnlinkedSendLiveDenyPageExpires(t *testing.T) {
	f := newPageFixture(t)
	programID := f.program(true, false)
	campaignID := f.campaign(&programID, true, false)
	live := f.page("live", livePage)
	f.setCampaignPages(campaignID, nil, &live)
	sendID, _, _ := f.send(campaignID, false)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "https://phish.test/login?id="+sendID.String(), nil)
	if err := f.server.renderDenyPage(c, f.domain, &live); err != nil {
		t.Fatalf("render deny page: %v", err)
	}
	if w.Code != http.StatusGone {
		t.Fatalf("expected the expired page, got %d", w.Code)
	}
}

// languagePageFixture is a page fixture whose template is written in English
// with a German language row
type languagePageFixture struct {
	*pageFixture
	campaignID uuid.UUID
	denyPageID uuid.UUID
}

func newLanguagePageFixture(t *testing.T) *languagePageFixture {
	t.Helper()
	f := &languagePageFixture{pageFixture: newPageFixture(t)}
	if err := f.db.Model(&database.CampaignTemplate{}).Where("id = ?", f.templateID).Update("language", "en").Error; err != nil {
		t.Fatalf("set language: %v", err)
	}
	pageID, emailID, rowID := uuid.New(), uuid.New(), uuid.New()
	f.create(&database.Page{ID: &pageID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "landing de", Content: `<p>Hallo [{{.FirstName}}]</p>`})
	f.create(&database.Email{
		ID: &emailID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "email de", Content: "<p>mail de</p>",
		MailFrom: "it@de.phish.test", Subject: "Hallo Betreff", From: "IT <it@de.phish.test>",
	})
	f.create(&database.CampaignTemplateLanguage{
		ID: &rowID, CreatedAt: &f.now, UpdatedAt: &f.now, CampaignTemplateID: &f.templateID,
		Language: "de", EmailID: &emailID, LandingPageID: &pageID, IsUsable: true,
	})
	f.denyPageID = uuid.New()
	f.create(&database.Page{ID: &f.denyPageID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "deny", Content: `<p>deny [{{.Subject}}]</p>`})
	f.campaignID = f.campaign(nil, false, false)
	return f
}

// stampedSend is a linked send of the campaign stamped with language, none
// when it is empty
func (f *languagePageFixture) stampedSend(language string) uuid.UUID {
	f.t.Helper()
	sendID, _, _ := f.send(f.campaignID, true)
	if language != "" {
		if err := f.db.Model(&database.CampaignRecipient{}).Where("id = ?", sendID).Update("language", language).Error; err != nil {
			f.t.Fatalf("stamp send: %v", err)
		}
	}
	return sendID
}

// deny renders the deny page of a send
func (f *languagePageFixture) deny(sendID uuid.UUID) *httptest.ResponseRecorder {
	f.t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "https://phish.test/login?id="+sendID.String(), nil)
	c.Request.RemoteAddr = "192.0.2.10:40000"
	if err := f.server.renderDenyPage(c, f.domain, &f.denyPageID); err != nil {
		f.t.Fatalf("deny page: %v", err)
	}
	return w
}

// TestLanguagePageServesStampedLanguage checks each recipient gets the page
// of the language stamped on its send, a send with no stamp the template
// language, and a request can not pick another language
func TestLanguagePageServesStampedLanguage(t *testing.T) {
	f := newLanguagePageFixture(t)
	german := f.stampedSend("de")
	english := f.stampedSend("en")
	legacy := f.stampedSend("")

	w, served := f.visit(http.MethodGet, german)
	if !served || !strings.Contains(w.Body.String(), "Hallo [Alice]") {
		t.Fatalf("German send: %v %q", served, w.Body.String())
	}
	for name, id := range map[string]uuid.UUID{"English": english, "no stamp": legacy} {
		w, served := f.visit(http.MethodGet, id)
		if !served || !strings.Contains(w.Body.String(), "Hi [Alice]") || strings.Contains(w.Body.String(), "Hallo") {
			t.Fatalf("%s send: %v %q", name, served, w.Body.String())
		}
	}

	// language request data is ignored
	w = httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "https://phish.test/login?id="+english.String()+"&lang=de", nil)
	c.Request.Header.Set("Accept-Language", "de-DE,de;q=0.9")
	c.Request.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
	c.Request.RemoteAddr = "192.0.2.10:40000"
	if served, err := f.server.checkAndServePhishingPage(c, f.domain); err != nil || !served || strings.Contains(w.Body.String(), "Hallo") {
		t.Fatalf("request data picked a language: %v %v %q", served, err, w.Body.String())
	}
}

// TestLanguagePageMissingLanguageIsNotServed checks a send stamped with a
// language the template does not have, or no longer has usable, is not served,
// like a deleted template, and never gets the template language in its place
func TestLanguagePageMissingLanguageIsNotServed(t *testing.T) {
	f := newLanguagePageFixture(t)
	missing := f.stampedSend("sv")
	w, served := f.visit(http.MethodGet, missing)
	if served || w.Body.Len() != 0 {
		t.Fatalf("a missing language must not be served, got %v %q", served, w.Body.String())
	}
	broken := f.stampedSend("de")
	if err := f.db.Model(&database.CampaignTemplateLanguage{}).Where("campaign_template_id = ?", f.templateID).Update("is_usable", false).Error; err != nil {
		t.Fatalf("break language: %v", err)
	}
	w, served = f.visit(http.MethodGet, broken)
	if served || w.Body.Len() != 0 {
		t.Fatalf("a language that is not usable must not be served, got %v %q", served, w.Body.String())
	}
	if rows := f.events(f.campaignID); len(rows) != 0 {
		t.Fatalf("no event may be recorded, got %d", len(rows))
	}
	if w := f.deny(missing); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "deny") {
		t.Fatalf("the deny page of a missing language: %d %q", w.Code, w.Body.String())
	}
}

// TestLanguageDenyPageUsesStampedEmail checks the deny page renders with the
// email of the recipient's language
func TestLanguageDenyPageUsesStampedEmail(t *testing.T) {
	f := newLanguagePageFixture(t)
	if w := f.deny(f.stampedSend("de")); !strings.Contains(w.Body.String(), "deny [Hallo Betreff]") {
		t.Fatalf("German deny page: %q", w.Body.String())
	}
	if w := f.deny(f.stampedSend("")); !strings.Contains(w.Body.String(), "deny [Hello]") {
		t.Fatalf("English deny page: %q", w.Body.String())
	}
}

// TestTrackingTextNotUTF8 drives the phishing page handler with a user agent
// header that holds a NUL and bytes that are not UTF-8, for a page visit and
// a JSON submit with the same in the body. The Go client refuses such a
// header, so the request is built by hand. Each answer is the same as for a
// clean request, the events are saved, and they hold the text as the engine
// stores it: cleaned on postgres, every byte on sqlite.
func TestTrackingTextNotUTF8(t *testing.T) {
	f := newPageFixture(t)
	campaignID := f.campaign(nil, false, false)
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID).
		Update("save_submitted_data", true).Error; err != nil {
		t.Fatalf("save submitted data: %v", err)
	}
	sendID, _, _ := f.send(campaignID, true)

	const dirtyAgent = "Mozilla\x00/5.0 \xff\xfe"
	const dirtyBody = "{\"user\":\"a\x00b\",\"note\":\"caf\xe9\"}"
	request := func(method, agent, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, "https://phish.test/login?id="+sendID.String(), strings.NewReader(body))
		c.Request.Header["User-Agent"] = []string{agent}
		if method == http.MethodPost {
			c.Request.Header.Set("Content-Type", "application/json")
		}
		c.Request.RemoteAddr = "192.0.2.10:40000"
		served, err := f.server.checkAndServePhishingPage(c, f.domain)
		if err != nil {
			t.Fatalf("%s with agent %q: %v", method, agent, err)
		}
		if !served {
			t.Fatalf("%s with agent %q was not served", method, agent)
		}
		return w
	}
	stored := func(s string) string {
		if testdb.IsPostgres() {
			return dbengine.CleanText(s)
		}
		return s
	}

	cleanVisit := request(http.MethodGet, "Mozilla/5.0", "")
	dirtyVisit := request(http.MethodGet, dirtyAgent, "")
	if dirtyVisit.Code != cleanVisit.Code || dirtyVisit.Body.String() != cleanVisit.Body.String() {
		t.Fatalf("visit answers differ: %d %q, clean %d %q",
			dirtyVisit.Code, dirtyVisit.Body.String(), cleanVisit.Code, cleanVisit.Body.String())
	}
	cleanSubmit := request(http.MethodPost, "Mozilla/5.0", `{"user":"ab"}`)
	dirtySubmit := request(http.MethodPost, dirtyAgent, dirtyBody)
	if dirtySubmit.Code != cleanSubmit.Code || dirtySubmit.Body.String() != cleanSubmit.Body.String() {
		t.Fatalf("submit answers differ: %d %q, clean %d %q",
			dirtySubmit.Code, dirtySubmit.Body.String(), cleanSubmit.Code, cleanSubmit.Body.String())
	}

	rows := f.events(campaignID)
	find := func(name, agent string) []database.CampaignEvent {
		var out []database.CampaignEvent
		for _, r := range eventsNamed(rows, name) {
			if r.UserAgent == agent {
				out = append(out, r)
			}
		}
		return out
	}
	// the dirty requests record the same events as the clean ones
	for _, name := range []string{data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED, data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA} {
		dirty, clean := find(name, stored(dirtyAgent)), find(name, "Mozilla/5.0")
		if len(dirty) == 0 || len(dirty) != len(clean) {
			t.Fatalf("%s: %d events with the dirty agent, %d with the clean one", name, len(dirty), len(clean))
		}
	}
	submits := find(data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA, stored(dirtyAgent))
	if len(submits) != 1 {
		t.Fatalf("submit with the dirty agent: %d events", len(submits))
	}
	if submits[0].Data != stored(dirtyBody) {
		t.Errorf("submitted data %q, want %q", submits[0].Data, stored(dirtyBody))
	}
	if submits[0].ID == nil || *submits[0].ID == uuid.Nil {
		t.Error("submit event without id")
	}
}

type assetServeFixture struct {
	t      *testing.T
	db     *gorm.DB
	root   string
	server *Server
	now    time.Time
}

func newAssetServeFixture(t *testing.T) *assetServeFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	dsn := filepath.Join(dir, "serve.db") + "?_foreign_keys=ON&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Company{},
		&database.Domain{},
		&database.Asset{},
		&database.AssetHeader{},
		&database.AllowDeny{},
		&database.AssetAllowDeny{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	root := filepath.Join(dir, "assets")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	return &assetServeFixture{
		t:    t,
		db:   db,
		root: root,
		now:  time.Now(),
		server: &Server{
			staticPath:   root,
			logger:       zap.NewNop().Sugar(),
			repositories: &Repositories{Asset: &repository.Asset{DB: db}},
		},
	}
}

func (f *assetServeFixture) file(rel, content string) {
	f.t.Helper()
	full := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		f.t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte(content), 0o640); err != nil {
		f.t.Fatalf("write: %v", err)
	}
}

func (f *assetServeFixture) asset(domainID, companyID *uuid.UUID, path, contentType string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.now = f.now.Add(time.Millisecond)
	created := f.now
	if err := f.db.Create(&database.Asset{
		ID: &id, CreatedAt: &created, UpdatedAt: &created,
		DomainID: domainID, CompanyID: companyID,
		Name: path, Path: path, ContentType: contentType,
	}).Error; err != nil {
		f.t.Fatalf("insert asset: %v", err)
	}
	return id
}

func (f *assetServeFixture) header(assetID uuid.UUID, key, value string) {
	f.t.Helper()
	id := uuid.New()
	f.now = f.now.Add(time.Millisecond)
	created := f.now
	if err := f.db.Create(&database.AssetHeader{
		ID: &id, CreatedAt: &created, UpdatedAt: &created,
		AssetID: &assetID, Key: key, Value: value,
	}).Error; err != nil {
		f.t.Fatalf("insert header: %v", err)
	}
}

// serve runs the asset handler for a request on host and returns the
// recorded response and whether the request was served as an asset
func (f *assetServeFixture) serve(host string, domainID *uuid.UUID, path string, preset http.Header) (*httptest.ResponseRecorder, bool) {
	f.t.Helper()
	w, res := f.request(http.MethodGet, host, domainID, path, preset, nil)
	return w, res == assetServed
}

// request runs the asset handler for a request with the given method. setup
// can change the request and context before the handler runs.
func (f *assetServeFixture) request(
	method string,
	host string,
	domainID *uuid.UUID,
	path string,
	preset http.Header,
	setup func(c *gin.Context),
) (*httptest.ResponseRecorder, assetServeResult) {
	f.t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "https://"+host+path, nil)
	for k, vs := range preset {
		for _, v := range vs {
			c.Writer.Header().Add(k, v)
		}
	}
	if setup != nil {
		setup(c)
	}
	res := f.server.checkAndServeAssets(c, host, domainID)
	return w, res
}

func TestServeAssetWithoutSettings(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/page.html", "<p>hi</p>")
	f.file("a.test/norow.css", "body{}")
	f.asset(&domainID, nil, "page.html", "")

	for _, p := range []string{"/page.html", "/norow.css"} {
		w, ok := f.serve("a.test", &domainID, p, nil)
		if !ok || w.Code != http.StatusOK {
			t.Fatalf("%s not served: %v %d", p, ok, w.Code)
		}
		want := "text/html; charset=utf-8"
		if p == "/norow.css" {
			want = "text/css; charset=utf-8"
		}
		if got := w.Header().Get("Content-Type"); got != want {
			t.Fatalf("%s content type = %q, want %q", p, got, want)
		}
		if len(w.Header()) != 2 {
			t.Fatalf("%s unexpected headers: %v", p, w.Header())
		}
	}
}

func TestServeDomainAssetSettings(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	otherDomainID := uuid.New()
	f.file("a.test/files/report.html", "<p>report</p>")
	id := f.asset(&domainID, nil, "files/report.html", "application/pdf")
	f.header(id, "Content-Disposition", "attachment; filename=report.pdf")
	f.header(id, "Set-Cookie", "a=1; Path=/")
	f.header(id, "Set-Cookie", "b=2; Path=/")
	f.header(id, "x-custom", "replaced")
	// the same path on another domain has its own settings
	other := f.asset(&otherDomainID, nil, "files/report.html", "text/plain")
	f.header(other, "X-Other", "o")

	preset := http.Header{"X-Custom": {"default"}}
	w, ok := f.serve("a.test", &domainID, "/files/report.html", preset)
	if !ok || w.Code != http.StatusOK {
		t.Fatalf("not served: %v %d", ok, w.Code)
	}
	h := w.Header()
	if got := h.Get("Content-Type"); got != "application/pdf" {
		t.Fatalf("content type = %q", got)
	}
	if got := h.Get("Content-Disposition"); got != "attachment; filename=report.pdf" {
		t.Fatalf("content disposition = %q", got)
	}
	if got := h.Values("Set-Cookie"); len(got) != 2 || got[0] != "a=1; Path=/" || got[1] != "b=2; Path=/" {
		t.Fatalf("set cookie = %v", got)
	}
	if got := h.Values("X-Custom"); len(got) != 1 || got[0] != "replaced" {
		t.Fatalf("custom header did not replace the default: %v", got)
	}
	if h.Get("X-Other") != "" {
		t.Fatalf("settings of another domain were applied")
	}
	if w.Body.String() != "<p>report</p>" {
		t.Fatalf("body = %q", w.Body.String())
	}
}

func TestServeSharedAndCompanyAssetSettings(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	companyID := uuid.New()
	if err := f.db.Create(&database.Company{
		ID: companyID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "c", AssetsKey: "ckey",
	}).Error; err != nil {
		t.Fatalf("insert company: %v", err)
	}
	f.file("shared/js/app.js", "1")
	f.file("shared/ckey/doc.txt", "2")
	global := f.asset(nil, nil, "js/app.js", "text/x-global")
	f.header(global, "X-Global", "g")
	company := f.asset(nil, &companyID, "doc.txt", "text/x-company")
	f.header(company, "X-Company", "c")
	// a domain asset row at the same path is not the shared file
	other := f.asset(&domainID, nil, "js/app.js", "text/x-domain")
	f.header(other, "X-Domain", "d")

	w, ok := f.serve("a.test", &domainID, "/js/app.js", nil)
	if !ok || w.Header().Get("Content-Type") != "text/x-global" || w.Header().Get("X-Global") != "g" ||
		w.Header().Get("X-Domain") != "" {
		t.Fatalf("global asset served with %v %v", ok, w.Header())
	}
	// shared settings apply on every domain that serves the file
	w, ok = f.serve("b.test", nil, "/js/app.js", nil)
	if !ok || w.Header().Get("X-Global") != "g" {
		t.Fatalf("global asset on other domain served with %v %v", ok, w.Header())
	}
	w, ok = f.serve("a.test", &domainID, "/ckey/doc.txt", nil)
	if !ok || w.Header().Get("Content-Type") != "text/x-company" || w.Header().Get("X-Company") != "c" {
		t.Fatalf("company asset served with %v %v", ok, w.Header())
	}
}

func TestServeAssetSkipsInvalidStoredHeader(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/x.txt", "xyz")
	id := f.asset(&domainID, nil, "x.txt", "")
	// rows changed outside the application are not sent
	f.header(id, "Content-Length", "999")
	f.header(id, "X-Bad", "a\r\nX-Injected: 1")
	f.header(id, "X-Good", "ok")
	w, ok := f.serve("a.test", &domainID, "/x.txt", nil)
	if !ok {
		t.Fatalf("not served")
	}
	if w.Header().Get("X-Bad") != "" || w.Header().Get("X-Injected") != "" {
		t.Fatalf("invalid header was sent: %v", w.Header())
	}
	if got := w.Header().Get("Content-Length"); got != "3" {
		t.Fatalf("content length = %q, want 3", got)
	}
	if w.Header().Get("X-Good") != "ok" {
		t.Fatalf("valid header missing: %v", w.Header())
	}
}

func TestServeAssetLookupErrorServesDefaults(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/x.txt", "x")
	if err := f.db.Migrator().DropTable(&database.AssetHeader{}); err != nil {
		t.Fatalf("drop: %v", err)
	}
	w, ok := f.serve("a.test", &domainID, "/x.txt", nil)
	if !ok || w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("lookup error broke serving: %v %d %v", ok, w.Code, w.Header())
	}
}

const (
	// visitor addresses used by the tests
	ipPlain   = "192.0.2.1"    // no country, no ASN
	ipOffice  = "10.1.2.3"     // inside 10.0.0.0/8
	ipGermany = "198.51.100.7" // country DE in the test geo data
	ipASN     = "203.0.113.9"  // AS64500 in the test ASN data
)

// filterList is the content of an allow deny list in a test
type filterList struct {
	cidrs, ja4, countries, asns, headers string
}

func (f *assetServeFixture) list(name string, allowed bool, companyID *uuid.UUID, l filterList) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	if err := f.db.Create(&database.AllowDeny{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: companyID, Name: name,
		Cidrs: l.cidrs, JA4Fingerprints: l.ja4, CountryCodes: l.countries, Asns: l.asns,
		Headers: l.headers, Allowed: allowed,
	}).Error; err != nil {
		f.t.Fatalf("insert list: %v", err)
	}
	return id
}

func (f *assetServeFixture) link(assetID uuid.UUID, listIDs ...uuid.UUID) {
	f.t.Helper()
	for i := range listIDs {
		if err := f.db.Create(&database.AssetAllowDeny{AssetID: &assetID, AllowDenyID: &listIDs[i]}).Error; err != nil {
			f.t.Fatalf("link: %v", err)
		}
	}
}

// visit runs the asset handler as a visitor from ip with an optional JA4
// fingerprint and request headers
func (f *assetServeFixture) visit(
	method, host string,
	domainID *uuid.UUID,
	path, ip, ja4 string,
	headers http.Header,
) (*httpRecorder, assetServeResult) {
	f.t.Helper()
	w, res := f.request(method, host, domainID, path, nil, func(c *gin.Context) {
		c.Request.RemoteAddr = ip + ":40000"
		for k, vs := range headers {
			for _, v := range vs {
				c.Request.Header.Add(k, v)
			}
		}
		if ja4 != "" {
			c.Set(middleware.ContextKeyJA4, ja4)
		}
	})
	return &httpRecorder{w.Code, w.Header(), w.Body.String()}, res
}

type httpRecorder struct {
	code   int
	header http.Header
	body   string
}

// writeIPPackage writes a downloaded ip data package of the kind
func writeIPPackage(t *testing.T, root, kind string, entries []byte) {
	t.Helper()
	dir := filepath.Join(root, "ipdata", kind)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(entries)
	info, _ := json.Marshal(map[string]any{
		"format": 1, "name": kind, "version": "test", "created": "2026-01-01T00:00:00Z",
		"source": "test", "license": "CC0-1.0", "entries": 1,
		"content_hash": hex.EncodeToString(sum[:]),
	})
	if err := os.WriteFile(filepath.Join(dir, "package.json"), info, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "entries.json"), entries, 0o640); err != nil {
		t.Fatal(err)
	}
}

// useTestIPData loads small country and ASN data sets into the ip data store
func useTestIPData(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	writeIPPackage(t, root, ipdata.KindGeoIP, []byte(
		`[{"code":"DE","name":"Germany","ipv4":["198.51.100.0/24"],"ipv6":[]}]`,
	))
	writeIPPackage(t, root, ipdata.KindASN, []byte(
		`[{"asn":64500,"handle":"TEST","name":"Test","country":"US","ipv4":["203.0.113.0/24"],"ipv6":[]}]`,
	))
	ipdata.Init(root, zap.NewNop().Sugar())
	if c, _ := ipdata.Get().LookupCountry(ipGermany); c != "DE" {
		t.Fatalf("test geo data not loaded: %q", c)
	}
}

func assertServedFiltered(t *testing.T, name string, rec *httpRecorder, res assetServeResult, body string) {
	t.Helper()
	if res != assetServed || rec.code != http.StatusOK || rec.body != body {
		t.Fatalf("%s: want served, got %v %d %q", name, res, rec.code, rec.body)
	}
	if got := rec.header.Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("%s: cache control = %q", name, got)
	}
}

// assertDenied checks the request was denied and nothing was written, so the
// handler can continue as if there was no file
func assertDenied(t *testing.T, name string, rec *httpRecorder, res assetServeResult) {
	t.Helper()
	if res != assetDenied {
		t.Fatalf("%s: want denied, got %v", name, res)
	}
	if rec.body != "" || len(rec.header) != 0 {
		t.Fatalf("%s: denied request wrote a response: %v %q", name, rec.header, rec.body)
	}
}

// TestServeFilteredAssetMatrix checks each kind of rule in allow and deny
// lists against a matching and a not matching visitor
func TestServeFilteredAssetMatrix(t *testing.T) {
	useTestIPData(t)
	headerRule := `[{"keyRegex":"(?i)^user-agent$","valueRegex":"(?i)scanbot"}]`
	botUA := http.Header{"User-Agent": {"ScanBot/1.0"}}
	browserUA := http.Header{"User-Agent": {"Mozilla/5.0"}}
	ja4 := "t13d1516h2_8daaf6152771_02713d6af862"

	type visitor struct {
		ip      string
		ja4     string
		headers http.Header
	}
	tests := []struct {
		name     string
		list     filterList
		matching visitor
		other    visitor
	}{
		{"cidr", filterList{cidrs: "10.0.0.0/8"}, visitor{ip: ipOffice}, visitor{ip: ipPlain}},
		{"country", filterList{countries: "DE"}, visitor{ip: ipGermany}, visitor{ip: ipPlain}},
		{"asn", filterList{asns: "AS64500"}, visitor{ip: ipASN}, visitor{ip: ipPlain}},
		{"ja4", filterList{ja4: "t13d*"}, visitor{ip: ipPlain, ja4: ja4}, visitor{ip: ipPlain}},
		{"header", filterList{headers: headerRule}, visitor{ip: ipPlain, headers: botUA}, visitor{ip: ipPlain, headers: browserUA}},
	}
	for _, tt := range tests {
		for _, allowed := range []bool{true, false} {
			f := newAssetServeFixture(t)
			domainID := uuid.New()
			f.file("a.test/f.txt", "file")
			assetID := f.asset(&domainID, nil, "f.txt", "")
			f.link(assetID, f.list(tt.name, allowed, nil, tt.list))

			name := tt.name + " deny"
			if allowed {
				name = tt.name + " allow"
			}
			m, o := tt.matching, tt.other
			recM, resM := f.visit(http.MethodGet, "a.test", &domainID, "/f.txt", m.ip, m.ja4, m.headers)
			recO, resO := f.visit(http.MethodGet, "a.test", &domainID, "/f.txt", o.ip, o.ja4, o.headers)
			if allowed {
				assertServedFiltered(t, name+" matching", recM, resM, "file")
				assertDenied(t, name+" other", recO, resO)
			} else {
				assertDenied(t, name+" matching", recM, resM)
				assertServedFiltered(t, name+" other", recO, resO, "file")
			}
		}
	}
}

// TestServeFilteredAssetSeveralLists checks several lists on one asset: a
// visitor is denied by any deny list, and passes when it matches any allow list
func TestServeFilteredAssetSeveralLists(t *testing.T) {
	useTestIPData(t)
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/deny.txt", "d")
	f.file("a.test/allow.txt", "a")
	deny := f.asset(&domainID, nil, "deny.txt", "")
	f.link(deny,
		f.list("d1", false, nil, filterList{cidrs: "10.0.0.0/8"}),
		f.list("d2", false, nil, filterList{countries: "DE"}),
	)
	allow := f.asset(&domainID, nil, "allow.txt", "")
	f.link(allow,
		f.list("a1", true, nil, filterList{cidrs: "10.0.0.0/8"}),
		f.list("a2", true, nil, filterList{asns: "64500"}),
	)
	for _, ip := range []string{ipOffice, ipGermany} {
		rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/deny.txt", ip, "", nil)
		assertDenied(t, "deny "+ip, rec, res)
	}
	rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/deny.txt", ipASN, "", nil)
	assertServedFiltered(t, "deny other", rec, res, "d")
	for _, ip := range []string{ipOffice, ipASN} {
		rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/allow.txt", ip, "", nil)
		assertServedFiltered(t, "allow "+ip, rec, res, "a")
	}
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/allow.txt", ipGermany, "", nil)
	assertDenied(t, "allow other", rec, res)
}

// TestServeFilteredAssetHeaders checks the cache header of a filtered asset,
// that a custom Cache-Control replaces it, and that unfiltered assets get no
// cache header
func TestServeFilteredAssetHeaders(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/custom.txt", "c")
	f.file("a.test/plain.txt", "p")
	custom := f.asset(&domainID, nil, "custom.txt", "text/x-custom")
	f.header(custom, "Cache-Control", "public, max-age=60")
	f.header(custom, "X-Extra", "e")
	f.link(custom, f.list("deny office", false, nil, filterList{cidrs: "10.0.0.0/8"}))
	f.asset(&domainID, nil, "plain.txt", "")

	rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/custom.txt", ipPlain, "", nil)
	if res != assetServed || rec.header.Values("Cache-Control")[0] != "public, max-age=60" ||
		len(rec.header.Values("Cache-Control")) != 1 ||
		rec.header.Get("Content-Type") != "text/x-custom" || rec.header.Get("X-Extra") != "e" {
		t.Fatalf("custom served with %v %v", res, rec.header)
	}
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/custom.txt", ipOffice, "", nil)
	assertDenied(t, "custom denied", rec, res)

	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/plain.txt", ipOffice, "", nil)
	if res != assetServed || rec.header.Get("Cache-Control") != "" {
		t.Fatalf("unfiltered asset served with %v %v", res, rec.header)
	}
}

// TestServeDeniedDomainAssetDoesNotUseShared checks a denied domain asset does
// not fall back to a shared file at the same path
func TestServeDeniedDomainAssetDoesNotUseShared(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/x.txt", "domain")
	f.file("shared/x.txt", "shared")
	id := f.asset(&domainID, nil, "x.txt", "")
	f.asset(nil, nil, "x.txt", "")
	f.link(id, f.list("deny office", false, nil, filterList{cidrs: "10.0.0.0/8"}))

	rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/x.txt", ipOffice, "", nil)
	assertDenied(t, "domain denied", rec, res)
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/x.txt", ipPlain, "", nil)
	assertServedFiltered(t, "domain allowed", rec, res, "domain")
	// another domain without the file gets the shared file
	other := uuid.New()
	rec, res = f.visit(http.MethodGet, "b.test", &other, "/x.txt", ipOffice, "", nil)
	if res != assetServed || rec.body != "shared" {
		t.Fatalf("shared file on other domain: %v %q", res, rec.body)
	}
}

// TestServeDeniedSharedAsset checks filters on global and company folder
// assets, and that the lists of every row stored for a file apply
func TestServeDeniedSharedAsset(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	companyID := uuid.New()
	if err := f.db.Create(&database.Company{
		ID: companyID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "c", AssetsKey: "ckey",
	}).Error; err != nil {
		t.Fatalf("insert company: %v", err)
	}
	f.file("shared/g.txt", "global")
	f.file("shared/ckey/doc.txt", "company")
	global := f.asset(nil, nil, "g.txt", "")
	f.link(global, f.list("deny office", false, nil, filterList{cidrs: "10.0.0.0/8"}))

	rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/g.txt", ipOffice, "", nil)
	assertDenied(t, "global denied", rec, res)
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/g.txt", ipPlain, "", nil)
	assertServedFiltered(t, "global allowed", rec, res, "global")

	// company row without lists, global row for the same file with a deny list
	company := f.asset(nil, &companyID, "doc.txt", "text/x-company")
	f.header(company, "X-Company", "c")
	collide := f.asset(nil, nil, "ckey/doc.txt", "text/x-global")
	f.link(collide, f.list("deny germany", false, nil, filterList{cidrs: "198.51.100.0/24"}))
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/ckey/doc.txt", ipGermany, "", nil)
	assertDenied(t, "collision denied by global row", rec, res)
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/ckey/doc.txt", ipPlain, "", nil)
	assertServedFiltered(t, "collision allowed", rec, res, "company")
	if rec.header.Get("Content-Type") != "text/x-company" || rec.header.Get("X-Company") != "c" {
		t.Fatalf("collision did not use company settings: %v", rec.header)
	}
	// a list on the company row applies too
	f.link(company, f.list("company deny", false, &companyID, filterList{cidrs: "192.0.2.0/24"}))
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/ckey/doc.txt", ipPlain, "", nil)
	assertDenied(t, "collision denied by company row", rec, res)
	rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/ckey/doc.txt", ipOffice, "", nil)
	assertServedFiltered(t, "collision allowed by both", rec, res, "company")
}

// TestServeFilteredAssetAllMethods checks every method is filtered
func TestServeFilteredAssetAllMethods(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/m.txt", "m")
	f.file("shared/s.txt", "s")
	id := f.asset(&domainID, nil, "m.txt", "")
	f.link(id, f.list("deny office", false, nil, filterList{cidrs: "10.0.0.0/8"}))
	shared := f.asset(nil, nil, "s.txt", "")
	f.link(shared, f.list("deny office shared", false, nil, filterList{cidrs: "10.0.0.0/8"}))
	methods := []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions, "PROPFIND",
	}
	for _, method := range methods {
		for _, p := range []string{"/m.txt", "/s.txt"} {
			rec, res := f.visit(method, "a.test", &domainID, p, ipOffice, "", nil)
			assertDenied(t, method+" "+p, rec, res)
			_, res = f.visit(method, "a.test", &domainID, p, ipPlain, "", nil)
			if res != assetServed {
				t.Fatalf("%s %s allowed visitor not served: %v", method, p, res)
			}
		}
	}
}

// TestServeFilteredAssetPathVariants checks other spellings of a filtered
// path are denied or not found, never served
func TestServeFilteredAssetPathVariants(t *testing.T) {
	f := newAssetServeFixture(t)
	domainID := uuid.New()
	f.file("a.test/dir/x.txt", "domain")
	f.file("shared/dir/x.txt", "shared")
	f.file("shared/g/y.txt", "global")
	id := f.asset(&domainID, nil, "dir/x.txt", "")
	f.link(id, f.list("deny all", false, nil, filterList{cidrs: "0.0.0.0/0"}))
	g := f.asset(nil, nil, "g/y.txt", "")
	f.link(g, f.list("deny all shared", false, nil, filterList{cidrs: "0.0.0.0/0"}))

	paths := []string{
		"/dir/x.txt", "//dir/x.txt", "/./dir/x.txt", "/dir/./x.txt", "/dir//x.txt",
		"/dir/../dir/x.txt", "/x/../dir/x.txt", "/%2e/dir/x.txt", "/dir/%2e%2e/dir/x.txt",
		"/%2E/dir/x.txt", "/dir/x.txt/", "/DIR/x.txt", "/dir/X.TXT", "/dir%2fx.txt",
		"/g/y.txt", "//g/y.txt", "/g/./y.txt", "/%2e/g/y.txt", "/G/y.txt", "/g/../g/y.txt",
	}
	for _, p := range paths {
		rec, res := f.visit(http.MethodGet, "a.test", &domainID, p, ipPlain, "", nil)
		if res == assetServed || rec.body != "" {
			t.Fatalf("%s was served: %v %q", p, res, rec.body)
		}
	}
}

// TestServeFilteredAssetFailsClosed checks lookup and evaluation errors deny
// the visitor when the file may be filtered
func TestServeFilteredAssetFailsClosed(t *testing.T) {
	t.Run("filter lookup fails", func(t *testing.T) {
		f := newAssetServeFixture(t)
		domainID := uuid.New()
		f.file("a.test/x.txt", "x")
		f.file("shared/s.txt", "s")
		f.asset(&domainID, nil, "x.txt", "")
		if err := f.db.Migrator().DropTable(&database.AssetAllowDeny{}); err != nil {
			t.Fatalf("drop: %v", err)
		}
		// it can not be told if the files are filtered
		for _, p := range []string{"/x.txt", "/s.txt"} {
			rec, res := f.visit(http.MethodGet, "a.test", &domainID, p, ipPlain, "", nil)
			assertDenied(t, p, rec, res)
		}
	})
	t.Run("list load fails", func(t *testing.T) {
		f := newAssetServeFixture(t)
		domainID := uuid.New()
		f.file("a.test/x.txt", "x")
		f.file("a.test/plain.txt", "p")
		id := f.asset(&domainID, nil, "x.txt", "")
		f.asset(&domainID, nil, "plain.txt", "")
		f.link(id, f.list("deny office", false, nil, filterList{cidrs: "10.0.0.0/8"}))
		if err := testdb.SetForeignKeys(f.db, false); err != nil {
			t.Fatalf("pragma: %v", err)
		}
		if err := f.db.Migrator().DropTable(&database.AllowDeny{}); err != nil {
			t.Fatalf("drop: %v", err)
		}
		rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/x.txt", ipPlain, "", nil)
		assertDenied(t, "filtered", rec, res)
		// a file known to have no lists is still served
		rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/plain.txt", ipPlain, "", nil)
		if res != assetServed || rec.body != "p" {
			t.Fatalf("unfiltered not served: %v %q", res, rec.body)
		}
	})
	t.Run("broken stored rule", func(t *testing.T) {
		f := newAssetServeFixture(t)
		domainID := uuid.New()
		f.file("a.test/x.txt", "x")
		id := f.asset(&domainID, nil, "x.txt", "")
		f.link(id, f.list("broken", false, nil, filterList{headers: "not json"}))
		rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/x.txt", ipPlain, "", http.Header{"X-A": {"1"}})
		assertDenied(t, "broken rule", rec, res)
	})
	t.Run("settings lookup fails", func(t *testing.T) {
		f := newAssetServeFixture(t)
		domainID := uuid.New()
		f.file("a.test/x.txt", "x")
		id := f.asset(&domainID, nil, "x.txt", "")
		f.link(id, f.list("deny office", false, nil, filterList{cidrs: "10.0.0.0/8"}))
		if err := f.db.Migrator().DropTable(&database.AssetHeader{}); err != nil {
			t.Fatalf("drop: %v", err)
		}
		// the filters are still known and applied, the file is served with
		// the default settings
		rec, res := f.visit(http.MethodGet, "a.test", &domainID, "/x.txt", ipOffice, "", nil)
		assertDenied(t, "denied visitor", rec, res)
		rec, res = f.visit(http.MethodGet, "a.test", &domainID, "/x.txt", ipPlain, "", nil)
		assertServedFiltered(t, "allowed visitor", rec, res, "x")
	})
}

func TestNotFoundMatchesMixedCaseHost(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dsn := filepath.Join(t.TempDir(), "host.db") + "?_foreign_keys=ON&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.Company{}, &database.Domain{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	domain := &database.Domain{
		ID:                  uuid.New(),
		Name:                "micro.test",
		Type:                "regular",
		PageNotFoundContent: "nf {{.Domain}}",
	}
	if err := db.Create(domain).Error; err != nil {
		t.Fatalf("create domain: %v", err)
	}
	s := &Server{db: db, logger: zap.NewNop().Sugar()}

	cases := []struct {
		host string
		body string
	}{
		{"micro.test", "nf micro.test"},
		{"MIcro.Test", "nf micro.test"},
		{"MIcro.Test:8000", "nf micro.test"},
		{"micro.test.", ""},
		{"other.test", ""},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/missing", nil)
		c.Request.Host = tc.host
		s.handlerNotFound(c)
		// c.Status without a body is not flushed to the recorder, so read it
		// from the gin writer
		if got := c.Writer.Status(); got != http.StatusNotFound {
			t.Errorf("host %q: status = %d, want 404", tc.host, got)
		}
		if got := w.Body.String(); got != tc.body {
			t.Errorf("host %q: body = %q, want %q", tc.host, got, tc.body)
		}
	}
}

// staticPageFixture serves the static pages of a domain through the full
// handler chain, the same way the phishing server does
type staticPageFixture struct {
	t      *testing.T
	router *gin.Engine
}

func newStaticPageFixture(t *testing.T) *staticPageFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := testdb.Open(t, filepath.Join(dir, "static.db")+"?_foreign_keys=ON&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Company{}, &database.Domain{}, &database.Identifier{},
		&database.CampaignRecipient{}, &database.Asset{}, &database.AssetHeader{},
		&database.AllowDeny{}, &database.AssetAllowDeny{}, &database.Option{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, d := range []*database.Domain{
		{
			ID: uuid.New(), Name: "site.test", Type: "regular", HostWebsite: true,
			PageContent:         "ok {{.Domain}} {{.BaseURL}} {{.URL}}",
			PageNotFoundContent: "nf {{.Domain}} {{.BaseURL}} {{.URL}}",
		},
		{
			ID: uuid.New(), Name: "broken.test", Type: "regular", HostWebsite: true,
			PageContent: "{{ .Missing", PageNotFoundContent: "{{ .Missing",
		},
	} {
		if err := db.Create(d).Error; err != nil {
			t.Fatalf("create domain: %v", err)
		}
	}
	s := &Server{
		db:            db,
		logger:        zap.NewNop().Sugar(),
		staticPath:    filepath.Join(dir, "assets"),
		ja4Middleware: &middleware.JA4Middleware{},
		proxyServer: proxy.NewProxyHandler(
			zap.NewNop().Sugar(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
			&repository.Option{DB: db}, nil, nil, utils.IPTrust{},
		),
		repositories: &Repositories{
			Identifier:        &repository.Identifier{DB: db},
			CampaignRecipient: &repository.CampaignRecipient{DB: db},
			Asset:             &repository.Asset{DB: db},
		},
	}
	r := gin.New()
	r.Use(s.Handler)
	r.NoRoute(s.handlerNotFound)
	return &staticPageFixture{t: t, router: r}
}

func (f *staticPageFixture) get(host, target string) *httptest.ResponseRecorder {
	f.t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = host
	f.router.ServeHTTP(w, req)
	return w
}

// TestDomainStaticPages checks the pages a domain serves for its own website:
// the page on /, and the not found page on any other path, with the template
// variables they get
func TestDomainStaticPages(t *testing.T) {
	f := newStaticPageFixture(t)

	w := f.get("site.test", "/")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("page: status %d, type %q", w.Code, w.Header().Get("Content-Type"))
	}
	if want := "ok site.test https://site.test/ https://site.test/"; w.Body.String() != want {
		t.Fatalf("page body = %q, want %q", w.Body.String(), want)
	}

	w = f.get("site.test", "/missing?a=1")
	if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("not found: status %d, type %q", w.Code, w.Header().Get("Content-Type"))
	}
	if want := "nf site.test https://site.test/ /missing?a=1"; w.Body.String() != want {
		t.Fatalf("not found body = %q, want %q", w.Body.String(), want)
	}

	// a template that does not parse is answered with a server error and no page
	for _, target := range []string{"/", "/missing"} {
		w = f.get("broken.test", target)
		if w.Code != http.StatusInternalServerError || w.Body.Len() != 0 {
			t.Fatalf("broken %s: status %d, body %q", target, w.Code, w.Body.String())
		}
	}

	// a host that is not a domain gets no page
	if w = f.get("unknown.test", "/"); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "site.test") {
		t.Fatalf("unknown host: status %d, body %q", w.Code, w.Body.String())
	}
}

// TestHandlerNotFoundServesDomainTemplate checks the fallback not found
// handler fills the template variables of the domain not found page
func TestHandlerNotFoundServesDomainTemplate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "nf.db")+"?_foreign_keys=ON&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.Company{}, &database.Domain{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for name, content := range map[string]string{
		"site.test":   "nf {{.Domain}} {{.BaseURL}} {{.URL}}",
		"broken.test": "{{ .Missing",
	} {
		if err := db.Create(&database.Domain{ID: uuid.New(), Name: name, Type: "regular", PageNotFoundContent: content}).Error; err != nil {
			t.Fatalf("create domain: %v", err)
		}
	}
	s := &Server{db: db, logger: zap.NewNop().Sugar()}

	for host, want := range map[string]struct {
		status int
		body   string
	}{
		"site.test":   {http.StatusNotFound, "nf site.test https://site.test/ /nothing?x=1"},
		"broken.test": {http.StatusInternalServerError, ""},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/nothing?x=1", nil)
		c.Request.Host = host
		s.handlerNotFound(c)
		if got := c.Writer.Status(); got != want.status {
			t.Errorf("%s: status = %d, want %d", host, got, want.status)
		}
		if w.Body.String() != want.body {
			t.Errorf("%s: body = %q, want %q", host, w.Body.String(), want.body)
		}
		if want.status == http.StatusNotFound && w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s: content type = %q", host, w.Header().Get("Content-Type"))
		}
	}
}
