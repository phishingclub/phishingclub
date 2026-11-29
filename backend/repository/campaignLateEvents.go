package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// LateEventCampaign is a campaign that has an event created in the window of
// the late event sweep and takes no new identity or data: it is anonymized,
// or it is closed and its data was anonymized
type LateEventCampaign struct {
	ID               *uuid.UUID
	ClosedAt         *time.Time
	AnonymizedAt     *time.Time
	DataAnonymizedAt *time.Time
}

// GetLateEventCampaigns returns the anonymized campaigns, and the closed
// campaigns with anonymized data, that have an event created at or after
// since. The events are found through the created_at index, so the read
// covers only the events of the window.
func (r *Campaign) GetLateEventCampaigns(ctx context.Context, since time.Time) ([]LateEventCampaign, error) {
	withEvents := r.DB.Session(&gorm.Session{NewDB: true}).
		Model(&database.CampaignEvent{}).
		Select("?", clause.Column{Table: database.CAMPAIGN_EVENT_TABLE, Name: "campaign_id"}).
		Where(clause.Gte{Column: clause.Column{Table: database.CAMPAIGN_EVENT_TABLE, Name: "created_at"}, Value: utils.RFC3339UTC(since)})
	col := func(name string) clause.Column {
		return clause.Column{Table: database.CAMPAIGN_TABLE, Name: name}
	}
	var rows []database.Campaign
	err := r.DB.WithContext(ctx).
		Model(&database.Campaign{}).
		Select("id", "closed_at", "anonymized_at", "data_anonymized_at").
		Where(clause.Expr{SQL: "? IN (?)", Vars: []any{col("id"), withEvents}}).
		Where(clause.Or(
			clause.Neq{Column: col("anonymized_at"), Value: nil},
			clause.And(
				clause.Neq{Column: col("data_anonymized_at"), Value: nil},
				clause.Neq{Column: col("closed_at"), Value: nil},
			),
		)).
		Find(&rows).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	out := make([]LateEventCampaign, 0, len(rows))
	for _, row := range rows {
		out = append(out, LateEventCampaign{
			ID:               row.ID,
			ClosedAt:         row.ClosedAt,
			AnonymizedAt:     row.AnonymizedAt,
			DataAnonymizedAt: row.DataAnonymizedAt,
		})
	}
	return out, nil
}

// lateEvents limits a write to the events of a campaign created at or after
// since
func lateEvents(db *gorm.DB, campaignID *uuid.UUID, since time.Time) *gorm.DB {
	return db.
		Model(&database.CampaignEvent{}).
		Where(clause.Eq{Column: clause.Column{Name: "campaign_id"}, Value: campaignID}).
		Where(clause.Gte{Column: clause.Column{Name: "created_at"}, Value: utils.RFC3339UTC(since)})
}

// AnonymizeLateEvents moves the events of an anonymized campaign created at
// or after since that still name a person off the person and removes their
// submitted data, IP address, user agent and browser metadata. An event
// takes the pseudonym of the person's send when the send still has both,
// else it keeps the pseudonym it has, or none. It returns how many events it
// wrote.
func (r *Campaign) AnonymizeLateEvents(ctx context.Context, campaignID *uuid.UUID, since time.Time) (int64, error) {
	if campaignID == nil {
		return 0, errs.Wrap(errNilCampaignID)
	}
	sendPseudonym := r.DB.Session(&gorm.Session{NewDB: true}).
		Model(&database.CampaignRecipient{}).
		Select("?", clause.Column{Table: database.CAMPAIGN_RECIPIENT_TABLE_NAME, Name: "anonymized_id"}).
		Where(clause.Expr{SQL: "? = ?", Vars: []any{
			clause.Column{Table: database.CAMPAIGN_RECIPIENT_TABLE_NAME, Name: "campaign_id"},
			clause.Column{Table: database.CAMPAIGN_EVENT_TABLE, Name: "campaign_id"},
		}}).
		Where(clause.Expr{SQL: "? = ?", Vars: []any{
			clause.Column{Table: database.CAMPAIGN_RECIPIENT_TABLE_NAME, Name: "recipient_id"},
			clause.Column{Table: database.CAMPAIGN_EVENT_TABLE, Name: "recipient_id"},
		}}).
		Where(clause.Neq{Column: clause.Column{Table: database.CAMPAIGN_RECIPIENT_TABLE_NAME, Name: "anonymized_id"}, Value: nil}).
		Limit(1)
	fields := scrubbedEventFields()
	// both values are read from the row before the update
	fields["anonymized_id"] = clause.Expr{SQL: "COALESCE((?), ?)", Vars: []any{
		sendPseudonym,
		clause.Column{Table: database.CAMPAIGN_EVENT_TABLE, Name: "anonymized_id"},
	}}
	fields["recipient_id"] = nil
	res := lateEvents(r.DB.WithContext(ctx), campaignID, since).
		Where(clause.Neq{Column: clause.Column{Name: "recipient_id"}, Value: nil}).
		Updates(fields)
	if res.Error != nil {
		return 0, errs.Wrap(res.Error)
	}
	return res.RowsAffected, nil
}

// ScrubLateEvents removes the submitted data, IP address, user agent and
// browser metadata of the events of a campaign created at or after since
// that still hold any of them, and keeps who the event is about. It returns
// how many events it wrote.
func (r *Campaign) ScrubLateEvents(ctx context.Context, campaignID *uuid.UUID, since time.Time) (int64, error) {
	if campaignID == nil {
		return 0, errs.Wrap(errNilCampaignID)
	}
	res := lateEvents(r.DB.WithContext(ctx), campaignID, since).
		Where(notScrubbedEvent()).
		Updates(scrubbedEventFields())
	if res.Error != nil {
		return 0, errs.Wrap(res.Error)
	}
	return res.RowsAffected, nil
}

// EndedCampaignIDs returns those of the ids whose campaign is closed,
// anonymized or gone
func (r *Campaign) EndedCampaignIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]struct{}, error) {
	ended := map[uuid.UUID]struct{}{}
	if len(ids) == 0 {
		return ended, nil
	}
	values := make([]any, 0, len(ids))
	for _, id := range ids {
		values = append(values, id)
	}
	open := []uuid.UUID{}
	err := r.DB.WithContext(ctx).
		Model(&database.Campaign{}).
		Where(clause.IN{Column: clause.Column{Name: "id"}, Values: values}).
		Where(clause.Eq{Column: clause.Column{Name: "closed_at"}, Value: nil}).
		Where(clause.Eq{Column: clause.Column{Name: "anonymized_at"}, Value: nil}).
		Pluck("id", &open).Error
	if err != nil {
		return nil, errs.Wrap(err)
	}
	isOpen := make(map[uuid.UUID]struct{}, len(open))
	for _, id := range open {
		isOpen[id] = struct{}{}
	}
	for _, id := range ids {
		if _, ok := isOpen[id]; !ok {
			ended[id] = struct{}{}
		}
	}
	return ended, nil
}
