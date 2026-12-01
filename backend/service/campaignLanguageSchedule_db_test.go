package service

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
)

// newLanguagePoolFixture is the pool fixture with the email table, so the
// emails of language rows can be checked
func newLanguagePoolFixture(t *testing.T) *poolFixture {
	t.Helper()
	f := newPoolFixture(t, testdb.AutoMigrate(&database.Email{}))
	return f
}

// languageEmail stores an email with a marker in its body and subject
func (f *poolFixture) languageEmail(marker string, subject string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	if subject == "" {
		subject = "subject " + marker
	}
	if err := f.db.Create(&database.Email{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "email " + marker + " " + id.String()[:8],
		Content: "body " + marker, MailFrom: "bounce@" + marker + ".test", From: "a@" + marker + ".test", Subject: subject,
	}).Error; err != nil {
		f.t.Fatalf("insert email: %v", err)
	}
	return id
}

// languageTemplate stores a pool template written in language with one usable
// language row for each code
func (f *poolFixture) languageTemplate(language string, codes ...string) uuid.UUID {
	f.t.Helper()
	id := f.template(templateOpts{})
	if err := f.db.Model(&database.CampaignTemplate{}).Where("id = ?", id).Update("language", language).Error; err != nil {
		f.t.Fatalf("set template language: %v", err)
	}
	for _, code := range codes {
		f.languageRow(id, code, f.languageEmail(code, ""), true)
	}
	return id
}

func (f *poolFixture) languageRow(templateID uuid.UUID, code string, emailID uuid.UUID, usable bool) {
	f.t.Helper()
	rowID := uuid.New()
	if err := f.db.Create(&database.CampaignTemplateLanguage{
		ID: &rowID, CreatedAt: &f.now, UpdatedAt: &f.now, CampaignTemplateID: &templateID,
		Language: code, EmailID: &emailID, IsUsable: usable,
	}).Error; err != nil {
		f.t.Fatalf("insert language row: %v", err)
	}
}

// countryGroup stores a group with one recipient per country entry and
// returns the recipient ids in the same order
func (f *poolFixture) countryGroup(countries ...string) (uuid.UUID, []uuid.UUID) {
	f.t.Helper()
	groupID := f.group(nil)
	return groupID, f.addCountries(groupID, countries...)
}

func (f *poolFixture) addCountries(groupID uuid.UUID, countries ...string) []uuid.UUID {
	f.t.Helper()
	ids := []uuid.UUID{}
	for _, c := range countries {
		rid := uuid.New()
		email := rid.String() + "@country.test"
		if err := f.db.Create(&database.Recipient{
			ID: &rid, CreatedAt: &f.now, UpdatedAt: &f.now, Email: &email, Country: c,
		}).Error; err != nil {
			f.t.Fatalf("insert recipient: %v", err)
		}
		if err := f.db.Create(&database.RecipientGroupRecipient{RecipientID: &rid, RecipientGroupID: &groupID}).Error; err != nil {
			f.t.Fatalf("insert group member: %v", err)
		}
		ids = append(ids, rid)
	}
	return ids
}

// route turns language routing on for a stored campaign
func (f *poolFixture) route(campaignID uuid.UUID, routeBy string, fallback string, routes map[string]string) {
	f.t.Helper()
	normalized, err := model.NormalizeLanguageRoutes(routes)
	if err != nil {
		f.t.Fatalf("routes: %v", err)
	}
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID).Updates(map[string]any{
		"language_route_by": routeBy, "language_default": fallback,
	}).Error; err != nil {
		f.t.Fatalf("set routing: %v", err)
	}
	if err := f.db.Where("campaign_id = ?", campaignID).Delete(&database.CampaignLanguageRoute{}).Error; err != nil {
		f.t.Fatalf("clear routes: %v", err)
	}
	for key, code := range normalized {
		if err := f.db.Create(&database.CampaignLanguageRoute{CampaignID: &campaignID, MatchKey: key, Language: code}).Error; err != nil {
			f.t.Fatalf("insert route: %v", err)
		}
	}
}

// stamps returns the stamp of every row of a campaign by recipient, "<nil>"
// for a row with none
func (f *poolFixture) stamps(campaignID uuid.UUID) map[uuid.UUID]string {
	f.t.Helper()
	var rows []database.CampaignRecipient
	if err := f.db.Where("campaign_id = ?", campaignID).Find(&rows).Error; err != nil {
		f.t.Fatalf("read rows: %v", err)
	}
	out := map[uuid.UUID]string{}
	for _, r := range rows {
		v := "<nil>"
		if r.Language != nil {
			v = *r.Language
		}
		out[*r.RecipientID] = v
	}
	return out
}

var testCountryRoutes = map[string]string{
	"Denmark": "da",
	"germany": "de",
	// written in NFC, matched by a recipient written in NFD
	"Åland": "da",
}

// TestScheduleStampsLanguageOnEveryPath checks every insert path of a
// scheduled campaign stamps the routed language: the value is normalized
// (spaces, case, NFD input), and a value with no route or no value gets the
// default
func TestScheduleStampsLanguageOnEveryPath(t *testing.T) {
	countries := []string{"Denmark", " denmark ", "DENMARK", "Germany", "France", "", "Åland"}
	want := []string{"da", "da", "da", "de", "en", "en", "da"}
	for _, path := range []string{"spread", "daily slots", "single"} {
		t.Run(path, func(t *testing.T) {
			f := newLanguagePoolFixture(t)
			tmpl := f.languageTemplate("en", "da", "de")
			list, expect := countries, want
			if path == "single" {
				list, expect = []string{" GERMANY"}, []string{"de"}
			}
			groupID, recipients := f.countryGroup(list...)
			campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
			f.route(campaignID, model.LanguageRouteCountry, "en", testCountryRoutes)
			campaign := f.loadCampaign(campaignID, groupID)
			if path == "daily slots" {
				campaign.ConstraintWeekDays = nullable.NewNullableWithValue(*vo.NewCampaignWeekDaysMust(127))
				campaign.ConstraintStartTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("00:00"))
				campaign.ConstraintEndTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("23:00"))
				campaign.SendEndAt = nullable.NewNullableWithValue(f.now.Add(72 * time.Hour))
			}
			if err := f.svc.schedule(f.ctx, f.session, campaign); err != nil {
				t.Fatalf("schedule: %v", err)
			}
			got := f.stamps(campaignID)
			if len(got) != len(recipients) {
				t.Fatalf("got %d rows, want %d", len(got), len(recipients))
			}
			for i, rid := range recipients {
				if got[rid] != expect[i] {
					t.Errorf("%q: stamped %s, want %s", list[i], got[rid], expect[i])
				}
			}
		})
	}
}

// TestScheduleRoutingOffStampsTemplateLanguage checks a campaign without
// Language by stamps each row with its template language, and leaves rows of
// a template with no language set without a stamp
func TestScheduleRoutingOffStampsTemplateLanguage(t *testing.T) {
	f := newLanguagePoolFixture(t)
	german := f.languageTemplate("de")
	plain := f.template(templateOpts{})
	groupID := f.group([]string{"a", "a", "b", "b", "c", "c"})
	campaignID := f.campaign([]uuid.UUID{german, plain}, false, false)
	if err := f.svc.schedule(f.ctx, f.session, f.loadCampaign(campaignID, groupID)); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	byTemplate := f.templatesByRecipient(campaignID)
	stamps := f.stamps(campaignID)
	for rid, tid := range byTemplate {
		want := "<nil>"
		if tid == german {
			want = "de"
		}
		if stamps[rid] != want {
			t.Fatalf("row on %v stamped %s, want %s", tid, stamps[rid], want)
		}
	}
}

// TestScheduleRefusesLanguageAPoolTemplateLacks checks schedule refuses
// routing that picks a language one pool template can not send, before any
// row is written
func TestScheduleRefusesLanguageAPoolTemplateLacks(t *testing.T) {
	cases := map[string]struct {
		fallback string
		routes   map[string]string
		setup    func(f *poolFixture, other uuid.UUID)
		field    string
	}{
		"route code missing": {"en", map[string]string{"germany": "fr"}, nil, "languageRoutes"},
		"default missing":    {"fr", map[string]string{"germany": "de"}, nil, "languageDefault"},
		"row not usable":     {"en", map[string]string{"germany": "sv"}, func(f *poolFixture, other uuid.UUID) { f.languageRow(other, "sv", f.languageEmail("sv", ""), false) }, "languageRoutes"},
		"subject breaks": {"en", map[string]string{"germany": "fi"}, func(f *poolFixture, other uuid.UUID) {
			f.languageRow(other, "fi", f.languageEmail("fi", "{{.FirstName"), true)
		}, "languageRoutes"},
		"no template language": {"en", map[string]string{}, func(f *poolFixture, other uuid.UUID) {
			f.db.Model(&database.CampaignTemplate{}).Where("id = ?", other).Update("language", "")
		}, "languageRouteBy"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLanguagePoolFixture(t)
			full := f.languageTemplate("en", "de", "fr", "sv", "fi")
			other := f.languageTemplate("en", "de")
			if tc.setup != nil {
				tc.setup(f, other)
			}
			groupID, _ := f.countryGroup("Germany", "Denmark", "France")
			campaignID := f.campaign([]uuid.UUID{full, other}, false, false)
			f.route(campaignID, model.LanguageRouteCountry, tc.fallback, tc.routes)
			err := f.svc.schedule(f.ctx, f.session, f.loadCampaign(campaignID, groupID))
			if !isValidationError(err) || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("want a validation error on %s, got %v", tc.field, err)
			}
			if n := len(f.recipientsOf(campaignID)); n != 0 {
				t.Fatalf("a refused schedule wrote %d rows", n)
			}
		})
	}
}

// TestCreateAndUpdateRefuseLanguageAPoolTemplateLacks checks the campaign
// create and update refuse routing that picks a language a pool template
// can not send, naming the template
func TestCreateAndUpdateRefuseLanguageAPoolTemplateLacks(t *testing.T) {
	f := newLanguagePoolFixture(t)
	full := f.languageTemplate("en", "de")
	partial := f.languageTemplate("en")
	groupID, _ := f.countryGroup("Germany")
	create := &model.Campaign{
		Name:              nullable.NewNullableWithValue(*vo.NewString64Must("language campaign")),
		SortField:         nullable.NewNullableWithValue(*vo.NewCampaignSortFieldMust("email")),
		SortOrder:         nullable.NewNullableWithValue(*vo.NewCampaignSendingOrderMust("asc")),
		SendStartAt:       nullable.NewNullableWithValue(f.now.Add(2 * time.Hour)),
		SendEndAt:         nullable.NewNullableWithValue(f.now.Add(4 * time.Hour)),
		TemplateIDs:       nullable.NewNullableWithValue([]*uuid.UUID{&full, &partial}),
		RecipientGroupIDs: nullable.NewNullableWithValue([]*uuid.UUID{&groupID}),
		LanguageRouteBy:   nullable.NewNullableWithValue(model.LanguageRouteCountry),
		LanguageDefault:   nullable.NewNullableWithValue("en"),
		LanguageRoutes:    nullable.NewNullableWithValue(map[string]string{"Germany": "de"}),
	}
	_, err := f.svc.Create(f.ctx, f.session, create)
	if !isValidationError(err) || !strings.Contains(err.Error(), "German") {
		t.Fatalf("create: want a refusal naming German, got %v", err)
	}
	var count int64
	f.db.Model(&database.Campaign{}).Count(&count)
	if count != 0 {
		t.Fatalf("a refused create stored %d campaigns", count)
	}

	// a self managed campaign on the full template takes the routes, a pool
	// change that adds the partial template is refused
	campaignID, campaign, groupID := f.selfManagedWithDepartments([]uuid.UUID{full}, []string{"x"})
	incoming := selfManagedUpdate(campaign, groupID)
	incoming.LanguageRouteBy = nullable.NewNullableWithValue(model.LanguageRouteCountry)
	incoming.LanguageDefault = nullable.NewNullableWithValue("en")
	incoming.LanguageRoutes = nullable.NewNullableWithValue(map[string]string{"germany": "de"})
	if err := f.svc.UpdateByID(f.ctx, f.session, &campaignID, incoming); err != nil {
		t.Fatalf("update with routes the pool has: %v", err)
	}
	if err := f.updatePool(campaignID, campaign, groupID, full, partial); !isValidationError(err) || !strings.Contains(err.Error(), "German") {
		t.Fatalf("pool change: want a refusal naming German, got %v", err)
	}
	pool, err := f.svc.CampaignRepository.GetTemplatePoolIDs(f.ctx, &campaignID)
	if err != nil || len(pool) != 1 || pool[0] != full {
		t.Fatalf("a refused update changed the pool: %v %v", pool, err)
	}
}

// TestSelfManagedAdditionsKeepExistingStamps checks a reschedule of a self
// managed campaign stamps only the new recipients, with the routes as they
// are now, and never changes a stamp already written
func TestSelfManagedAdditionsKeepExistingStamps(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "da", "de")
	groupID, first := f.countryGroup("Denmark", "Germany")
	campaignID := f.campaign([]uuid.UUID{tmpl}, true, false)
	f.route(campaignID, model.LanguageRouteCountry, "en", map[string]string{"denmark": "da", "germany": "de"})
	campaign := f.loadCampaign(campaignID, groupID)
	campaign.SendStartAt.SetNull()
	campaign.SendEndAt.SetNull()
	if err := f.svc.schedule(f.ctx, f.session, campaign); err != nil {
		t.Fatalf("first schedule: %v", err)
	}
	// Denmark now routes to German, a live change that must not re route the
	// planned rows
	f.route(campaignID, model.LanguageRouteCountry, "en", map[string]string{"denmark": "de", "germany": "de"})
	added := f.addCountries(groupID, "Denmark")
	campaign = f.loadCampaign(campaignID, groupID)
	campaign.SendStartAt.SetNull()
	campaign.SendEndAt.SetNull()
	if err := f.svc.schedule(f.ctx, f.session, campaign); err != nil {
		t.Fatalf("second schedule: %v", err)
	}
	stamps := f.stamps(campaignID)
	if stamps[first[0]] != "da" || stamps[first[1]] != "de" {
		t.Fatalf("existing stamps changed: %v", stamps)
	}
	if stamps[added[0]] != "de" {
		t.Fatalf("new recipient stamped %s, want de", stamps[added[0]])
	}
}

// selfManagedScheduled stores a self managed campaign on pool, sets its
// routing when routeBy is set and schedules it
func (f *poolFixture) selfManagedScheduled(pool []uuid.UUID, groupID uuid.UUID, anonymous bool, routeBy string, routes map[string]string) (uuid.UUID, *model.Campaign) {
	f.t.Helper()
	campaignID := f.campaign(pool, true, anonymous)
	if routeBy != "" {
		f.route(campaignID, routeBy, "en", routes)
	}
	campaign := f.loadCampaign(campaignID, groupID)
	campaign.SendStartAt.SetNull()
	campaign.SendEndAt.SetNull()
	if err := f.svc.schedule(f.ctx, f.session, campaign); err != nil {
		f.t.Fatalf("schedule: %v", err)
	}
	return campaignID, campaign
}

func (f *poolFixture) clearStamp(recipientID uuid.UUID) {
	f.t.Helper()
	if err := f.db.Model(&database.CampaignRecipient{}).
		Where("recipient_id = ?", recipientID.String()).
		Update("language", nil).Error; err != nil {
		f.t.Fatalf("clear stamp: %v", err)
	}
}

// TestPoolMoveKeepsRoutedLanguage checks that with Language by on a self
// managed pool change keeps the language of moved rows, stamps rows with no
// language with the language of the template they had in the same write, and
// refuses a move to a template without a moved row's language
func TestPoolMoveKeepsRoutedLanguage(t *testing.T) {
	f := newLanguagePoolFixture(t)
	english := f.languageTemplate("en", "de", "da")
	german := f.languageTemplate("de", "en")
	groupID, recipients := f.countryGroup("Denmark", "Germany", "Germany")
	campaignID, campaign := f.selfManagedScheduled([]uuid.UUID{english}, groupID, false,
		model.LanguageRouteCountry, map[string]string{"denmark": "da", "germany": "de"})
	// a row planned before languages existed
	f.clearStamp(recipients[2])
	// Danish is no longer routed, so the routes fit German, but the Danish row
	// would move to a template without Danish
	f.route(campaignID, model.LanguageRouteCountry, "en", map[string]string{"germany": "de"})
	campaign = f.loadCampaign(campaignID, groupID)
	err := f.updatePool(campaignID, campaign, groupID, german)
	if !isValidationError(err) || !strings.Contains(err.Error(), "can not move") {
		t.Fatalf("move of a Danish row to German: want a refusal of the move, got %v", err)
	}
	if got := f.stamps(campaignID)[recipients[2]]; got != "<nil>" {
		t.Fatalf("a refused change stamped a row: %s", got)
	}
	// the Danish row was sent to, so it stays and nothing blocks the move
	if err := f.db.Model(&database.CampaignRecipient{}).Where("recipient_id = ?", recipients[0].String()).
		Update("sent_at", utils.NowRFC3339UTC()).Error; err != nil {
		t.Fatalf("mark sent: %v", err)
	}
	if err := f.updatePool(campaignID, campaign, groupID, german); err != nil {
		t.Fatalf("move to German: %v", err)
	}
	templates := f.templatesByRecipient(campaignID)
	if templates[recipients[0]] != english || templates[recipients[1]] != german || templates[recipients[2]] != german {
		t.Fatalf("templates after the move: %v", templates)
	}
	stamps := f.stamps(campaignID)
	want := map[uuid.UUID]string{recipients[0]: "da", recipients[1]: "de", recipients[2]: "en"}
	for rid, code := range want {
		if stamps[rid] != code {
			t.Fatalf("after the move %v is %s, want %s", rid, stamps[rid], code)
		}
	}
}

// TestPoolMoveRoutingOffFollowsTemplate checks that with Language by off a
// pool whose templates are in different languages can still lose a template:
// the moved rows get the language of their new template, also in an
// anonymous self managed campaign where everyone moves and in a scheduled
// campaign that is made again
func TestPoolMoveRoutingOffFollowsTemplate(t *testing.T) {
	t.Run("self managed", func(t *testing.T) {
		f := newLanguagePoolFixture(t)
		english := f.languageTemplate("en")
		danish := f.languageTemplate("da")
		groupID := f.group([]string{"x", "x", "y", "y"})
		campaignID, campaign := f.selfManagedScheduled([]uuid.UUID{english, danish}, groupID, false, "", nil)
		before := f.templatesByRecipient(campaignID)
		for rid, tid := range before {
			if want := map[uuid.UUID]string{english: "en", danish: "da"}[tid]; f.stamps(campaignID)[rid] != want {
				t.Fatalf("row on %v not stamped %s", tid, want)
			}
		}
		// a row planned before languages existed on the Danish template
		for rid, tid := range before {
			if tid == danish {
				f.clearStamp(rid)
				break
			}
		}
		if err := f.updatePool(campaignID, campaign, groupID, english); err != nil {
			t.Fatalf("remove the Danish template: %v", err)
		}
		stamps := f.stamps(campaignID)
		for rid, tid := range f.templatesByRecipient(campaignID) {
			if tid != english || stamps[rid] != "en" {
				t.Fatalf("row %v on %v stamped %s, want English", rid, tid, stamps[rid])
			}
		}
	})
	t.Run("anonymous self managed", func(t *testing.T) {
		f := newLanguagePoolFixture(t)
		english := f.languageTemplate("en")
		danish := f.languageTemplate("da")
		groupID, recipients := f.countryGroup("Denmark", "Denmark")
		campaignID, campaign := f.selfManagedScheduled([]uuid.UUID{danish}, groupID, true, "", nil)
		// a sent row moves too in an anonymous campaign
		f.db.Model(&database.CampaignRecipient{}).Where("recipient_id = ?", recipients[0].String()).
			Update("sent_at", utils.NowRFC3339UTC())
		if err := f.updatePool(campaignID, campaign, groupID, english); err != nil {
			t.Fatalf("switch template: %v", err)
		}
		stamps := f.stamps(campaignID)
		for rid, tid := range f.templatesByRecipient(campaignID) {
			if tid != english || stamps[rid] != "en" {
				t.Fatalf("row %v on %v stamped %s, want English", rid, tid, stamps[rid])
			}
		}
	})
	t.Run("scheduled rebuild", func(t *testing.T) {
		f := newLanguagePoolFixture(t)
		english := f.languageTemplate("en")
		danish := f.languageTemplate("da")
		groupID := f.group([]string{"x", "x", "y", "y"})
		campaignID := f.campaign([]uuid.UUID{english, danish}, false, false)
		campaign := f.loadCampaign(campaignID, groupID)
		if err := f.svc.schedule(f.ctx, f.session, campaign); err != nil {
			t.Fatalf("schedule: %v", err)
		}
		incoming := &model.Campaign{
			Name:              campaign.Name,
			SortField:         campaign.SortField,
			SortOrder:         campaign.SortOrder,
			SendStartAt:       campaign.SendStartAt,
			SendEndAt:         campaign.SendEndAt,
			RecipientGroupIDs: nullable.NewNullableWithValue([]*uuid.UUID{&groupID}),
			TemplateIDs:       nullable.NewNullableWithValue([]*uuid.UUID{&english}),
		}
		if err := f.svc.UpdateByID(f.ctx, f.session, &campaignID, incoming); err != nil {
			t.Fatalf("remove the Danish template: %v", err)
		}
		stamps := f.stamps(campaignID)
		if len(stamps) != 4 {
			t.Fatalf("rebuilt %d rows, want 4", len(stamps))
		}
		for rid, tid := range f.templatesByRecipient(campaignID) {
			if tid != english || stamps[rid] != "en" {
				t.Fatalf("row %v on %v stamped %s, want English", rid, tid, stamps[rid])
			}
		}
	})
}

// TestSelfManagedRoutingChangeRestampsUnsent checks an update of a self
// managed campaign that changes Language by, the default or the routes gives
// the rows not sent yet the new language, and leaves rows that are sent, have
// an event or are claimed by a sender with the language they had. An update
// that does not change the routing changes no stamp.
func TestSelfManagedRoutingChangeRestampsUnsent(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "da", "de")
	groupID, r := f.countryGroup("Denmark", "Denmark", "Denmark", "Denmark", "Germany")
	campaignID, campaign := f.selfManagedScheduled([]uuid.UUID{tmpl}, groupID, false,
		model.LanguageRouteCountry, map[string]string{"denmark": "da"})
	set := func(recipientID uuid.UUID, column string, v any) {
		t.Helper()
		if err := f.db.Model(&database.CampaignRecipient{}).Where("recipient_id = ?", recipientID.String()).
			Update(column, v).Error; err != nil {
			t.Fatal(err)
		}
	}
	set(r[0], "sent_at", utils.NowRFC3339UTC())
	f.event(campaignID, r[1], data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED)
	set(r[2], "last_attempt_at", utils.NowRFC3339UTC())
	check := func(when string, want ...string) {
		t.Helper()
		stamps := f.stamps(campaignID)
		for i, code := range want {
			if stamps[r[i]] != code {
				t.Fatalf("%s: recipient %d is %s, want %s (all %v)", when, i, stamps[r[i]], code, stamps)
			}
		}
	}
	check("scheduled", "da", "da", "da", "da", "en")

	update := func(routeBy string, fallback string, routes map[string]string) {
		t.Helper()
		incoming := selfManagedUpdate(f.loadCampaign(campaignID, groupID), groupID)
		incoming.LanguageRouteBy = nullable.NewNullableWithValue(routeBy)
		incoming.LanguageDefault = nullable.NewNullableWithValue(fallback)
		incoming.LanguageRoutes = nullable.NewNullableWithValue(routes)
		if err := f.svc.UpdateByID(f.ctx, f.session, &campaignID, incoming); err != nil {
			t.Fatalf("update routing: %v", err)
		}
	}
	update(model.LanguageRouteCountry, "en", map[string]string{"denmark": "de", "germany": "de"})
	check("routes changed", "da", "da", "da", "de", "de")
	update(model.LanguageRouteCountry, "da", map[string]string{"denmark": "de"})
	check("default changed", "da", "da", "da", "de", "da")
	// routing off: the rows get the template language
	update("", "", map[string]string{})
	check("routing off", "da", "da", "da", "en", "en")

	// an update that leaves the routing as it is changes no stamp
	set(r[3], "language", "de")
	if err := f.svc.UpdateByID(f.ctx, f.session, &campaignID, selfManagedUpdate(campaign, groupID)); err != nil {
		t.Fatalf("update without routing: %v", err)
	}
	update("", "", map[string]string{})
	check("routing unchanged", "da", "da", "da", "de", "en")
}

// TestLateScheduleBrokenLanguageClosesCampaign checks a late scheduled
// campaign whose routed language email no longer parses is closed with the
// reason when its schedule time comes, not left pending. An anonymous
// campaign's reason does not name the language.
func TestLateScheduleBrokenLanguageClosesCampaign(t *testing.T) {
	for _, event := range []string{data.EVENT_CAMPAIGN_PENDING_SCHEDULE, data.EVENT_CAMPAIGN_CLOSED} {
		if cache.EventIDByName[event] == nil {
			id := uuid.New()
			cache.EventIDByName[event] = &id
			cache.EventNameByID[id.String()] = event
		}
	}
	run := func(anonymous bool) string {
		f := newLanguagePoolFixture(t)
		tmpl := f.languageTemplate("en", "de")
		var row database.CampaignTemplateLanguage
		if err := f.db.Where("campaign_template_id = ? AND language = ?", tmpl.String(), "de").First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Model(&database.Email{}).Where("id = ?", row.EmailID.String()).
			Update("subject", "Hallo {{.FirstName").Error; err != nil {
			t.Fatal(err)
		}
		groupID, _ := f.countryGroup("Germany", "Denmark")
		campaignID := f.campaign([]uuid.UUID{tmpl}, false, anonymous)
		f.route(campaignID, model.LanguageRouteCountry, "en", map[string]string{"germany": "de"})
		if err := f.db.Create(&database.CampaignRecipientGroup{CampaignID: &campaignID, RecipientGroupID: &groupID}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID.String()).Updates(map[string]any{
			"schedule_at":      utils.RFC3339UTC(f.now.Add(-time.Minute)),
			"notable_event_id": cache.EventIDByName[data.EVENT_CAMPAIGN_PENDING_SCHEDULE].String(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.svc.SchedulePendingCampaigns(f.ctx, f.session); err != nil {
			t.Fatalf("schedule pending: %v", err)
		}
		var stored database.Campaign
		if err := f.db.Where("id = ?", campaignID.String()).First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.ClosedAt == nil {
			t.Fatal("a late scheduled campaign with a broken language must be closed")
		}
		var rows int64
		f.db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", campaignID.String()).Count(&rows)
		if rows != 0 {
			t.Fatalf("no row may be scheduled, got %d", rows)
		}
		var event database.CampaignEvent
		if err := f.db.Where("campaign_id = ? AND event_id = ?", campaignID.String(),
			cache.EventIDByName[data.EVENT_CAMPAIGN_CLOSED].String()).First(&event).Error; err != nil {
			t.Fatalf("close event: %v", err)
		}
		return event.Data
	}
	if reason := run(false); !strings.Contains(reason, "could not be scheduled") || !strings.Contains(reason, "German") {
		t.Fatalf("named close reason: %q", reason)
	}
	if reason := run(true); !strings.Contains(reason, "could not be scheduled") || strings.Contains(reason, "German") {
		t.Fatalf("anonymous close reason must not name the language: %q", reason)
	}
}

// lateRecipient holds the fields a late schedule test sets on a recipient
type lateRecipient struct {
	department string
	country    string
	language   *string
}

// lateMember stores a recipient with the given fields, in the static group
// when staticGroup is not nil, and returns its id
func (f *poolFixture) lateMember(staticGroup *uuid.UUID, r lateRecipient) uuid.UUID {
	f.t.Helper()
	rid := uuid.New()
	email := rid.String() + "@late.test"
	if err := f.db.Create(&database.Recipient{
		ID: &rid, CreatedAt: &f.now, UpdatedAt: &f.now, Email: &email,
		Department: r.department, Country: r.country, Language: r.language,
	}).Error; err != nil {
		f.t.Fatalf("insert recipient: %v", err)
	}
	if staticGroup != nil {
		if err := f.db.Create(&database.RecipientGroupRecipient{RecipientID: &rid, RecipientGroupID: staticGroup}).Error; err != nil {
			f.t.Fatalf("insert group member: %v", err)
		}
	}
	return rid
}

// dynamicGroup stores a dynamic group that matches field = value
func (f *poolFixture) dynamicGroup(field string, value string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	if err := f.db.Create(&database.RecipientGroup{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "dynamic " + id.String(),
		IsDynamic: true, FilterField: field, FilterValue: value,
	}).Error; err != nil {
		f.t.Fatalf("insert dynamic group: %v", err)
	}
	return id
}

// setRecipient changes columns of a stored recipient
func (f *poolFixture) setRecipient(id uuid.UUID, values map[string]any) {
	f.t.Helper()
	if err := f.db.Model(&database.Recipient{}).Where("id = ?", id).Updates(values).Error; err != nil {
		f.t.Fatalf("update recipient: %v", err)
	}
}

// lateCampaign links the campaign to the group and makes it wait for a late
// schedule an hour from now, as a campaign saved with a schedule time does
func (f *poolFixture) lateCampaign(campaignID uuid.UUID, groupID uuid.UUID) {
	f.t.Helper()
	for _, event := range []string{data.EVENT_CAMPAIGN_PENDING_SCHEDULE, data.EVENT_CAMPAIGN_CLOSED} {
		if cache.EventIDByName[event] == nil {
			id := uuid.New()
			cache.EventIDByName[event] = &id
			cache.EventNameByID[id.String()] = event
		}
	}
	if err := f.db.Create(&database.CampaignRecipientGroup{CampaignID: &campaignID, RecipientGroupID: &groupID}).Error; err != nil {
		f.t.Fatalf("link group: %v", err)
	}
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID.String()).Updates(map[string]any{
		"schedule_at":      utils.RFC3339UTC(f.now.Add(time.Hour)),
		"send_start_at":    utils.RFC3339UTC(f.now.Add(2 * time.Hour)),
		"send_end_at":      utils.RFC3339UTC(f.now.Add(6 * time.Hour)),
		"notable_event_id": cache.EventIDByName[data.EVENT_CAMPAIGN_PENDING_SCHEDULE].String(),
	}).Error; err != nil {
		f.t.Fatalf("set schedule: %v", err)
	}
	// the task before the schedule time writes nothing
	f.runLateSchedule()
	if rows := f.stamps(campaignID); len(rows) != 0 {
		f.t.Fatalf("a campaign before its schedule time got %d rows", len(rows))
	}
}

// makeDue moves the schedule time of the campaign into the past and runs the
// task the task runner calls every tick
func (f *poolFixture) makeDue(campaignID uuid.UUID) {
	f.t.Helper()
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", campaignID.String()).
		Update("schedule_at", utils.RFC3339UTC(f.now.Add(-time.Minute))).Error; err != nil {
		f.t.Fatalf("make due: %v", err)
	}
	f.runLateSchedule()
	var stored database.Campaign
	if err := f.db.Where("id = ?", campaignID.String()).First(&stored).Error; err != nil {
		f.t.Fatalf("read campaign: %v", err)
	}
	if stored.ClosedAt != nil {
		f.t.Fatal("the late scheduled campaign was closed")
	}
	if stored.ScheduleAt != nil {
		f.t.Fatal("the late scheduled campaign still waits for a schedule")
	}
}

func (f *poolFixture) runLateSchedule() {
	f.t.Helper()
	if err := f.svc.SchedulePendingCampaigns(f.ctx, f.session); err != nil {
		f.t.Fatalf("schedule pending: %v", err)
	}
}

// checkStamps compares the stamps of a campaign with want exactly: every
// wanted recipient has a row with the wanted stamp and no other row exists
func checkStamps(t *testing.T, name string, got map[uuid.UUID]string, want map[uuid.UUID]string) {
	t.Helper()
	for rid, code := range want {
		stamp, ok := got[rid]
		if !ok {
			t.Errorf("%s: recipient %s has no row", name, rid)
			continue
		}
		if stamp != code {
			t.Errorf("%s: recipient %s stamped %s, want %s", name, rid, stamp, code)
		}
	}
	for rid, stamp := range got {
		if _, ok := want[rid]; !ok {
			t.Errorf("%s: recipient %s got a row (%s) and should not", name, rid, stamp)
		}
	}
}

// TestLateDynamicScheduleLanguageByCountry checks a late scheduled campaign on
// a dynamic group with Language by Country takes the country of each member
// and the members of the group as they are at schedule time
func TestLateDynamicScheduleLanguageByCountry(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "da", "de")
	groupID := f.dynamicGroup("department", "Sales")
	moves := f.lateMember(nil, lateRecipient{department: "Sales", country: "Denmark"})
	stays := f.lateMember(nil, lateRecipient{department: "Sales", country: "Germany"})
	leaves := f.lateMember(nil, lateRecipient{department: "Sales", country: "Denmark"})
	joins := f.lateMember(nil, lateRecipient{department: "IT", country: "Germany"})
	unrouted := f.lateMember(nil, lateRecipient{department: "Sales", country: "Germany"})
	campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
	f.route(campaignID, model.LanguageRouteCountry, "en", map[string]string{"denmark": "da", "germany": "de"})
	f.lateCampaign(campaignID, groupID)

	f.setRecipient(moves, map[string]any{"country": "Germany"})
	f.setRecipient(leaves, map[string]any{"department": "IT"})
	f.setRecipient(joins, map[string]any{"department": "Sales"})
	f.setRecipient(unrouted, map[string]any{"country": "France"})
	added := f.lateMember(nil, lateRecipient{department: "Sales", country: "Denmark"})
	f.makeDue(campaignID)

	checkStamps(t, "dynamic by country", f.stamps(campaignID), map[uuid.UUID]string{
		moves: "de", stays: "de", joins: "de", unrouted: "en", added: "da",
	})
}

// TestLateDynamicScheduleLanguageByLanguage checks a late scheduled campaign
// on a dynamic group with Language by Language: the language of each member at
// schedule time is stamped, a language the templates lack gets the default,
// and members who join or leave the group in between are counted as they
// are at schedule time. The group filters on language itself, so a language
// change also moves a member in or out.
func TestLateDynamicScheduleLanguageByLanguage(t *testing.T) {
	f := newLanguagePoolFixture(t)
	full := f.languageTemplate("en", "da", "de", "fr")
	partial := f.languageTemplate("en", "da", "de")

	// a group on department: changes of language keep the member
	byDepartment := f.dynamicGroup("department", "Sales")
	toGerman := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("da")})
	toFrench := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("da")})
	toItalian := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("de")})
	cleared := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("de")})
	gained := f.lateMember(nil, lateRecipient{department: "Sales"})
	leaves := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("da")})
	joins := f.lateMember(nil, lateRecipient{department: "IT", language: strPtr("de")})
	campaignID := f.campaign([]uuid.UUID{full, partial}, false, false)
	f.route(campaignID, model.LanguageRouteLanguage, "en", nil)
	f.lateCampaign(campaignID, byDepartment)

	f.setRecipient(toGerman, map[string]any{"language": "de"})
	// French is on one template only, so it falls back to the default
	f.setRecipient(toFrench, map[string]any{"language": "fr"})
	// no template has Italian
	f.setRecipient(toItalian, map[string]any{"language": "it"})
	f.setRecipient(cleared, map[string]any{"language": nil})
	f.setRecipient(gained, map[string]any{"language": "da"})
	f.setRecipient(leaves, map[string]any{"department": "IT"})
	f.setRecipient(joins, map[string]any{"department": "Sales"})
	added := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("de")})
	f.makeDue(campaignID)
	checkStamps(t, "dynamic on department", f.stamps(campaignID), map[uuid.UUID]string{
		toGerman: "de", toFrench: "en", toItalian: "en", cleared: "en",
		gained: "da", joins: "de", added: "de",
	})

	// a group on language: a member who changes language leaves, and one who
	// takes the language joins
	g := newLanguagePoolFixture(t)
	tmpl := g.languageTemplate("en", "da", "de")
	danes := g.dynamicGroup("language", "da")
	stays := g.lateMember(nil, lateRecipient{language: strPtr("da")})
	becomesGerman := g.lateMember(nil, lateRecipient{language: strPtr("da")})
	becomesDane := g.lateMember(nil, lateRecipient{language: strPtr("de")})
	noneToDane := g.lateMember(nil, lateRecipient{})
	campaign2 := g.campaign([]uuid.UUID{tmpl}, false, false)
	g.route(campaign2, model.LanguageRouteLanguage, "en", nil)
	g.lateCampaign(campaign2, danes)

	g.setRecipient(becomesGerman, map[string]any{"language": "de"})
	g.setRecipient(becomesDane, map[string]any{"language": "da"})
	g.setRecipient(noneToDane, map[string]any{"language": "da"})
	g.makeDue(campaign2)
	checkStamps(t, "dynamic on language", g.stamps(campaign2), map[uuid.UUID]string{
		stays: "da", becomesDane: "da", noneToDane: "da",
	})
}

// TestLateDynamicScheduleSoftDeleted checks members deleted or disabled by
// SCIM between save and schedule time are left out of a dynamic group
func TestLateDynamicScheduleSoftDeleted(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "da")
	groupID := f.dynamicGroup("department", "Sales")
	kept := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("da")})
	deleted := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("da")})
	disabled := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("da")})
	campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
	f.route(campaignID, model.LanguageRouteLanguage, "en", nil)
	f.lateCampaign(campaignID, groupID)

	f.setRecipient(deleted, map[string]any{"deleted_at": f.now})
	f.setRecipient(disabled, map[string]any{"scim_soft_deleted_at": f.now})
	f.makeDue(campaignID)
	checkStamps(t, "soft deleted", f.stamps(campaignID), map[uuid.UUID]string{kept: "da"})
}

// TestLateStaticScheduleLanguage is the same for a static group: values at
// schedule time are used, a member taken out is left out and a member added
// is included, for Language by Language and Language by Country
func TestLateStaticScheduleLanguage(t *testing.T) {
	for _, routeBy := range []string{model.LanguageRouteLanguage, model.LanguageRouteCountry} {
		f := newLanguagePoolFixture(t)
		tmpl := f.languageTemplate("en", "da", "de")
		groupID := f.group(nil)
		changes := f.lateMember(&groupID, lateRecipient{country: "Denmark", language: strPtr("da")})
		toUnknown := f.lateMember(&groupID, lateRecipient{country: "Denmark", language: strPtr("da")})
		removed := f.lateMember(&groupID, lateRecipient{country: "Denmark", language: strPtr("da")})
		campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
		routes := map[string]string{"denmark": "da", "germany": "de"}
		if routeBy == model.LanguageRouteLanguage {
			routes = nil
		}
		f.route(campaignID, routeBy, "en", routes)
		f.lateCampaign(campaignID, groupID)

		f.setRecipient(changes, map[string]any{"country": "Germany", "language": "de"})
		// a language and a country the campaign has no route or template for
		f.setRecipient(toUnknown, map[string]any{"country": "Spain", "language": "es"})
		if err := f.db.Where("recipient_id = ? AND recipient_group_id = ?", removed, groupID).
			Delete(&database.RecipientGroupRecipient{}).Error; err != nil {
			t.Fatalf("remove member: %v", err)
		}
		added := f.lateMember(&groupID, lateRecipient{country: "Germany", language: strPtr("de")})
		f.makeDue(campaignID)
		checkStamps(t, "static by "+routeBy, f.stamps(campaignID), map[uuid.UUID]string{
			changes: "de", toUnknown: "en", added: "de",
		})
	}
}

// TestLateDynamicScheduleWithoutLanguages checks a campaign without language
// routing on a late dynamic schedule stamps the template language, or nothing
// when the template has none, whatever the recipients' language and country
func TestLateDynamicScheduleWithoutLanguages(t *testing.T) {
	for name, tc := range map[string]struct {
		templateLanguage string
		want             string
	}{
		"template with a language":    {"en", "en"},
		"template without a language": {"", "<nil>"},
	} {
		f := newLanguagePoolFixture(t)
		var tmpl uuid.UUID
		if tc.templateLanguage == "" {
			tmpl = f.template(templateOpts{})
		} else {
			tmpl = f.languageTemplate(tc.templateLanguage, "da", "de")
		}
		groupID := f.dynamicGroup("department", "Sales")
		changes := f.lateMember(nil, lateRecipient{department: "Sales", country: "Denmark", language: strPtr("da")})
		leaves := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("de")})
		joins := f.lateMember(nil, lateRecipient{department: "IT", country: "Germany"})
		campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
		f.lateCampaign(campaignID, groupID)

		f.setRecipient(changes, map[string]any{"country": "Germany", "language": "de"})
		f.setRecipient(leaves, map[string]any{"department": "IT"})
		f.setRecipient(joins, map[string]any{"department": "Sales", "language": "da"})
		f.makeDue(campaignID)
		checkStamps(t, name, f.stamps(campaignID), map[uuid.UUID]string{changes: tc.want, joins: tc.want})
		for _, row := range f.recipientsOf(campaignID) {
			if row.CampaignTemplateID == nil || *row.CampaignTemplateID != tmpl {
				t.Errorf("%s: row got template %v, want %s", name, row.CampaignTemplateID, tmpl)
			}
		}
	}
}

// breakLanguageEmail makes the email of a template language row fail to parse
func (f *poolFixture) breakLanguageEmail(templateID uuid.UUID, code string) {
	f.t.Helper()
	var row database.CampaignTemplateLanguage
	if err := f.db.Where("campaign_template_id = ? AND language = ?", templateID.String(), code).First(&row).Error; err != nil {
		f.t.Fatalf("read language row: %v", err)
	}
	if err := f.db.Model(&database.Email{}).Where("id = ?", row.EmailID.String()).
		Update("subject", "Hej {{.FirstName").Error; err != nil {
		f.t.Fatalf("break email: %v", err)
	}
}

// TestLanguageFieldLateScheduleChecksReachableOnly checks a late schedule
// with Language by Language checks the emails of the default and of the
// languages the new rows get: a broken Danish email does not stop a
// campaign where nobody has Danish, and closes it once a Dane joins
func TestLanguageFieldLateScheduleChecksReachableOnly(t *testing.T) {
	setup := func() (*poolFixture, uuid.UUID, uuid.UUID, uuid.UUID) {
		f := newLanguagePoolFixture(t)
		tmpl := f.languageTemplate("en", "da", "de")
		f.breakLanguageEmail(tmpl, "da")
		group := f.dynamicGroup("department", "Sales")
		german := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("de")})
		none := f.lateMember(nil, lateRecipient{department: "Sales"})
		campaignID := f.campaign([]uuid.UUID{tmpl}, false, false)
		f.route(campaignID, model.LanguageRouteLanguage, "en", nil)
		f.lateCampaign(campaignID, group)
		return f, campaignID, german, none
	}

	// nobody has Danish: scheduled, not closed
	f, campaignID, german, none := setup()
	// a recipient with a language no template has gets the default
	italian := f.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("it")})
	f.makeDue(campaignID)
	checkStamps(t, "no Danish", f.stamps(campaignID), map[uuid.UUID]string{
		german: "de", none: "en", italian: "en",
	})

	// a Dane joins before the schedule time: closed with the reason, no rows
	g, campaign2, _, _ := setup()
	g.lateMember(nil, lateRecipient{department: "Sales", language: strPtr("da")})
	if err := g.db.Model(&database.Campaign{}).Where("id = ?", campaign2.String()).
		Update("schedule_at", utils.RFC3339UTC(g.now.Add(-time.Minute))).Error; err != nil {
		t.Fatal(err)
	}
	g.runLateSchedule()
	var stored database.Campaign
	if err := g.db.Where("id = ?", campaign2.String()).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.ClosedAt == nil {
		t.Fatal("a campaign whose Danish recipient has a broken email must be closed")
	}
	if rows := g.stamps(campaign2); len(rows) != 0 {
		t.Fatalf("no row may be scheduled, got %d", len(rows))
	}
	var event database.CampaignEvent
	if err := g.db.Where("campaign_id = ? AND event_id = ?", campaign2.String(),
		cache.EventIDByName[data.EVENT_CAMPAIGN_CLOSED].String()).First(&event).Error; err != nil {
		t.Fatalf("close event: %v", err)
	}
	if !strings.Contains(event.Data, "Danish") {
		t.Fatalf("close reason must name Danish: %q", event.Data)
	}
}

// TestLanguageFieldSaveChecksReachableOnly checks the save of a campaign with
// Language by Language checks the emails of the default and of the languages
// the group members have, not of every language the templates can send
func TestLanguageFieldSaveChecksReachableOnly(t *testing.T) {
	f := newLanguagePoolFixture(t)
	tmpl := f.languageTemplate("en", "da", "de")
	f.breakLanguageEmail(tmpl, "da")
	groupID := f.group(nil)
	german := f.languageRecipient(groupID, strPtr("de"))
	none := f.languageRecipient(groupID, nil)
	campaignID, _ := f.selfManagedScheduled([]uuid.UUID{tmpl}, groupID, false, model.LanguageRouteLanguage, nil)
	checkStamps(t, "scheduled", f.stamps(campaignID), map[uuid.UUID]string{german: "de", none: "en"})

	update := func() error {
		t.Helper()
		return f.svc.UpdateByID(f.ctx, f.session, &campaignID, selfManagedUpdate(f.loadCampaign(campaignID, groupID), groupID))
	}
	if err := update(); err != nil {
		t.Fatalf("save with a broken email in a language nobody has refused: %v", err)
	}
	// a Dane in the group makes Danish reachable
	dane := f.languageRecipient(groupID, strPtr("da"))
	err := update()
	if !isValidationError(err) || !strings.Contains(err.Error(), "Danish") {
		t.Fatalf("save with a Danish recipient: want a refusal naming Danish, got %v", err)
	}
	if _, ok := f.stamps(campaignID)[dane]; ok {
		t.Fatal("the Dane must not get a row")
	}

	// a broken default is refused even when nobody has the default language
	f2 := newLanguagePoolFixture(t)
	tmpl2 := f2.languageTemplate("en", "en", "de")
	f2.breakLanguageEmail(tmpl2, "en")
	group2 := f2.group(nil)
	f2.languageRecipient(group2, strPtr("de"))
	if _, err := f2.svc.checkPoolLanguages(f2.ctx, nil, model.LanguageRouteLanguage, "en", nil, []uuid.UUID{tmpl2}, []string{"de"}); !isValidationError(err) || !strings.Contains(err.Error(), "English") {
		t.Fatalf("broken default: want a refusal naming English, got %v", err)
	}
}

// TestCheckStampEmails checks the languages a set of recipients gets are the
// ones whose emails are checked: a language that falls back to the default is
// not checked on its own
func TestCheckStampEmails(t *testing.T) {
	f := newLanguagePoolFixture(t)
	full := f.languageTemplate("en", "da", "de")
	partial := f.languageTemplate("en", "de")
	f.breakLanguageEmail(full, "da")
	l := &campaignLanguages{
		pool: []uuid.UUID{full, partial}, routeBy: model.LanguageRouteLanguage, fallback: "en",
		routes: map[string]string{}, memo: map[string]string{},
	}
	sets, err := f.svc.CampaignTemplateService.CampaignTemplateRepository.GetLanguageSetsByIDs(f.ctx, l.pool)
	if err != nil {
		t.Fatal(err)
	}
	l.sets = sets
	// Danish is not on the partial template, so a Dane gets English
	if err := f.svc.checkStampEmails(f.ctx, l, []string{"da", "de", "", "xx"}); err != nil {
		t.Fatalf("Danish falls back to English, its email is not used: %v", err)
	}
	l.pool = []uuid.UUID{full}
	l.sets = map[uuid.UUID]*repository.TemplateLanguageSet{full: sets[full]}
	l.memo = map[string]string{}
	if err := f.svc.checkStampEmails(f.ctx, l, []string{"de"}); err != nil {
		t.Fatalf("no Dane: %v", err)
	}
	if err := f.svc.checkStampEmails(f.ctx, l, []string{"de", "Danish"}); !isValidationError(err) || !strings.Contains(err.Error(), "Danish") {
		t.Fatalf("a Dane: want a refusal naming Danish, got %v", err)
	}
	// other routings are checked when the languages are read, not here
	l.routeBy = model.LanguageRouteCountry
	if err := f.svc.checkStampEmails(f.ctx, l, []string{"da"}); err != nil {
		t.Fatalf("country routing: %v", err)
	}
}

// TestScheduleRoutesByLanguageField checks Language by Language: a recipient
// gets their own language when every pool template can send it, else the
// default; no language or a language one template lacks gets the default
func TestScheduleRoutesByLanguageField(t *testing.T) {
	f := newLanguagePoolFixture(t)
	full := f.languageTemplate("en", "da", "de", "fr")
	partial := f.languageTemplate("en", "da", "de")
	broken := f.languageTemplate("en", "da", "de", "fr")
	// German of the third template is not usable, so German falls back too
	f.db.Model(&database.CampaignTemplateLanguage{}).
		Where("campaign_template_id = ? AND language = ?", broken, "de").Update("is_usable", false)
	groupID := f.group(nil)
	people := map[uuid.UUID]string{
		f.languageRecipient(groupID, strPtr("da")): "da",
		f.languageRecipient(groupID, strPtr("de")): "en",
		f.languageRecipient(groupID, strPtr("fr")): "en",
		f.languageRecipient(groupID, strPtr("en")): "en",
		f.languageRecipient(groupID, nil):          "en",
	}
	campaignID := f.campaign([]uuid.UUID{full, partial, broken}, false, false)
	f.route(campaignID, model.LanguageRouteLanguage, "en", nil)
	if err := f.svc.schedule(f.ctx, f.session, f.loadCampaign(campaignID, groupID)); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	stamps := f.stamps(campaignID)
	for rid, want := range people {
		if stamps[rid] != want {
			t.Errorf("stamped %s, want %s", stamps[rid], want)
		}
	}

	// one template: each recipient gets their own language
	f2 := newLanguagePoolFixture(t)
	only := f2.languageTemplate("en", "da", "de", "fr")
	group2 := f2.group(nil)
	dane, german := f2.languageRecipient(group2, strPtr("da")), f2.languageRecipient(group2, strPtr("de"))
	italian := f2.languageRecipient(group2, strPtr("it"))
	campaign2 := f2.campaign([]uuid.UUID{only}, false, false)
	f2.route(campaign2, model.LanguageRouteLanguage, "fr", nil)
	if err := f2.svc.schedule(f2.ctx, f2.session, f2.loadCampaign(campaign2, group2)); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	stamps = f2.stamps(campaign2)
	if stamps[dane] != "da" || stamps[german] != "de" || stamps[italian] != "fr" {
		t.Fatalf("stamps %s %s %s, want da de fr", stamps[dane], stamps[german], stamps[italian])
	}
}

// TestLanguageFieldRoutingChecks checks the rules of Language by Language:
// only the default must be on every template, routes are refused, an email
// of a language it can pick must parse, and an anonymous self managed
// campaign can not use it
func TestLanguageFieldRoutingChecks(t *testing.T) {
	f := newLanguagePoolFixture(t)
	full := f.languageTemplate("en", "da", "de")
	partial := f.languageTemplate("en")
	if _, err := f.svc.checkPoolLanguages(f.ctx, nil, model.LanguageRouteLanguage, "en", nil, []uuid.UUID{full, partial}, nil); err != nil {
		t.Fatalf("default on every template refused: %v", err)
	}
	_, err := f.svc.checkPoolLanguages(f.ctx, nil, model.LanguageRouteLanguage, "de", nil, []uuid.UUID{full, partial}, nil)
	if !isValidationError(err) || !strings.Contains(err.Error(), "languageDefault") || !strings.Contains(err.Error(), "German") {
		t.Fatalf("default missing on a template: want a refusal naming German, got %v", err)
	}
	// a broken Danish email is checked only when a recipient has Danish
	broken := f.languageTemplate("en")
	f.languageRow(broken, "da", f.languageEmail("da", "{{.FirstName"), true)
	if _, err := f.svc.checkPoolLanguages(f.ctx, nil, model.LanguageRouteLanguage, "en", nil, []uuid.UUID{broken}, []string{"de", "en"}); err != nil {
		t.Fatalf("broken email of a language no recipient has refused: %v", err)
	}
	_, err = f.svc.checkPoolLanguages(f.ctx, nil, model.LanguageRouteLanguage, "en", nil, []uuid.UUID{broken}, []string{"da"})
	if !isValidationError(err) || !strings.Contains(err.Error(), "Danish") {
		t.Fatalf("broken email of a language a recipient has: want a refusal naming Danish, got %v", err)
	}

	routing := func(routeBy string, routes map[string]string) error {
		c := &model.Campaign{
			LanguageRouteBy: nullable.NewNullableWithValue(routeBy),
			LanguageDefault: nullable.NewNullableWithValue("en"),
			LanguageRoutes:  nullable.NewNullableWithValue(routes),
		}
		return c.ValidateLanguageRouting()
	}
	if err := routing(model.LanguageRouteLanguage, map[string]string{"da": "da"}); !isValidationError(err) || !strings.Contains(err.Error(), "languageRoutes") {
		t.Fatalf("routes with the Language field: want a refusal, got %v", err)
	}
	if err := routing(model.LanguageRouteLanguage, map[string]string{}); err != nil {
		t.Fatalf("Language field without routes: %v", err)
	}
	if err := model.AnonymousSelfManagedLanguagesError(model.LanguageRouteLanguage, "en", nil); !isValidationError(err) {
		t.Fatalf("anonymous self managed by the Language field: want a refusal, got %v", err)
	}
}
