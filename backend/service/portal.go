package service

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// ErrPortalForbidden is a portal read the policy does not allow: a feature
// switched off, or a view a campaign or program does not give, such as the
// people of an anonymous campaign. A hidden object is not found instead.
var ErrPortalForbidden = errors.New("Forbidden")

var errPortalState = errors.New("state must be active, completed or upcoming")

// the most rows of a grouped result and of the recent lists the portal gives
const (
	portalGroupRowsMax = 100
	portalRecentMax    = 5
)

// Portal is the read API of the company portal. Every method takes the
// checked portal session, which is the only source of the company and the
// policy: nothing of another company or global is ever read by id or listed.
type Portal struct {
	Common
	PortalRepository         *repository.Portal
	CampaignRepository       *repository.Campaign
	RecipientGroupRepository *repository.RecipientGroup
	CampaignService          *Campaign
	ProgramService           *Program
	// the campaign details read templates and emails and render the
	// subjects with TemplateService
	CampaignTemplateRepository *repository.CampaignTemplate
	EmailRepository            *repository.Email
	DomainRepository           *repository.Domain
	TemplateService            *Template
	// the previews read pages, and the inline attachments of an email with
	// MailService
	PageRepository *repository.Page
	MailService    *Email
	// the allow listing of a campaign or program is the admin computation
	AllowListingService *AllowListing
	// reportBusy holds the companies with a report PDF in the making
	reportBusy sync.Map
}

// portalScope returns the company and the policy of a session, refused
// when either is missing
func portalScope(ps *model.PortalSession) (uuid.UUID, *model.ResolvedPortalPolicy, error) {
	if ps == nil || ps.Policy == nil || ps.CompanyID == uuid.Nil || ps.User == nil {
		return uuid.Nil, nil, errs.Wrap(ErrPortalSessionRefused)
	}
	return ps.CompanyID, ps.Policy, nil
}

// portalDetailRank orders the results detail levels
func portalDetailRank(level string) int {
	switch level {
	case model.PortalResultsGrouped:
		return 1
	case model.PortalResultsNamed:
		return 2
	}
	return 0
}

// portalShowsGroups reports whether the policy shows results per group
func portalShowsGroups(p *model.ResolvedPortalPolicy) bool {
	return portalDetailRank(p.ResultsDetail) >= 1
}

// portalShowsNamed reports whether the policy shows results per person
func portalShowsNamed(p *model.ResolvedPortalPolicy) bool {
	return portalDetailRank(p.ResultsDetail) >= 2
}

// newPortalReadEvent is the audit event of an export by a company admin
func newPortalReadEvent(name string, ps *model.PortalSession) *AuditEvent {
	var userID *uuid.UUID
	if ps.User != nil {
		if id, err := ps.User.ID.Get(); err == nil {
			userID = &id
		}
	}
	return newPortalEvent(name, ps.IP, userID, ps.CompanyID)
}

// portalFullName joins the name parts of a recipient
func portalFullName(first, last *string) string {
	f, l := "", ""
	if first != nil {
		f = *first
	}
	if last != nil {
		l = *last
	}
	return fullName(f, l)
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// nilIfEmpty returns nil for an empty value
func nilIfEmpty(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// portalRecipientOf hides the recipient of a row when it is not of the
// company, a global recipient in a campaign of the company
func portalRecipientOf(row *repository.PortalPersonRow, companyID uuid.UUID) *uuid.UUID {
	if row.RecipientID == nil || row.RecipientCompanyID == nil || *row.RecipientCompanyID != companyID {
		return nil
	}
	id := *row.RecipientID
	return &id
}

// eventIDsOf returns the ids of events by name, leaving out unknown names
func eventIDsOf(names ...string) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(names))
	for _, name := range names {
		if id := cache.EventIDByName[name]; id != nil {
			out = append(out, *id)
		}
	}
	return out
}

// the events a click is, as the result counts read it
var portalClickEvents = []string{
	data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED,
	data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED,
	data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED,
}

// portalTimelineEvents are the events a campaign timeline lists
var portalTimelineEvents = []string{
	data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT,
	data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ,
	data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED,
	data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED,
	data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED,
	data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA,
	data.EVENT_CAMPAIGN_RECIPIENT_REPORTED,
	data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_STARTED,
	data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED,
}

// portalOutcome is what a person did, by event name
type portalOutcome int

const (
	portalOutcomeNone portalOutcome = iota
	portalOutcomeSent
	portalOutcomeRead
	portalOutcomeClicked
	portalOutcomeSubmitted
	portalOutcomeReported
	portalOutcomeTrainingStarted
	portalOutcomeTrainingCompleted
)

// portalOutcomeOf returns the outcome of an event id
func portalOutcomeOf(eventID uuid.UUID) portalOutcome {
	switch cache.EventNameByID[eventID.String()] {
	case data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT:
		return portalOutcomeSent
	case data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ:
		return portalOutcomeRead
	case data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED:
		return portalOutcomeClicked
	case data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA:
		return portalOutcomeSubmitted
	case data.EVENT_CAMPAIGN_RECIPIENT_REPORTED:
		return portalOutcomeReported
	case data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_STARTED:
		return portalOutcomeTrainingStarted
	case data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED:
		return portalOutcomeTrainingCompleted
	}
	return portalOutcomeNone
}

// portalCampaignState returns the state of a campaign at now
func portalCampaignState(row *repository.PortalCampaignRow, now time.Time) string {
	switch {
	case row.ClosedAt != nil:
		return model.PortalStateCompleted
	case row.SendStartAt != nil && row.SendStartAt.After(now):
		return model.PortalStateUpcoming
	}
	return model.PortalStateActive
}

func toPortalCampaign(row *repository.PortalCampaignRow, now time.Time, recipients int64) model.PortalCampaign {
	return model.PortalCampaign{
		ID:             row.ID,
		Name:           row.Name,
		State:          portalCampaignState(row, now),
		SendStartAt:    row.SendStartAt,
		SendEndAt:      row.SendEndAt,
		ClosedAt:       row.ClosedAt,
		RecipientCount: recipients,
		IsAnonymous:    row.IsAnonymous,
		IsAnonymized:   row.AnonymizedAt != nil,
		IsTraining:     row.IsTraining,
		IsTest:         row.IsTest,
	}
}

// portalCampaigns maps campaign rows with their recipient counts
func (s *Portal) portalCampaigns(ctx context.Context, rows []repository.PortalCampaignRow, now time.Time) ([]model.PortalCampaign, error) {
	ids := make([]uuid.UUID, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	counts, err := s.PortalRepository.CampaignRecipientCounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]model.PortalCampaign, len(rows))
	for i := range rows {
		out[i] = toPortalCampaign(&rows[i], now, counts[rows[i].ID])
	}
	return out, nil
}

// fillCampaignTotals sets the list totals of the started campaigns of a page,
// the totals their page shows, in two queries: the sends, reports and
// completed trainings by kind, and the clicks as one kind
func (s *Portal) fillCampaignTotals(ctx context.Context, campaigns []model.PortalCampaign) error {
	ids := []uuid.UUID{}
	for i := range campaigns {
		if campaigns[i].State != model.PortalStateUpcoming {
			ids = append(ids, campaigns[i].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	byKind, err := s.PortalRepository.CampaignEventPeople(ctx, ids, eventIDsOf(
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT,
		data.EVENT_CAMPAIGN_RECIPIENT_REPORTED,
		data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED,
	), false)
	if err != nil {
		return err
	}
	clicks, err := s.PortalRepository.CampaignEventPeople(ctx, ids, eventIDsOf(portalClickEvents...), true)
	if err != nil {
		return err
	}
	counts := map[uuid.UUID]map[portalOutcome]int{}
	countsOf := func(id uuid.UUID) map[portalOutcome]int {
		m := counts[id]
		if m == nil {
			m = map[portalOutcome]int{}
			counts[id] = m
		}
		return m
	}
	for _, c := range byKind {
		if c.EventID != nil {
			countsOf(c.CampaignID)[portalOutcomeOf(*c.EventID)] = int(c.People)
		}
	}
	for _, c := range clicks {
		countsOf(c.CampaignID)[portalOutcomeClicked] = int(c.People)
	}
	for i := range campaigns {
		c := &campaigns[i]
		if c.State == model.PortalStateUpcoming {
			continue
		}
		m := counts[c.ID]
		count := func(o portalOutcome) *int {
			v := m[o]
			return &v
		}
		totals := &model.PortalListTotals{Sent: count(portalOutcomeSent)}
		if c.IsTraining {
			totals.TrainingSent = count(portalOutcomeSent)
			totals.TrainingCompleted = count(portalOutcomeTrainingCompleted)
		} else {
			totals.Clicked = count(portalOutcomeClicked)
			totals.Reported = count(portalOutcomeReported)
		}
		c.Totals = totals
	}
	return nil
}

// campaignFor loads a campaign of the session company. An upcoming campaign
// is not found unless the policy shows upcoming ones.
func (s *Portal) campaignFor(ctx context.Context, ps *model.PortalSession, id uuid.UUID, now time.Time) (*repository.PortalCampaignRow, error) {
	companyID, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	row, err := s.PortalRepository.GetCampaign(ctx, companyID, id, policy.ShowTestCampaigns)
	if err != nil {
		return nil, err
	}
	if portalCampaignState(row, now) == model.PortalStateUpcoming && !policy.ShowUpcoming {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return row, nil
}

// ListCampaigns returns one page of the campaigns of the company in a state
func (s *Portal) ListCampaigns(
	ctx context.Context,
	ps *model.PortalSession,
	state string,
	q *vo.QueryArgs,
) (*model.Result[model.PortalCampaign], error) {
	companyID, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !model.IsPortalState(state) {
		return nil, errs.NewValidationError(errPortalState)
	}
	if state == model.PortalStateUpcoming && !policy.ShowUpcoming {
		return nil, ErrPortalForbidden
	}
	now := time.Now()
	rows, more, err := s.PortalRepository.ListCampaigns(ctx, companyID, state, now, policy.ShowTestCampaigns, q)
	if err != nil {
		return nil, err
	}
	campaigns, err := s.portalCampaigns(ctx, rows, now)
	if err != nil {
		return nil, err
	}
	if err := s.fillCampaignTotals(ctx, campaigns); err != nil {
		return nil, err
	}
	out := model.NewEmptyResult[model.PortalCampaign]()
	for i := range campaigns {
		out.Rows = append(out.Rows, &campaigns[i])
	}
	out.HasNextPage = more
	return out, nil
}

// GetCampaign returns a campaign with its result totals
func (s *Portal) GetCampaign(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.PortalCampaignDetail, error) {
	now := time.Now()
	row, err := s.campaignFor(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	campaigns, err := s.portalCampaigns(ctx, []repository.PortalCampaignRow{*row}, now)
	if err != nil {
		return nil, err
	}
	out := &model.PortalCampaignDetail{PortalCampaign: campaigns[0]}
	if out.State == model.PortalStateUpcoming {
		return out, nil
	}
	stats, err := s.CampaignRepository.GetResultStats(ctx, &id)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	out.Stats = &model.PortalCampaignStats{
		Recipients:        stats.Recipients,
		Sent:              stats.EmailsSent,
		Read:              stats.TrackingPixelLoaded,
		Clicked:           stats.WebsiteLoaded,
		Submitted:         stats.SubmittedData,
		Reported:          stats.Reported,
		TrainingStarted:   stats.TrainingStarted,
		TrainingCompleted: stats.TrainingCompleted,
	}
	return out, nil
}

// portal campaign group fields, the admin grouping without template
var portalCampaignGroupBy = map[string]bool{
	"department":                     true,
	"position":                       true,
	repository.GroupedStatByLanguage: true,
}

// portalCount is a count the admin grouping gives, nil when it is withheld
func portalCount(v int, show bool) *int {
	if !show || v < 0 {
		return nil
	}
	return &v
}

// GetCampaignGroups returns the results of a campaign grouped by a recipient
// field. It reads the admin grouping, so an anonymous or anonymized campaign
// gives group sizes only and merges small groups.
func (s *Portal) GetCampaignGroups(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	by string,
) (*model.PortalGroupStats, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !portalShowsGroups(policy) {
		return nil, ErrPortalForbidden
	}
	if !portalCampaignGroupBy[by] {
		return nil, errs.NewValidationError(errors.New("by must be department, position or language"))
	}
	row, err := s.campaignFor(ctx, ps, id, time.Now())
	if err != nil {
		return nil, err
	}
	stats, err := s.CampaignService.groupedResultStats(ctx, &id, by)
	if err != nil {
		return nil, err
	}
	hidden := row.IsAnonymous || row.AnonymizedAt != nil
	// below named detail small groups are merged like an anonymous campaign
	// does, so no group points at one person; the outcomes stay shown
	if !hidden && !portalShowsNamed(policy) {
		stats = suppressSmallGroups(stats, false)
		if by == repository.GroupedStatByLanguage {
			stats = sortLanguageGroupStats(stats)
		}
	}
	out := &model.PortalGroupStats{By: by, OutcomesHidden: hidden, Rows: []model.PortalGroupStatsRow{}}
	if len(stats) > portalGroupRowsMax {
		out.Omitted = len(stats) - portalGroupRowsMax
		stats = stats[:portalGroupRowsMax]
	}
	for _, g := range stats {
		show := !hidden && !g.Suppressed
		out.Rows = append(out.Rows, model.PortalGroupStatsRow{
			Group:             g.Group,
			Total:             g.Total,
			Clicked:           portalCount(g.Clicked, show && !row.IsTraining),
			Submitted:         portalCount(g.Submitted, show && !row.IsTraining),
			Reported:          portalCount(g.Reported, show),
			TrainingStarted:   portalCount(g.TrainingStarted, show && row.IsTraining),
			TrainingCompleted: portalCount(g.TrainingCompleted, show && row.IsTraining),
			Suppressed:        g.Suppressed,
		})
	}
	return out, nil
}

// campaignPeopleAllowed checks the policy and the campaign give results per
// person: named detail, and a campaign that is neither anonymous nor
// anonymized
func (s *Portal) campaignPeopleAllowed(ctx context.Context, ps *model.PortalSession, id uuid.UUID, need func(*model.ResolvedPortalPolicy) bool) (*repository.PortalCampaignRow, *model.ResolvedPortalPolicy, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, nil, err
	}
	if !portalShowsNamed(policy) || !need(policy) {
		return nil, nil, ErrPortalForbidden
	}
	row, err := s.campaignFor(ctx, ps, id, time.Now())
	if err != nil {
		return nil, nil, err
	}
	if row.IsAnonymous || row.AnonymizedAt != nil {
		return nil, nil, ErrPortalForbidden
	}
	return row, policy, nil
}

// GetCampaignRecipients returns one page of the outcome of each person of a
// campaign
func (s *Portal) GetCampaignRecipients(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	q *vo.QueryArgs,
) (*model.Result[model.PortalCampaignRecipient], error) {
	row, policy, err := s.campaignPeopleAllowed(ctx, ps, id, func(*model.ResolvedPortalPolicy) bool { return true })
	if err != nil {
		return nil, err
	}
	people, more, err := s.PortalRepository.CampaignPeoplePage(ctx, ps.CompanyID, id, q)
	if err != nil {
		return nil, err
	}
	recipientIDs := []uuid.UUID{}
	for _, p := range people {
		if p.RecipientID != nil {
			recipientIDs = append(recipientIDs, *p.RecipientID)
		}
	}
	events, err := s.PortalRepository.CampaignFirstEvents(ctx, id, recipientIDs, eventIDsOf(portalTimelineEvents...))
	if err != nil {
		return nil, err
	}
	// the first time of each outcome per person, the events are oldest first
	first := map[uuid.UUID]map[portalOutcome]time.Time{}
	for _, e := range events {
		if e.RecipientID == nil {
			continue
		}
		o := portalOutcomeOf(e.EventID)
		if o == portalOutcomeNone {
			continue
		}
		m := first[*e.RecipientID]
		if m == nil {
			m = map[portalOutcome]time.Time{}
			first[*e.RecipientID] = m
		}
		if _, ok := m[o]; !ok {
			m[o] = e.CreatedAt
		}
	}
	out := model.NewEmptyResult[model.PortalCampaignRecipient]()
	out.HasNextPage = more
	for i := range people {
		p := &people[i]
		var m map[portalOutcome]time.Time
		if p.RecipientID != nil {
			m = first[*p.RecipientID]
		}
		at := func(o portalOutcome) (bool, *time.Time) {
			t, ok := m[o]
			if !ok {
				return false, nil
			}
			if !policy.ShowEventTimes {
				return true, nil
			}
			return true, &t
		}
		r := &model.PortalCampaignRecipient{
			RecipientID: portalRecipientOf(p, ps.CompanyID),
			Name:        portalFullName(p.FirstName, p.LastName),
			Email:       derefString(p.Email),
			Department:  derefString(p.Department),
		}
		r.Sent, r.SentAt = at(portalOutcomeSent)
		if !r.Sent && p.SentAt != nil {
			r.Sent = true
			if policy.ShowEventTimes {
				r.SentAt = p.SentAt
			}
		}
		r.Read, r.ReadAt = at(portalOutcomeRead)
		r.Clicked, r.ClickedAt = at(portalOutcomeClicked)
		r.Submitted, r.SubmittedAt = at(portalOutcomeSubmitted)
		r.Reported, r.ReportedAt = at(portalOutcomeReported)
		if row.IsTraining {
			started, startedAt := at(portalOutcomeTrainingStarted)
			completed, completedAt := at(portalOutcomeTrainingCompleted)
			r.TrainingStarted, r.TrainingStartedAt = &started, startedAt
			r.TrainingCompleted, r.TrainingCompletedAt = &completed, completedAt
		}
		out.Rows = append(out.Rows, r)
	}
	return out, nil
}

// GetCampaignTimeline returns one page of the events of a campaign. Only the
// result events are listed and never their data; the client of an event is
// given only when the policy shows it.
func (s *Portal) GetCampaignTimeline(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	q *vo.QueryArgs,
) (*model.Result[model.PortalEvent], error) {
	_, policy, err := s.campaignPeopleAllowed(ctx, ps, id, func(p *model.ResolvedPortalPolicy) bool { return p.ShowEventTimes })
	if err != nil {
		return nil, err
	}
	rows, more, err := s.PortalRepository.CampaignEventPage(ctx, ps.CompanyID, id, eventIDsOf(portalTimelineEvents...), policy.ShowEventClient, q)
	if err != nil {
		return nil, err
	}
	out := model.NewEmptyResult[model.PortalEvent]()
	out.HasNextPage = more
	for _, e := range rows {
		ev := &model.PortalEvent{
			ID:            e.ID,
			EventName:     cache.EventNameByID[e.EventID.String()],
			CreatedAt:     e.CreatedAt,
			RecipientName: portalFullName(e.FirstName, e.LastName),
		}
		if policy.ShowEventClient {
			ev.IPAddress = nilIfEmpty(e.IPAddress)
			ev.UserAgent = nilIfEmpty(e.UserAgent)
		}
		out.Rows = append(out.Rows, ev)
	}
	return out, nil
}

// reportsEnabled reports whether PDF reports are switched on for the install
func (s *Portal) reportsEnabled(ctx context.Context) bool {
	return s.ProgramService != nil && s.ProgramService.programReportEnabled(ctx)
}

// GetDashboard returns the counts, the result totals of the completed
// campaigns, their trend and the newest campaigns and programs
func (s *Portal) GetDashboard(ctx context.Context, ps *model.PortalSession) (*model.PortalDashboard, error) {
	companyID, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := &model.PortalDashboard{
		Trend:           []model.PortalTrendRow{},
		RecentCampaigns: []model.PortalCampaign{},
	}
	if out.Campaigns.Active, err = s.PortalRepository.CountCampaigns(ctx, companyID, model.PortalStateActive, now, policy.ShowTestCampaigns); err != nil {
		return nil, err
	}
	if out.Campaigns.Completed, err = s.PortalRepository.CountCampaigns(ctx, companyID, model.PortalStateCompleted, now, policy.ShowTestCampaigns); err != nil {
		return nil, err
	}
	if policy.ShowUpcoming {
		n, err := s.PortalRepository.CountCampaigns(ctx, companyID, model.PortalStateUpcoming, now, policy.ShowTestCampaigns)
		if err != nil {
			return nil, err
		}
		out.Campaigns.Upcoming = &n
	}
	if policy.ViewPrograms {
		counts := &model.PortalStateCounts{}
		if counts.Active, err = s.PortalRepository.CountPrograms(ctx, companyID, model.PortalStateActive, now); err != nil {
			return nil, err
		}
		if counts.Completed, err = s.PortalRepository.CountPrograms(ctx, companyID, model.PortalStateCompleted, now); err != nil {
			return nil, err
		}
		if policy.ShowUpcoming {
			n, err := s.PortalRepository.CountPrograms(ctx, companyID, model.PortalStateUpcoming, now)
			if err != nil {
				return nil, err
			}
			counts.Upcoming = &n
		}
		out.Programs = counts
		rows, err := s.PortalRepository.RecentPrograms(ctx, companyID, now, policy.ShowUpcoming, portalRecentMax)
		if err != nil {
			return nil, err
		}
		out.RecentPrograms, err = s.portalPrograms(ctx, rows, now)
		if err != nil {
			return nil, err
		}
	}
	if policy.ViewRecipients {
		n, err := s.PortalRepository.CountRecipients(ctx, companyID)
		if err != nil {
			return nil, err
		}
		out.Recipients = &n
	}
	totals, err := s.PortalRepository.CompletedTotals(ctx, companyID, policy.ShowTestCampaigns)
	if err != nil {
		return nil, err
	}
	out.Results = model.PortalDashboardResults{
		Campaigns:  totals.Campaigns,
		Recipients: totals.TotalRecipients,
		Sent:       totals.EmailsSent,
		Read:       totals.TrackingPixelLoaded,
		Clicked:    totals.WebsiteVisits,
		Submitted:  totals.DataSubmissions,
		Reported:   totals.Reported,
	}
	trend, err := s.PortalRepository.CompletedTrend(ctx, companyID, policy.ShowTestCampaigns)
	if err != nil {
		return nil, err
	}
	// newest last
	for i := len(trend) - 1; i >= 0; i-- {
		t := &trend[i]
		if t.CampaignID == nil {
			continue
		}
		out.Trend = append(out.Trend, model.PortalTrendRow{
			CampaignID:          *t.CampaignID,
			CampaignName:        t.CampaignName,
			CampaignStartDate:   t.CampaignStartDate,
			CampaignClosedAt:    t.CampaignClosedAt,
			IsTraining:          t.IsTraining,
			TotalRecipients:     t.TotalRecipients,
			EmailsSent:          t.EmailsSent,
			TrackingPixelLoaded: t.TrackingPixelLoaded,
			WebsiteVisits:       t.WebsiteVisits,
			DataSubmissions:     t.DataSubmissions,
			Reported:            t.Reported,
			TrainingStarted:     t.TrainingStarted,
			TrainingCompleted:   t.TrainingCompleted,
		})
	}
	recent, err := s.PortalRepository.RecentCampaigns(ctx, companyID, now, policy.ShowUpcoming, policy.ShowTestCampaigns, portalRecentMax)
	if err != nil {
		return nil, err
	}
	out.RecentCampaigns, err = s.portalCampaigns(ctx, recent, now)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// recipientsAllowed checks the policy shows recipients and groups
func recipientsAllowed(ps *model.PortalSession) (uuid.UUID, *model.ResolvedPortalPolicy, error) {
	companyID, policy, err := portalScope(ps)
	if err != nil {
		return uuid.Nil, nil, err
	}
	if !policy.ViewRecipients {
		return uuid.Nil, nil, ErrPortalForbidden
	}
	return companyID, policy, nil
}

func toPortalRecipient(r *repository.PortalRecipientRow) model.PortalRecipient {
	return model.PortalRecipient{
		ID:         r.ID,
		FirstName:  nilIfEmpty(r.FirstName),
		LastName:   nilIfEmpty(r.LastName),
		Email:      nilIfEmpty(derefString(r.Email)),
		Phone:      nilIfEmpty(derefString(r.Phone)),
		Department: nilIfEmpty(r.Department),
		Position:   nilIfEmpty(r.Position),
		City:       nilIfEmpty(r.City),
		Country:    nilIfEmpty(r.Country),
		Misc:       nilIfEmpty(r.Misc),
	}
}

func toPortalRecipients(rows []repository.PortalRecipientRow, more bool) *model.Result[model.PortalRecipient] {
	out := model.NewEmptyResult[model.PortalRecipient]()
	out.HasNextPage = more
	for i := range rows {
		r := toPortalRecipient(&rows[i])
		out.Rows = append(out.Rows, &r)
	}
	return out
}

// ListRecipients returns one page of the recipients of the company
func (s *Portal) ListRecipients(ctx context.Context, ps *model.PortalSession, q *vo.QueryArgs) (*model.Result[model.PortalRecipient], error) {
	companyID, _, err := recipientsAllowed(ps)
	if err != nil {
		return nil, err
	}
	rows, more, err := s.PortalRepository.ListRecipients(ctx, companyID, q)
	if err != nil {
		return nil, err
	}
	return toPortalRecipients(rows, more), nil
}

// GetRecipient returns a recipient of the company with its groups
func (s *Portal) GetRecipient(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.PortalRecipientDetail, error) {
	companyID, _, err := recipientsAllowed(ps)
	if err != nil {
		return nil, err
	}
	row, err := s.PortalRepository.GetRecipient(ctx, companyID, id)
	if err != nil {
		return nil, err
	}
	groups, err := s.PortalRepository.RecipientGroups(ctx, companyID, row)
	if err != nil {
		return nil, err
	}
	out := &model.PortalRecipientDetail{PortalRecipient: toPortalRecipient(row), Groups: []model.PortalGroupRef{}}
	for _, g := range groups {
		out.Groups = append(out.Groups, model.PortalGroupRef{ID: g.ID, Name: g.Name})
	}
	return out, nil
}

// GetRecipientHistory returns one page of the campaigns and programs a
// recipient was sent, newest first unless sorted ascending. Only with named
// detail, and never an anonymous or anonymized campaign or program. The
// sends of a program are one row of the program.
func (s *Portal) GetRecipientHistory(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	q *vo.QueryArgs,
) (*model.Result[model.PortalHistoryRow], error) {
	companyID, policy, err := recipientsAllowed(ps)
	if err != nil {
		return nil, err
	}
	if !portalShowsNamed(policy) {
		return nil, ErrPortalForbidden
	}
	if q == nil {
		q = &vo.QueryArgs{}
	}
	if q.OrderBy != "" && q.OrderBy != "sent_at" {
		return nil, errs.NewValidationError(errors.New("not known or allowed column: " + q.OrderBy))
	}
	if _, err := s.PortalRepository.GetRecipient(ctx, companyID, id); err != nil {
		return nil, err
	}
	sends, err := s.PortalRepository.RecipientSends(ctx, companyID, id, policy.ShowTestCampaigns)
	if err != nil {
		return nil, err
	}
	type entry struct {
		row       model.PortalHistoryRow
		campaigns []uuid.UUID
	}
	entries := []*entry{}
	programs := map[uuid.UUID]*entry{}
	hiddenProgram := map[uuid.UUID]bool{}
	now := time.Now()
	for _, sd := range sends {
		if sd.ProgramID == nil {
			sentAt := sd.SentAt
			entries = append(entries, &entry{
				row: model.PortalHistoryRow{Kind: model.PortalHistoryCampaign, ID: sd.CampaignID, Name: sd.CampaignName, SentAt: sentAt,
					IsTest: sd.IsTest, IsTraining: sd.IsTraining},
				campaigns: []uuid.UUID{sd.CampaignID},
			})
			continue
		}
		pid := *sd.ProgramID
		if hiddenProgram[pid] || !policy.ViewPrograms {
			continue
		}
		e, ok := programs[pid]
		if !ok {
			p, err := s.PortalRepository.GetProgram(ctx, companyID, pid)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				hiddenProgram[pid] = true
				continue
			}
			if err != nil {
				return nil, err
			}
			if p.IsAnonymous || p.AnonymizedAt != nil || p.AnonymizingAt != nil ||
				(portalProgramState(p, now) == model.PortalStateUpcoming && !policy.ShowUpcoming) {
				hiddenProgram[pid] = true
				continue
			}
			// the sends are newest first, so the first is the last send
			e = &entry{row: model.PortalHistoryRow{Kind: model.PortalHistoryProgram, ID: pid, Name: p.Name, SentAt: sd.SentAt, IsTraining: true}}
			programs[pid] = e
			entries = append(entries, e)
		}
		e.campaigns = append(e.campaigns, sd.CampaignID)
		e.row.IsTraining = e.row.IsTraining && sd.IsTraining
	}
	sentAt := func(e *entry) time.Time {
		if e.row.SentAt == nil {
			return time.Time{}
		}
		return *e.row.SentAt
	}
	asc := q.OrderBy == "sent_at" && !q.Desc
	sort.SliceStable(entries, func(i, j int) bool {
		if asc {
			return sentAt(entries[i]).Before(sentAt(entries[j]))
		}
		return sentAt(entries[i]).After(sentAt(entries[j]))
	})
	out := model.NewEmptyResult[model.PortalHistoryRow]()
	start := min(max(q.Offset, 0), len(entries))
	end := len(entries)
	if q.Limit > 0 && start+q.Limit < end {
		end = start + q.Limit
		out.HasNextPage = true
	}
	page := entries[start:end]
	campaignIDs := []uuid.UUID{}
	for _, e := range page {
		campaignIDs = append(campaignIDs, e.campaigns...)
	}
	kinds, err := s.PortalRepository.RecipientEventKinds(ctx, id, campaignIDs, eventIDsOf(append([]string{
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ,
		data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA,
		data.EVENT_CAMPAIGN_RECIPIENT_REPORTED,
		data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_STARTED,
		data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED,
	}, portalClickEvents...)...))
	if err != nil {
		return nil, err
	}
	outcomes := map[uuid.UUID]map[portalOutcome]bool{}
	for _, k := range kinds {
		m := outcomes[k.CampaignID]
		if m == nil {
			m = map[portalOutcome]bool{}
			outcomes[k.CampaignID] = m
		}
		m[portalOutcomeOf(k.EventID)] = true
	}
	for _, e := range page {
		row := e.row
		for _, c := range e.campaigns {
			m := outcomes[c]
			row.Read = row.Read || m[portalOutcomeRead]
			row.Clicked = row.Clicked || m[portalOutcomeClicked]
			row.Submitted = row.Submitted || m[portalOutcomeSubmitted]
			row.Reported = row.Reported || m[portalOutcomeReported]
			if row.IsTraining {
				row.TrainingStarted = row.TrainingStarted || m[portalOutcomeTrainingStarted]
				row.TrainingCompleted = row.TrainingCompleted || m[portalOutcomeTrainingCompleted]
			}
		}
		// the send time is an event time, shown only with event times
		if !policy.ShowEventTimes {
			row.SentAt = nil
		}
		out.Rows = append(out.Rows, &row)
	}
	return out, nil
}

// portalGroups maps group rows with their member counts. The static groups
// of a page are counted in one query, a dynamic group by its filter.
func (s *Portal) portalGroups(ctx context.Context, rows []repository.PortalGroupRow) ([]model.PortalGroup, error) {
	static := []uuid.UUID{}
	for _, g := range rows {
		if !g.IsDynamic {
			static = append(static, g.ID)
		}
	}
	sizes, err := s.PortalRepository.StaticGroupSizes(ctx, static)
	if err != nil {
		return nil, err
	}
	out := make([]model.PortalGroup, len(rows))
	for i, g := range rows {
		n := sizes[g.ID]
		if g.IsDynamic {
			n, err = s.RecipientGroupRepository.GetRecipientCount(ctx, &g.ID)
			if err != nil {
				return nil, errs.Wrap(err)
			}
		}
		out[i] = model.PortalGroup{ID: g.ID, Name: g.Name, RecipientCount: n}
	}
	return out, nil
}

// ListGroups returns one page of the recipient groups of the company
func (s *Portal) ListGroups(ctx context.Context, ps *model.PortalSession, q *vo.QueryArgs) (*model.Result[model.PortalGroup], error) {
	companyID, _, err := recipientsAllowed(ps)
	if err != nil {
		return nil, err
	}
	rows, more, err := s.PortalRepository.ListGroups(ctx, companyID, q)
	if err != nil {
		return nil, err
	}
	groups, err := s.portalGroups(ctx, rows)
	if err != nil {
		return nil, err
	}
	out := model.NewEmptyResult[model.PortalGroup]()
	out.HasNextPage = more
	for i := range groups {
		out.Rows = append(out.Rows, &groups[i])
	}
	return out, nil
}

// GetGroup returns a recipient group of the company
func (s *Portal) GetGroup(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.PortalGroup, error) {
	companyID, _, err := recipientsAllowed(ps)
	if err != nil {
		return nil, err
	}
	row, err := s.PortalRepository.GetGroup(ctx, companyID, id)
	if err != nil {
		return nil, err
	}
	groups, err := s.portalGroups(ctx, []repository.PortalGroupRow{*row})
	if err != nil {
		return nil, err
	}
	return &groups[0], nil
}

// GetGroupRecipients returns one page of the members of a recipient group
// of the company
func (s *Portal) GetGroupRecipients(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	q *vo.QueryArgs,
) (*model.Result[model.PortalRecipient], error) {
	companyID, _, err := recipientsAllowed(ps)
	if err != nil {
		return nil, err
	}
	if _, err := s.PortalRepository.GetGroup(ctx, companyID, id); err != nil {
		return nil, err
	}
	rows, more, err := s.PortalRepository.GroupRecipients(ctx, companyID, id, q)
	if err != nil {
		return nil, err
	}
	return toPortalRecipients(rows, more), nil
}
