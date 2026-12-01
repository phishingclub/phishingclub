package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/database/dbengine"
	"github.com/phishingclub/phishingclub/testdb"
)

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
