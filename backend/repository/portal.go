package repository

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Portal reads what the company portal shows. Every read is within one
// company: a row of another company or a global row is never returned, and
// a read by id of such a row is gorm.ErrRecordNotFound. Only the columns the
// portal shows are selected.
type Portal struct {
	DB *gorm.DB
}

// the most rows a read the portal pages in memory takes
const (
	portalHistoryMax     = 1000
	portalFirstEventsMax = 10000
	portalGroupsMax      = 100
	portalDynamicMax     = 500
	portalTrendMax       = 100
)

// sort columns of the portal lists, keyed by the name the portal sends
var (
	PortalCampaignSortColumns = map[string]string{
		"name":          ColumnRef(database.CAMPAIGN_TABLE, "name"),
		"send_start_at": ColumnRef(database.CAMPAIGN_TABLE, "send_start_at"),
		"send_end_at":   ColumnRef(database.CAMPAIGN_TABLE, "send_end_at"),
		"closed_at":     ColumnRef(database.CAMPAIGN_TABLE, "closed_at"),
	}
	PortalProgramSortColumns = map[string]string{
		"name":      ColumnRef(database.PROGRAM_TABLE, "name"),
		"start_at":  ColumnRef(database.PROGRAM_TABLE, "start_at"),
		"end_at":    ColumnRef(database.PROGRAM_TABLE, "end_at"),
		"closed_at": ColumnRef(database.PROGRAM_TABLE, "closed_at"),
	}
	PortalRecipientSortColumns = map[string]string{
		"first_name": ColumnRef(database.RECIPIENT_TABLE, "first_name"),
		"last_name":  ColumnRef(database.RECIPIENT_TABLE, "last_name"),
		"email":      ColumnRef(database.RECIPIENT_TABLE, "email"),
		"department": ColumnRef(database.RECIPIENT_TABLE, "department"),
		"position":   ColumnRef(database.RECIPIENT_TABLE, "position"),
		"city":       ColumnRef(database.RECIPIENT_TABLE, "city"),
		"country":    ColumnRef(database.RECIPIENT_TABLE, "country"),
	}
	PortalGroupSortColumns = map[string]string{
		"name": ColumnRef(database.RECIPIENT_GROUP_TABLE, "name"),
	}
	// the people of a campaign or a program, by their recipient
	PortalPeopleSortColumns = map[string]string{
		"name":       ColumnRef(database.RECIPIENT_TABLE, "first_name"),
		"email":      ColumnRef(database.RECIPIENT_TABLE, "email"),
		"department": ColumnRef(database.RECIPIENT_TABLE, "department"),
	}
	PortalEnrollmentSortColumns = map[string]string{
		"name":       ColumnRef(database.RECIPIENT_TABLE, "first_name"),
		"email":      ColumnRef(database.RECIPIENT_TABLE, "email"),
		"department": ColumnRef(database.RECIPIENT_TABLE, "department"),
		"status":     ColumnRef(database.PROGRAM_ENROLLMENT_TABLE, "status"),
	}
	PortalEventSortColumns = map[string]string{
		"created_at": ColumnRef(database.CAMPAIGN_EVENT_TABLE, "created_at"),
	}
)

var (
	portalCampaignSort   = columnsOfRefs(PortalCampaignSortColumns)
	portalProgramSort    = columnsOfRefs(PortalProgramSortColumns)
	portalRecipientSort  = columnsOfRefs(PortalRecipientSortColumns)
	portalGroupSort      = columnsOfRefs(PortalGroupSortColumns)
	portalPeopleSort     = columnsOfRefs(PortalPeopleSortColumns)
	portalEnrollmentSort = columnsOfRefs(PortalEnrollmentSortColumns)
	portalEventSort      = columnsOfRefs(PortalEventSortColumns)

	portalNameSearch       = assignTableToColumns(database.CAMPAIGN_TABLE, []string{"name"})
	portalProgramSearch    = assignTableToColumns(database.PROGRAM_TABLE, []string{"name"})
	portalGroupSearch      = assignTableToColumns(database.RECIPIENT_GROUP_TABLE, []string{"name"})
	portalRecipientSearch  = assignTableToColumns(database.RECIPIENT_TABLE, []string{"first_name", "last_name", "email"})
	portalRecipientColumns = []string{
		"id", "first_name", "last_name", "email", "phone", "department", "position", "city", "country", "misc",
	}
)

// PortalSortAllowlists are the sort and search columns of the portal lists,
// for the allowlist checks of the tests
func PortalSortAllowlists() map[string][]clause.Column {
	return map[string][]clause.Column{
		"portalCampaign":        portalCampaignSort,
		"portalProgram":         portalProgramSort,
		"portalRecipient":       portalRecipientSort,
		"portalGroup":           portalGroupSort,
		"portalPeople":          portalPeopleSort,
		"portalEnrollment":      portalEnrollmentSort,
		"portalEvent":           portalEventSort,
		"portalNameSearch":      portalNameSearch,
		"portalProgramSearch":   portalProgramSearch,
		"portalGroupSearch":     portalGroupSearch,
		"portalRecipientSearch": portalRecipientSearch,
	}
}

// portalPage sorts by an allowlisted column, searches the search columns and
// reads one page with one row more, see withPeek. tie keeps pages stable.
// A sort name outside the allowlist is a validation error.
func portalPage(
	db *gorm.DB,
	q *vo.QueryArgs,
	sortRefs map[string]string,
	allowed []clause.Column,
	search []clause.Column,
	tie clause.Column,
) (*gorm.DB, error) {
	if q == nil {
		q = &vo.QueryArgs{}
	}
	if q.OrderBy != "" {
		ref, ok := sortRefs[q.OrderBy]
		if !ok {
			return nil, errs.NewValidationError(fmt.Errorf("not known or allowed column: %s", q.OrderBy))
		}
		var err error
		db, err = WithOrderBy(db, ref, q.Desc, allowed...)
		if err != nil {
			return nil, errs.NewValidationError(err)
		}
	}
	if s := strings.TrimSpace(q.Search); s != "" && len(search) > 0 {
		s = strings.ReplaceAll(s, "%", " ")
		s = strings.ReplaceAll(s, "_", " ")
		db = db.Where(searchCondition(dialectOf(db), search, "%"+s+"%"))
	}
	db = db.Order(clause.OrderByColumn{Column: tie})
	if q.Offset > 0 {
		db = db.Offset(q.Offset)
	}
	return withPeek(db, q), nil
}

// PortalCampaignRow is a campaign as the portal reads it
type PortalCampaignRow struct {
	ID           uuid.UUID
	Name         string
	SendStartAt  *time.Time
	SendEndAt    *time.Time
	ClosedAt     *time.Time
	AnonymizedAt *time.Time
	IsAnonymous  bool
	IsTraining   bool
	IsTest       bool
}

var portalCampaignColumns = []string{
	"id", "name", "send_start_at", "send_end_at", "closed_at", "anonymized_at", "is_anonymous", "is_training", "is_test",
}

// portalCampaigns are the campaigns of a company the portal may list: not
// a hidden campaign of a program, and a test campaign only when withTest is
// set
func (r *Portal) portalCampaigns(ctx context.Context, companyID uuid.UUID, withTest bool) *gorm.DB {
	db := r.DB.WithContext(ctx).Model(&database.Campaign{}).
		Where(clause.Eq{Column: companyColumn(database.CAMPAIGN_TABLE), Value: companyID}).
		Where(notProgramCampaign)
	return withoutTestCampaigns(db, database.CAMPAIGN_TABLE, withTest)
}

// withoutTestCampaigns leaves out the test campaigns of a campaign table
// unless withTest is set
func withoutTestCampaigns(db *gorm.DB, table string, withTest bool) *gorm.DB {
	if withTest {
		return db
	}
	return db.Where(clause.Eq{Column: col(table, "is_test"), Value: false})
}

// portalStartsAfter matches a start time after now. sqlite stores the
// start times in more than one text layout, so they are compared as times
// and never as text.
func portalStartsAfter(start clause.Column, now time.Time) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		if d.IsPostgres() {
			return timeBefore(now.UTC(), start)
		}
		return timeBefore(now.UTC().Format(sqliteCompareLayout), start)
	}}
}

// portalStateCondition is the condition of a state at now, for a closed
// column and a start column that is null for a campaign without a start
func portalStateCondition(state string, closed, start clause.Column, now time.Time) (clause.Expression, error) {
	switch state {
	case model.PortalStateCompleted:
		return clause.Neq{Column: closed, Value: nil}, nil
	case model.PortalStateUpcoming:
		return clause.And(
			clause.Eq{Column: closed, Value: nil},
			clause.Neq{Column: start, Value: nil},
			portalStartsAfter(start, now),
		), nil
	case model.PortalStateActive:
		return clause.And(
			clause.Eq{Column: closed, Value: nil},
			clause.Or(clause.Eq{Column: start, Value: nil}, clause.Not(portalStartsAfter(start, now))),
		), nil
	}
	return nil, errs.NewValidationError(fmt.Errorf("unknown state: %s", state))
}

// portalNotUpcoming is the condition of a row that is active or completed
func portalNotUpcoming(closed, start clause.Column, now time.Time) clause.Expression {
	active, _ := portalStateCondition(model.PortalStateActive, closed, start, now)
	completed, _ := portalStateCondition(model.PortalStateCompleted, closed, start, now)
	return clause.Or(active, completed)
}

// portalCampaignState is the condition of a campaign state at now
func portalCampaignState(state string, now time.Time) (clause.Expression, error) {
	return portalStateCondition(state, col(database.CAMPAIGN_TABLE, "closed_at"), col(database.CAMPAIGN_TABLE, "send_start_at"), now)
}

// ListCampaigns returns one page of the campaigns of a company in a state
func (r *Portal) ListCampaigns(
	ctx context.Context,
	companyID uuid.UUID,
	state string,
	now time.Time,
	withTest bool,
	q *vo.QueryArgs,
) ([]PortalCampaignRow, bool, error) {
	cond, err := portalCampaignState(state, now)
	if err != nil {
		return nil, false, err
	}
	db := selectTableColumns(r.portalCampaigns(ctx, companyID, withTest), database.CAMPAIGN_TABLE, portalCampaignColumns).Where(cond)
	db, err = portalPage(db, q, PortalCampaignSortColumns, portalCampaignSort, portalNameSearch, idCol(database.CAMPAIGN_TABLE))
	if err != nil {
		return nil, false, err
	}
	rows := []PortalCampaignRow{}
	if err := db.Scan(&rows).Error; err != nil {
		return nil, false, errs.Wrap(err)
	}
	more := trimPeek(&rows, q)
	return rows, more, nil
}

// RecentCampaigns returns the newest campaigns of a company, upcoming ones
// only when withUpcoming is set and test campaigns only when withTest is set
func (r *Portal) RecentCampaigns(
	ctx context.Context,
	companyID uuid.UUID,
	now time.Time,
	withUpcoming bool,
	withTest bool,
	limit int,
) ([]PortalCampaignRow, error) {
	db := selectTableColumns(r.portalCampaigns(ctx, companyID, withTest), database.CAMPAIGN_TABLE, portalCampaignColumns)
	if !withUpcoming {
		db = db.Where(portalNotUpcoming(col(database.CAMPAIGN_TABLE, "closed_at"), col(database.CAMPAIGN_TABLE, "send_start_at"), now))
	}
	rows := []PortalCampaignRow{}
	err := db.
		Order(clause.OrderByColumn{Column: col(database.CAMPAIGN_TABLE, "created_at"), Desc: true}).
		Order(clause.OrderByColumn{Column: idCol(database.CAMPAIGN_TABLE)}).
		Limit(limit).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return rows, nil
}

// CountCampaigns counts the campaigns of a company in a state
func (r *Portal) CountCampaigns(ctx context.Context, companyID uuid.UUID, state string, now time.Time, withTest bool) (int64, error) {
	cond, err := portalCampaignState(state, now)
	if err != nil {
		return 0, err
	}
	var n int64
	if err := r.portalCampaigns(ctx, companyID, withTest).Where(cond).Count(&n).Error; err != nil {
		return 0, errs.Wrap(err)
	}
	return n, nil
}

// GetCampaign returns a campaign of a company the portal may show
func (r *Portal) GetCampaign(ctx context.Context, companyID uuid.UUID, id uuid.UUID, withTest bool) (*PortalCampaignRow, error) {
	rows := []PortalCampaignRow{}
	err := selectTableColumns(r.portalCampaigns(ctx, companyID, withTest), database.CAMPAIGN_TABLE, portalCampaignColumns).
		Where(clause.Eq{Column: idCol(database.CAMPAIGN_TABLE), Value: id}).
		Limit(1).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if len(rows) == 0 {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return &rows[0], nil
}

// campaignPeople is the condition of a campaign recipient row that is a
// person, as the result counts read it
func campaignPeople() clause.Expression {
	return clause.Or(
		clause.Neq{Column: col(database.CAMPAIGN_RECIPIENT_TABLE_NAME, "recipient_id"), Value: nil},
		clause.Neq{Column: col(database.CAMPAIGN_RECIPIENT_TABLE_NAME, "anonymized_id"), Value: nil},
	)
}

// CampaignRecipientCounts counts the people of each campaign
func (r *Portal) CampaignRecipientCounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]int64, error) {
	out := map[uuid.UUID]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	type row struct {
		CampaignID uuid.UUID
		Count      int64
	}
	rows := []row{}
	campaignID := col(database.CAMPAIGN_RECIPIENT_TABLE_NAME, "campaign_id")
	err := r.DB.WithContext(ctx).
		Model(&database.CampaignRecipient{}).
		Select("? AS campaign_id, COUNT(*) AS count", campaignID).
		Where(clause.IN{Column: campaignID, Values: portalIDValues(ids)}).
		Where(campaignPeople()).
		Clauses(clause.GroupBy{Columns: []clause.Column{campaignID}}).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	for _, r := range rows {
		out[r.CampaignID] = r.Count
	}
	return out, nil
}

// PortalEventPeople is how many people of a campaign had an event of a kind.
// EventID is nil when the kinds were counted as one.
type PortalEventPeople struct {
	CampaignID uuid.UUID
	EventID    *uuid.UUID
	People     int64
}

// CampaignEventPeople counts for each campaign the people with an event of
// the kinds, each person once, as the admin result totals count them: the
// recipients and the pseudonyms each counted distinct. With asOne the kinds
// count together, so a person with two of them counts once. One query,
// whatever the number of campaigns.
func (r *Portal) CampaignEventPeople(
	ctx context.Context,
	campaignIDs []uuid.UUID,
	eventIDs []uuid.UUID,
	asOne bool,
) ([]PortalEventPeople, error) {
	out := []PortalEventPeople{}
	if len(campaignIDs) == 0 || len(eventIDs) == 0 {
		return out, nil
	}
	ce := database.CAMPAIGN_EVENT_TABLE
	campaignID, eventID := col(ce, "campaign_id"), col(ce, "event_id")
	group := []clause.Column{campaignID}
	if !asOne {
		group = append(group, eventID)
	}
	rows := []struct {
		CampaignID uuid.UUID
		EventID    *uuid.UUID
		Named      int64
		Pseudonyms int64
	}{}
	db := r.DB.WithContext(ctx).Model(&database.CampaignEvent{})
	if asOne {
		db = db.Select("? AS campaign_id, COUNT(DISTINCT ?) AS named, COUNT(DISTINCT ?) AS pseudonyms",
			campaignID, col(ce, "recipient_id"), col(ce, "anonymized_id"))
	} else {
		db = db.Select("? AS campaign_id, ? AS event_id, COUNT(DISTINCT ?) AS named, COUNT(DISTINCT ?) AS pseudonyms",
			campaignID, eventID, col(ce, "recipient_id"), col(ce, "anonymized_id"))
	}
	err := db.
		Where(clause.IN{Column: campaignID, Values: portalIDValues(campaignIDs)}).
		Where(clause.IN{Column: eventID, Values: portalIDValues(eventIDs)}).
		Clauses(clause.GroupBy{Columns: group}).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	for _, row := range rows {
		out = append(out, PortalEventPeople{CampaignID: row.CampaignID, EventID: row.EventID, People: row.Named + row.Pseudonyms})
	}
	return out, nil
}

// PortalTemplateLanguage is a template and language the recipients of a
// campaign were stamped with. TemplateID is nil on rows from before template
// pools, they use the campaign template. Language is nil or empty on rows
// planned before languages, they use the template language.
type PortalTemplateLanguage struct {
	TemplateID *uuid.UUID
	Language   *string
}

// CampaignTemplateLanguages returns each template and language pair the
// recipients of a campaign have, each pair once
func (r *Portal) CampaignTemplateLanguages(ctx context.Context, campaignID uuid.UUID) ([]PortalTemplateLanguage, error) {
	cr := database.CAMPAIGN_RECIPIENT_TABLE_NAME
	templateID, language := col(cr, "campaign_template_id"), col(cr, "language")
	rows := []PortalTemplateLanguage{}
	err := r.DB.WithContext(ctx).Model(&database.CampaignRecipient{}).
		Select("? AS template_id, ? AS language", templateID, language).
		Where(clause.Eq{Column: col(cr, "campaign_id"), Value: campaignID}).
		Clauses(clause.GroupBy{Columns: []clause.Column{templateID, language}}).
		Limit(portalGroupsMax).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return rows, nil
}

func portalIDValues(ids []uuid.UUID) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// PortalPersonRow is a person of a campaign or a program with the fields of
// the recipient the portal shows. RecipientID is nil for a deleted
// recipient.
type PortalPersonRow struct {
	RecipientID        *uuid.UUID
	RecipientCompanyID *uuid.UUID
	FirstName          *string
	LastName           *string
	Email              *string
	Department         *string
	SentAt             *time.Time
	Status             string
}

// ownOrDeletedRecipient matches a row whose recipient is of the company or
// was deleted. A recipient of another company or a global one is left out,
// the portal never names them.
func ownOrDeletedRecipient(table string, companyID uuid.UUID) clause.Expression {
	return clause.Or(
		clause.Eq{Column: col(table, "recipient_id"), Value: nil},
		clause.Eq{Column: companyColumn(database.RECIPIENT_TABLE), Value: companyID},
	)
}

// CampaignPeoplePage returns one page of the people of a campaign that are
// recipients of the company
func (r *Portal) CampaignPeoplePage(
	ctx context.Context,
	companyID uuid.UUID,
	campaignID uuid.UUID,
	q *vo.QueryArgs,
) ([]PortalPersonRow, bool, error) {
	cr := database.CAMPAIGN_RECIPIENT_TABLE_NAME
	rt := database.RECIPIENT_TABLE
	db := r.DB.WithContext(ctx).
		Model(&database.CampaignRecipient{}).
		Joins(LeftJoinOn(cr, "recipient_id", rt, "id"))
	db = selectColumns(db,
		selectCol(cr, "recipient_id"),
		selectColAs(rt, "company_id", "recipient_company_id"),
		selectCol(rt, "first_name"),
		selectCol(rt, "last_name"),
		selectCol(rt, "email"),
		selectCol(rt, "department"),
		selectCol(cr, "sent_at"),
	).
		Where(clause.Eq{Column: col(cr, "campaign_id"), Value: campaignID}).
		Where(campaignPeople()).
		Where(ownOrDeletedRecipient(cr, companyID))
	db, err := portalPage(db, q, PortalPeopleSortColumns, portalPeopleSort, portalRecipientSearch, idCol(cr))
	if err != nil {
		return nil, false, err
	}
	rows := []PortalPersonRow{}
	if err := db.Scan(&rows).Error; err != nil {
		return nil, false, errs.Wrap(err)
	}
	more := trimPeek(&rows, q)
	return rows, more, nil
}

// PortalEventRow is an event of a campaign with the recipient name
type PortalEventRow struct {
	ID          uuid.UUID
	EventID     uuid.UUID
	RecipientID *uuid.UUID
	CreatedAt   time.Time
	FirstName   *string
	LastName    *string
	IPAddress   string
	UserAgent   string
}

// CampaignFirstEvents returns the first event of each kind of each of the
// recipients of a campaign, oldest first. Repeated events of a kind are one
// row, so no number of them can push another kind out.
func (r *Portal) CampaignFirstEvents(
	ctx context.Context,
	campaignID uuid.UUID,
	recipientIDs []uuid.UUID,
	eventIDs []uuid.UUID,
) ([]PortalEventRow, error) {
	rows := []PortalEventRow{}
	if len(recipientIDs) == 0 || len(eventIDs) == 0 {
		return rows, nil
	}
	ce := database.CAMPAIGN_EVENT_TABLE
	eventID, recipientID := col(ce, "event_id"), col(ce, "recipient_id")
	found := []struct {
		EventID     uuid.UUID
		RecipientID *uuid.UUID
		FirstJulian *float64
	}{}
	err := r.DB.WithContext(ctx).Model(&database.CampaignEvent{}).
		Select("? AS event_id, ? AS recipient_id, MIN(?) AS first_julian", eventID, recipientID, julianDay(col(ce, "created_at"))).
		Where(clause.Eq{Column: col(ce, "campaign_id"), Value: campaignID}).
		Where(clause.IN{Column: recipientID, Values: portalIDValues(recipientIDs)}).
		Where(clause.IN{Column: eventID, Values: portalIDValues(eventIDs)}).
		Clauses(clause.GroupBy{Columns: []clause.Column{recipientID, eventID}}).
		Limit(portalFirstEventsMax).
		Scan(&found).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	for _, f := range found {
		if f.FirstJulian == nil {
			continue
		}
		rows = append(rows, PortalEventRow{EventID: f.EventID, RecipientID: f.RecipientID, CreatedAt: julianToTime(*f.FirstJulian)})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].CreatedAt.Before(rows[j].CreatedAt) })
	return rows, nil
}

// CampaignEventPage returns one page of the events of kinds of a campaign
// with the recipient name, leaving out the events of a recipient of another
// company or a global one. Submitted data and metadata are never read.
func (r *Portal) CampaignEventPage(
	ctx context.Context,
	companyID uuid.UUID,
	campaignID uuid.UUID,
	eventIDs []uuid.UUID,
	withClient bool,
	q *vo.QueryArgs,
) ([]PortalEventRow, bool, error) {
	rows := []PortalEventRow{}
	if len(eventIDs) == 0 {
		return rows, false, nil
	}
	ce := database.CAMPAIGN_EVENT_TABLE
	rt := database.RECIPIENT_TABLE
	columns := []SelectColumn{
		selectCol(ce, "id"),
		selectCol(ce, "event_id"),
		selectCol(ce, "recipient_id"),
		selectCol(ce, "created_at"),
		selectCol(rt, "first_name"),
		selectCol(rt, "last_name"),
	}
	if withClient {
		columns = append(columns, selectCol(ce, "ip_address"), selectCol(ce, "user_agent"))
	}
	db := selectColumns(r.DB.WithContext(ctx).Model(&database.CampaignEvent{}).
		Joins(LeftJoinOn(ce, "recipient_id", rt, "id")), columns...).
		Where(clause.Eq{Column: col(ce, "campaign_id"), Value: campaignID}).
		Where(clause.IN{Column: col(ce, "event_id"), Values: portalIDValues(eventIDs)}).
		Where(ownOrDeletedRecipient(ce, companyID))
	if q == nil || q.OrderBy == "" {
		db = db.Order(clause.OrderByColumn{Column: col(ce, "created_at"), Desc: true})
	}
	db, err := portalPage(db, q, PortalEventSortColumns, portalEventSort, nil, idCol(ce))
	if err != nil {
		return nil, false, err
	}
	if err := db.Scan(&rows).Error; err != nil {
		return nil, false, errs.Wrap(err)
	}
	more := trimPeek(&rows, q)
	return rows, more, nil
}

// PortalProgramRow is a program as the portal reads it
type PortalProgramRow struct {
	ID            uuid.UUID
	Name          string
	StartAt       *time.Time
	EndAt         *time.Time
	ClosedAt      *time.Time
	AnonymizedAt  *time.Time
	AnonymizingAt *time.Time
	IsAnonymous   bool
}

var portalProgramColumns = []string{
	"id", "name", "start_at", "end_at", "closed_at", "anonymized_at", "anonymizing_at", "is_anonymous",
}

// portalPrograms are the programs of a company the portal may list: never
// a draft, which has no start, and never one being deleted
func (r *Portal) portalPrograms(ctx context.Context, companyID uuid.UUID) *gorm.DB {
	return r.DB.WithContext(ctx).Model(&database.Program{}).
		Where(clause.Eq{Column: companyColumn(database.PROGRAM_TABLE), Value: companyID}).
		Where(clause.Neq{Column: col(database.PROGRAM_TABLE, "start_at"), Value: nil}).
		Where(clause.Eq{Column: col(database.PROGRAM_TABLE, "deleting_at"), Value: nil})
}

// portalProgramState is the condition of a program state at now. A listed
// program always has a start.
func portalProgramState(state string, now time.Time) (clause.Expression, error) {
	return portalStateCondition(state, col(database.PROGRAM_TABLE, "closed_at"), col(database.PROGRAM_TABLE, "start_at"), now)
}

// ListPrograms returns one page of the programs of a company in a state
func (r *Portal) ListPrograms(
	ctx context.Context,
	companyID uuid.UUID,
	state string,
	now time.Time,
	q *vo.QueryArgs,
) ([]PortalProgramRow, bool, error) {
	cond, err := portalProgramState(state, now)
	if err != nil {
		return nil, false, err
	}
	db := selectTableColumns(r.portalPrograms(ctx, companyID), database.PROGRAM_TABLE, portalProgramColumns).Where(cond)
	db, err = portalPage(db, q, PortalProgramSortColumns, portalProgramSort, portalProgramSearch, idCol(database.PROGRAM_TABLE))
	if err != nil {
		return nil, false, err
	}
	rows := []PortalProgramRow{}
	if err := db.Scan(&rows).Error; err != nil {
		return nil, false, errs.Wrap(err)
	}
	more := trimPeek(&rows, q)
	return rows, more, nil
}

// RecentPrograms returns the newest programs of a company, upcoming ones
// only when withUpcoming is set
func (r *Portal) RecentPrograms(
	ctx context.Context,
	companyID uuid.UUID,
	now time.Time,
	withUpcoming bool,
	limit int,
) ([]PortalProgramRow, error) {
	db := selectTableColumns(r.portalPrograms(ctx, companyID), database.PROGRAM_TABLE, portalProgramColumns)
	if !withUpcoming {
		db = db.Where(portalNotUpcoming(col(database.PROGRAM_TABLE, "closed_at"), col(database.PROGRAM_TABLE, "start_at"), now))
	}
	rows := []PortalProgramRow{}
	err := db.
		Order(clause.OrderByColumn{Column: col(database.PROGRAM_TABLE, "start_at"), Desc: true}).
		Order(clause.OrderByColumn{Column: idCol(database.PROGRAM_TABLE)}).
		Limit(limit).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return rows, nil
}

// CountPrograms counts the programs of a company in a state
func (r *Portal) CountPrograms(ctx context.Context, companyID uuid.UUID, state string, now time.Time) (int64, error) {
	cond, err := portalProgramState(state, now)
	if err != nil {
		return 0, err
	}
	var n int64
	if err := r.portalPrograms(ctx, companyID).Where(cond).Count(&n).Error; err != nil {
		return 0, errs.Wrap(err)
	}
	return n, nil
}

// GetProgram returns a program of a company the portal may show
func (r *Portal) GetProgram(ctx context.Context, companyID uuid.UUID, id uuid.UUID) (*PortalProgramRow, error) {
	rows := []PortalProgramRow{}
	err := selectTableColumns(r.portalPrograms(ctx, companyID), database.PROGRAM_TABLE, portalProgramColumns).
		Where(clause.Eq{Column: idCol(database.PROGRAM_TABLE), Value: id}).
		Limit(1).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if len(rows) == 0 {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return &rows[0], nil
}

// EnrollmentPage returns one page of the people of a program that still
// have their recipient and are recipients of the company
func (r *Portal) EnrollmentPage(
	ctx context.Context,
	companyID uuid.UUID,
	programID uuid.UUID,
	q *vo.QueryArgs,
) ([]PortalPersonRow, bool, error) {
	pe := database.PROGRAM_ENROLLMENT_TABLE
	rt := database.RECIPIENT_TABLE
	db := r.DB.WithContext(ctx).
		Model(&database.ProgramEnrollment{}).
		Joins(LeftJoinOn(pe, "recipient_id", rt, "id"))
	db = selectColumns(db,
		selectCol(pe, "recipient_id"),
		selectColAs(rt, "company_id", "recipient_company_id"),
		selectCol(rt, "first_name"),
		selectCol(rt, "last_name"),
		selectCol(rt, "email"),
		selectCol(rt, "department"),
		selectCol(pe, "status"),
	).
		Where(clause.Eq{Column: col(pe, "program_id"), Value: programID}).
		Where(clause.Neq{Column: col(pe, "recipient_id"), Value: nil}).
		Where(clause.Eq{Column: companyColumn(rt), Value: companyID})
	db, err := portalPage(db, q, PortalEnrollmentSortColumns, portalEnrollmentSort, portalRecipientSearch, idCol(pe))
	if err != nil {
		return nil, false, err
	}
	rows := []PortalPersonRow{}
	if err := db.Scan(&rows).Error; err != nil {
		return nil, false, errs.Wrap(err)
	}
	more := trimPeek(&rows, q)
	return rows, more, nil
}

// IsEnrolled reports whether a recipient is a person of a program
func (r *Portal) IsEnrolled(ctx context.Context, programID, recipientID uuid.UUID) (bool, error) {
	var n int64
	err := r.DB.WithContext(ctx).
		Model(&database.ProgramEnrollment{}).
		Where(clause.Eq{Column: col(database.PROGRAM_ENROLLMENT_TABLE, "program_id"), Value: programID}).
		Where(clause.Eq{Column: col(database.PROGRAM_ENROLLMENT_TABLE, "recipient_id"), Value: recipientID}).
		Count(&n).Error
	if err != nil {
		return false, errs.Wrap(err)
	}
	return n > 0, nil
}

// PortalRecipientRow is a recipient as the portal reads it
type PortalRecipientRow struct {
	ID         uuid.UUID
	FirstName  string
	LastName   string
	Email      *string
	Phone      *string
	Department string
	Position   string
	City       string
	Country    string
	Misc       string
}

// portalRecipients are the recipients of a company that are not deleted
func (r *Portal) portalRecipients(ctx context.Context, companyID uuid.UUID) *gorm.DB {
	return r.DB.WithContext(ctx).Model(&database.Recipient{}).
		Where(clause.Eq{Column: companyColumn(database.RECIPIENT_TABLE), Value: companyID}).
		Where(clause.Eq{Column: col(database.RECIPIENT_TABLE, "deleted_at"), Value: nil})
}

// ListRecipients returns one page of the recipients of a company
func (r *Portal) ListRecipients(ctx context.Context, companyID uuid.UUID, q *vo.QueryArgs) ([]PortalRecipientRow, bool, error) {
	return r.recipientPage(selectTableColumns(r.portalRecipients(ctx, companyID), database.RECIPIENT_TABLE, portalRecipientColumns), q)
}

func (r *Portal) recipientPage(db *gorm.DB, q *vo.QueryArgs) ([]PortalRecipientRow, bool, error) {
	db, err := portalPage(db, q, PortalRecipientSortColumns, portalRecipientSort, portalRecipientSearch, idCol(database.RECIPIENT_TABLE))
	if err != nil {
		return nil, false, err
	}
	rows := []PortalRecipientRow{}
	if err := db.Scan(&rows).Error; err != nil {
		return nil, false, errs.Wrap(err)
	}
	more := trimPeek(&rows, q)
	return rows, more, nil
}

// CountRecipients counts the recipients of a company
func (r *Portal) CountRecipients(ctx context.Context, companyID uuid.UUID) (int64, error) {
	var n int64
	if err := r.portalRecipients(ctx, companyID).Count(&n).Error; err != nil {
		return 0, errs.Wrap(err)
	}
	return n, nil
}

// GetRecipient returns a recipient of a company
func (r *Portal) GetRecipient(ctx context.Context, companyID uuid.UUID, id uuid.UUID) (*PortalRecipientRow, error) {
	rows := []PortalRecipientRow{}
	err := selectTableColumns(r.portalRecipients(ctx, companyID), database.RECIPIENT_TABLE, portalRecipientColumns).
		Where(clause.Eq{Column: idCol(database.RECIPIENT_TABLE), Value: id}).
		Limit(1).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if len(rows) == 0 {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return &rows[0], nil
}

// PortalGroupRow is a recipient group as the portal reads it
type PortalGroupRow struct {
	ID          uuid.UUID
	Name        string
	IsDynamic   bool
	FilterField string
	FilterValue string
}

// portalGroups are the recipient groups of a company that are not being
// deleted
func (r *Portal) portalGroups(ctx context.Context, companyID uuid.UUID) *gorm.DB {
	return r.DB.WithContext(ctx).Model(&database.RecipientGroup{}).
		Where(clause.Eq{Column: companyColumn(database.RECIPIENT_GROUP_TABLE), Value: companyID}).
		Where(clause.Eq{Column: col(database.RECIPIENT_GROUP_TABLE, "deleting_at"), Value: nil})
}

var portalGroupColumns = []string{"id", "name", "is_dynamic", "filter_field", "filter_value"}

// ListGroups returns one page of the recipient groups of a company
func (r *Portal) ListGroups(ctx context.Context, companyID uuid.UUID, q *vo.QueryArgs) ([]PortalGroupRow, bool, error) {
	db := selectTableColumns(r.portalGroups(ctx, companyID), database.RECIPIENT_GROUP_TABLE, portalGroupColumns)
	db, err := portalPage(db, q, PortalGroupSortColumns, portalGroupSort, portalGroupSearch, idCol(database.RECIPIENT_GROUP_TABLE))
	if err != nil {
		return nil, false, err
	}
	rows := []PortalGroupRow{}
	if err := db.Scan(&rows).Error; err != nil {
		return nil, false, errs.Wrap(err)
	}
	more := trimPeek(&rows, q)
	return rows, more, nil
}

// GetGroup returns a recipient group of a company
func (r *Portal) GetGroup(ctx context.Context, companyID uuid.UUID, id uuid.UUID) (*PortalGroupRow, error) {
	rows := []PortalGroupRow{}
	err := selectTableColumns(r.portalGroups(ctx, companyID), database.RECIPIENT_GROUP_TABLE, portalGroupColumns).
		Where(clause.Eq{Column: idCol(database.RECIPIENT_GROUP_TABLE), Value: id}).
		Limit(1).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if len(rows) == 0 {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return &rows[0], nil
}

// GroupRecipients returns one page of the members of a group of a company.
// The group must be checked to be of the company first.
func (r *Portal) GroupRecipients(
	ctx context.Context,
	companyID uuid.UUID,
	groupID uuid.UUID,
	q *vo.QueryArgs,
) ([]PortalRecipientRow, bool, error) {
	members, err := (&RecipientGroup{DB: r.DB}).MemberIDsQuery(ctx, &groupID)
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	db := selectTableColumns(r.portalRecipients(ctx, companyID), database.RECIPIENT_TABLE, portalRecipientColumns).
		Where("? IN (?)", idCol(database.RECIPIENT_TABLE), members)
	return r.recipientPage(db, q)
}

// StaticGroupSizes counts the members of static groups in one query, as the
// admin counts them: members whose recipient exists and is not disabled by
// SCIM. The groups must be checked to be of the company first.
func (r *Portal) StaticGroupSizes(ctx context.Context, groupIDs []uuid.UUID) (map[uuid.UUID]int64, error) {
	out := map[uuid.UUID]int64{}
	if len(groupIDs) == 0 {
		return out, nil
	}
	jt := database.RECIPIENT_GROUP_RECIPIENT_TABLE
	rt := database.RECIPIENT_TABLE
	groupID := col(jt, "recipient_group_id")
	rows := []struct {
		RecipientGroupID uuid.UUID
		Count            int64
	}{}
	err := r.DB.WithContext(ctx).
		Model(&database.RecipientGroupRecipient{}).
		Joins(LeftJoinOn(jt, "recipient_id", rt, "id")).
		Select("? AS recipient_group_id, COUNT(*) AS count", groupID).
		Where(clause.IN{Column: groupID, Values: portalIDValues(groupIDs)}).
		Where(clause.Neq{Column: idCol(rt), Value: nil}).
		Where(clause.Eq{Column: col(rt, "scim_soft_deleted_at"), Value: nil}).
		Clauses(clause.GroupBy{Columns: []clause.Column{groupID}}).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	for _, row := range rows {
		out[row.RecipientGroupID] = row.Count
	}
	return out, nil
}

// RecipientGroups returns the groups of a company a recipient is in, the
// static ones by membership and the dynamic ones by their filter, at most
// portalGroupsMax
func (r *Portal) RecipientGroups(
	ctx context.Context,
	companyID uuid.UUID,
	recipient *PortalRecipientRow,
) ([]PortalGroupRow, error) {
	gt := database.RECIPIENT_GROUP_TABLE
	jt := database.RECIPIENT_GROUP_RECIPIENT_TABLE
	static := []PortalGroupRow{}
	err := selectColumns(r.DB.WithContext(ctx).Model(&database.RecipientGroupRecipient{}).
		Joins(LeftJoinOn(jt, "recipient_group_id", gt, "id")),
		selectCol(gt, "id"),
		selectCol(gt, "name"),
	).
		Where(clause.Eq{Column: col(jt, "recipient_id"), Value: recipient.ID}).
		Where(clause.Eq{Column: companyColumn(gt), Value: companyID}).
		Where(clause.Eq{Column: col(gt, "deleting_at"), Value: nil}).
		Where(clause.Eq{Column: col(gt, "is_dynamic"), Value: false}).
		Order(clause.OrderByColumn{Column: col(gt, "name")}).
		Limit(portalGroupsMax).
		Scan(&static).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	dynamic := []PortalGroupRow{}
	err = selectTableColumns(r.portalGroups(ctx, companyID), gt, portalGroupColumns).
		Where(clause.Eq{Column: col(gt, "is_dynamic"), Value: true}).
		Order(clause.OrderByColumn{Column: col(gt, "name")}).
		Limit(portalDynamicMax).
		Scan(&dynamic).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	out := static
	for _, g := range dynamic {
		if len(out) >= portalGroupsMax {
			break
		}
		if recipientFieldValue(recipient, g.FilterField) == g.FilterValue {
			out = append(out, g)
		}
	}
	return out, nil
}

// recipientFieldValue is the value of a field a dynamic group filters on
func recipientFieldValue(r *PortalRecipientRow, field string) string {
	switch field {
	case "position":
		return r.Position
	case "department":
		return r.Department
	case "city":
		return r.City
	case "country":
		return r.Country
	case "misc":
		return r.Misc
	}
	// an unknown field never matches
	return "\x00"
}

// PortalSendRow is one send to a recipient: a campaign of the company, or a
// hidden campaign of a program when ProgramID is set
type PortalSendRow struct {
	CampaignID   uuid.UUID
	CampaignName string
	ProgramID    *uuid.UUID
	SentAt       *time.Time
	IsTest       bool
	IsTraining   bool
}

// RecipientSends returns the sends to a recipient in the campaigns of a
// company that are not anonymous, test campaigns only when withTest is set,
// newest first and at most portalHistoryMax. The program sends are those of
// every program; the caller keeps the programs it may show.
func (r *Portal) RecipientSends(ctx context.Context, companyID uuid.UUID, recipientID uuid.UUID, withTest bool) ([]PortalSendRow, error) {
	cr := database.CAMPAIGN_RECIPIENT_TABLE_NAME
	ct := database.CAMPAIGN_TABLE
	rows := []PortalSendRow{}
	db := selectColumns(r.DB.WithContext(ctx).Model(&database.CampaignRecipient{}).
		Joins(LeftJoinOn(cr, "campaign_id", ct, "id")),
		selectCol(cr, "campaign_id"),
		selectColAs(ct, "name", "campaign_name"),
		selectCol(ct, "program_id"),
		selectCol(cr, "sent_at"),
		selectCol(ct, "is_test"),
		selectCol(ct, "is_training"),
	).
		Where(clause.Eq{Column: col(cr, "recipient_id"), Value: recipientID}).
		Where(clause.Neq{Column: col(cr, "sent_at"), Value: nil}).
		Where(clause.Eq{Column: companyColumn(ct), Value: companyID}).
		Where(clause.Eq{Column: col(ct, "is_anonymous"), Value: false})
	err := withoutTestCampaigns(db, ct, withTest).
		Order(clause.OrderByColumn{Column: col(cr, "sent_at"), Desc: true}).
		Order(clause.OrderByColumn{Column: col(cr, "id")}).
		Limit(portalHistoryMax).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return rows, nil
}

// PortalCampaignEventKind is an event kind a recipient had in a campaign
type PortalCampaignEventKind struct {
	CampaignID uuid.UUID
	EventID    uuid.UUID
}

// RecipientEventKinds returns which events of kinds a recipient had in
// campaigns, each kind once per campaign
func (r *Portal) RecipientEventKinds(
	ctx context.Context,
	recipientID uuid.UUID,
	campaignIDs []uuid.UUID,
	eventIDs []uuid.UUID,
) ([]PortalCampaignEventKind, error) {
	rows := []PortalCampaignEventKind{}
	if len(campaignIDs) == 0 || len(eventIDs) == 0 {
		return rows, nil
	}
	ce := database.CAMPAIGN_EVENT_TABLE
	err := selectColumns(r.DB.WithContext(ctx).Model(&database.CampaignEvent{}),
		selectCol(ce, "campaign_id"),
		selectCol(ce, "event_id"),
	).
		Where(clause.Eq{Column: col(ce, "recipient_id"), Value: recipientID}).
		Where(clause.IN{Column: col(ce, "campaign_id"), Values: portalIDValues(campaignIDs)}).
		Where(clause.IN{Column: col(ce, "event_id"), Values: portalIDValues(eventIDs)}).
		Clauses(clause.GroupBy{Columns: []clause.Column{col(ce, "campaign_id"), col(ce, "event_id")}}).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return rows, nil
}

// PortalTotals are the summed results of the completed campaigns of a
// company
type PortalTotals struct {
	Campaigns           int64
	TotalRecipients     int64
	EmailsSent          int64
	TrackingPixelLoaded int64
	WebsiteVisits       int64
	DataSubmissions     int64
	Reported            int64
}

// completedStats are the stats rows of the completed campaigns of a company
// the portal may list, test campaigns only when withTest is set
func (r *Portal) completedStats(ctx context.Context, companyID uuid.UUID, withTest bool) *gorm.DB {
	completed, _ := portalCampaignState(model.PortalStateCompleted, time.Now())
	ct := database.CAMPAIGN_TABLE
	campaigns := withoutTestCampaigns(r.DB.Session(&gorm.Session{NewDB: true}).
		Model(&database.Campaign{}).
		Select("?", idCol(ct)).
		Where(clause.Eq{Column: companyColumn(ct), Value: companyID}).
		Where(notProgramCampaign), ct, withTest).
		Where(completed)
	st := database.CAMPAIGN_STATS_TABLE
	return r.DB.WithContext(ctx).Model(&database.CampaignStats{}).
		Where(clause.Eq{Column: companyColumn(st), Value: companyID}).
		Where("? IN (?)", col(st, "campaign_id"), campaigns)
}

// CompletedTotals sums the results of the completed phishing campaigns of a
// company. Training campaigns count page visits of the training, not clicks
// on a lure, so they are left out.
func (r *Portal) CompletedTotals(ctx context.Context, companyID uuid.UUID, withTest bool) (*PortalTotals, error) {
	out := &PortalTotals{}
	st := database.CAMPAIGN_STATS_TABLE
	err := r.completedStats(ctx, companyID, withTest).
		Where(clause.Eq{Column: col(st, "is_training"), Value: false}).
		Select(`COUNT(*) AS campaigns,
			COALESCE(SUM(?), 0) AS total_recipients,
			COALESCE(SUM(?), 0) AS emails_sent,
			COALESCE(SUM(?), 0) AS tracking_pixel_loaded,
			COALESCE(SUM(?), 0) AS website_visits,
			COALESCE(SUM(?), 0) AS data_submissions,
			COALESCE(SUM(?), 0) AS reported`,
			col(st, "total_recipients"), col(st, "emails_sent"), col(st, "tracking_pixel_loaded"),
			col(st, "website_visits"), col(st, "data_submissions"), col(st, "reported")).
		Scan(out).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return out, nil
}

// CompletedTrend returns the stats of the newest completed campaigns of a
// company, at most portalTrendMax, newest first
func (r *Portal) CompletedTrend(ctx context.Context, companyID uuid.UUID, withTest bool) ([]database.CampaignStats, error) {
	st := database.CAMPAIGN_STATS_TABLE
	rows := []database.CampaignStats{}
	err := selectTableColumns(r.completedStats(ctx, companyID, withTest), st, []string{
		"campaign_id", "campaign_name", "campaign_start_date", "campaign_closed_at", "is_training",
		"total_recipients", "emails_sent", "tracking_pixel_loaded", "website_visits", "data_submissions",
		"reported", "training_started", "training_completed",
	}).
		Order(clause.OrderByColumn{Column: col(st, "campaign_closed_at"), Desc: true}).
		Order(clause.OrderByColumn{Column: idCol(st)}).
		Limit(portalTrendMax).
		Scan(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return rows, nil
}
