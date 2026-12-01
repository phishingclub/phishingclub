package seed

import (
	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RecipientLowercaseReport summarises a lowercase-recipient-emails run.
type RecipientLowercaseReport struct {
	GroupsProcessed  int
	DuplicateGroups  int
	RecipientsMerged int
	EmailsLowercased int
	// ScopeConflicts counts the recipients left as they are because their
	// lowered email is the email of a recipient in the other scope, a
	// recipient without a company against a recipient of a company. Each is
	// logged as a warning, to fix by hand.
	ScopeConflicts int
}

// LowercaseRecipientEmails normalises every recipient email to lowercase and
// merges recipients of the same company that are the same address apart from
// casing into one canonical lowercased recipient. recipients of different
// companies are never merged, and the recipients without a company form a
// group of their own. for each group the already lowercased row is
// kept, otherwise the oldest row is kept and lowercased. every reference to a
// merged recipient (campaign membership, group membership, events, device
// codes) is repointed to the survivor, and any membership that would become a
// duplicate is collapsed to one. a recipient without a company is never
// merged with a recipient of a company, and a recipient whose lowered email
// is the email of one in the other scope, apart from ASCII case, is not
// lowered but counted and logged as a conflict to fix by hand. the whole run
// is one transaction and is safe to run more than once.
//
// when dryRun is true the work is performed in a transaction that is rolled
// back, so the report reflects exactly what would change without writing any
// changes.
func LowercaseRecipientEmails(db *gorm.DB, logger *zap.SugaredLogger, dryRun bool) (*RecipientLowercaseReport, error) {
	report := &RecipientLowercaseReport{}
	tx := db.Begin()
	if tx.Error != nil {
		return nil, errs.Wrap(tx.Error)
	}
	if err := lowercaseRecipientEmailsInTx(tx, logger, report); err != nil {
		tx.Rollback()
		return nil, errs.Wrap(errors.Errorf("lowercase recipient emails migration failed: %w", err))
	}
	if dryRun {
		tx.Rollback()
		logger.Infow("lowercase-recipient-emails dry run, no changes written",
			"groupsProcessed", report.GroupsProcessed,
			"duplicateGroups", report.DuplicateGroups,
			"recipientsToMerge", report.RecipientsMerged,
			"emailsToLowercase", report.EmailsLowercased,
			"scopeConflicts", report.ScopeConflicts,
		)
		return report, nil
	}
	if err := tx.Commit().Error; err != nil {
		return nil, errs.Wrap(err)
	}
	logger.Infow("lowercase-recipient-emails migration completed",
		"groupsProcessed", report.GroupsProcessed,
		"duplicateGroups", report.DuplicateGroups,
		"recipientsMerged", report.RecipientsMerged,
		"emailsLowercased", report.EmailsLowercased,
		"scopeConflicts", report.ScopeConflicts,
	)
	return report, nil
}

// the group reads of lowercaseRecipientEmailsInTx. A group is the recipients
// of one company, or those without a company, whose emails are equal after
// lowering. postgres lowers under the C collation, where only the ASCII
// letters change, as sqlite LOWER does, so two addresses sqlite keeps apart
// are not merged. The id tie break is cast to text on postgres, the order
// sqlite gives the text ids. A null company matches a null company: IS on
// sqlite, IS NOT DISTINCT FROM on postgres.
const (
	recipientLowercaseGroupsSQLite = `SELECT company_id, LOWER(email) AS lower_email FROM recipients
		WHERE email IS NOT NULL AND email != ''
		GROUP BY company_id, LOWER(email)
		HAVING COUNT(*) > 1 OR SUM(CASE WHEN email = LOWER(email) THEN 1 ELSE 0 END) < COUNT(*)`
	recipientLowercaseGroupSQLite = `SELECT id, email FROM recipients
		WHERE email IS NOT NULL AND email != '' AND company_id IS ? AND LOWER(email) = ?
		ORDER BY CASE WHEN email = LOWER(email) THEN 0 ELSE 1 END ASC, created_at ASC, id ASC`
	recipientLowercaseGroupsPostgres = `SELECT company_id, LOWER(email COLLATE "C") AS lower_email FROM recipients
		WHERE email IS NOT NULL AND email != ''
		GROUP BY company_id, LOWER(email COLLATE "C")
		HAVING COUNT(*) > 1 OR SUM(CASE WHEN email = LOWER(email COLLATE "C") THEN 1 ELSE 0 END) < COUNT(*)`
	recipientLowercaseGroupPostgres = `SELECT id, email FROM recipients
		WHERE email IS NOT NULL AND email != '' AND company_id IS NOT DISTINCT FROM ? AND LOWER(email COLLATE "C") = ?
		ORDER BY CASE WHEN email = LOWER(email COLLATE "C") THEN 0 ELSE 1 END ASC, created_at ASC, CAST(id AS TEXT) COLLATE "C" ASC`
)

// lowercaseRecipientEmailsInTx performs the normalisation and merge work on the
// given transaction, filling in the report as it goes.
func lowercaseRecipientEmailsInTx(tx *gorm.DB, logger *zap.SugaredLogger, report *RecipientLowercaseReport) error {
	// find every lowercased email that needs work, either because more than
	// one recipient shares it or because the single recipient is not stored
	// lowercased
	var keys []struct {
		CompanyID  *uuid.UUID `gorm:"column:company_id"`
		LowerEmail string     `gorm:"column:lower_email"`
	}
	groupsSQL := recipientLowercaseGroupsSQLite
	if database.IsPostgres(tx) {
		groupsSQL = recipientLowercaseGroupsPostgres
	}
	err := tx.Raw(groupsSQL).Scan(&keys).Error
	if err != nil {
		return errs.Wrap(err)
	}

	for _, k := range keys {
		report.GroupsProcessed++
		// load the group, ordered so the survivor is first: an already
		// lowercased row wins, then the oldest row
		var rows []struct {
			ID    string `gorm:"column:id"`
			Email string `gorm:"column:email"`
		}
		groupSQL := recipientLowercaseGroupSQLite
		if database.IsPostgres(tx) {
			groupSQL = recipientLowercaseGroupPostgres
		}
		err := tx.Raw(groupSQL, k.CompanyID, k.LowerEmail).Scan(&rows).Error
		if err != nil {
			return errs.Wrap(err)
		}
		if len(rows) == 0 {
			continue
		}
		survivor := rows[0]
		if len(rows) > 1 {
			report.DuplicateGroups++
		}
		for _, nonSurvivor := range rows[1:] {
			if err := mergeRecipient(tx, nonSurvivor.ID, survivor.ID); err != nil {
				return errs.Wrap(err)
			}
			report.RecipientsMerged++
		}
		if survivor.Email != k.LowerEmail {
			other, err := recipientInOtherScope(tx, k.CompanyID, k.LowerEmail)
			if err != nil {
				return errs.Wrap(err)
			}
			if other != "" {
				report.ScopeConflicts++
				logger.Warnw("recipient email not lowercased, a recipient in the other scope has the same email, fix by hand",
					"recipient", survivor.ID,
					"email", survivor.Email,
					"companyID", k.CompanyID,
					"otherRecipient", other,
				)
				continue
			}
			if err := tx.Table(database.RECIPIENT_TABLE).
				Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: survivor.ID}).
				Update("email", k.LowerEmail).Error; err != nil {
				return errs.Wrap(err)
			}
			report.EmailsLowercased++
		}
		logger.Debugw("processed recipient email group",
			"email", k.LowerEmail,
			"survivor", survivor.ID,
			"merged", len(rows)-1,
		)
	}
	return nil
}

// recipientInOtherScope returns the id of a recipient in the other scope
// whose email is lowerEmail apart from ASCII case, or empty when there is
// none. The other scope of a recipient without a company (companyID nil) is
// every recipient of a company, the other scope of a recipient of a company
// is the recipients without a company. postgres lowers under the C
// collation, as the group reads do.
func recipientInOtherScope(tx *gorm.DB, companyID *uuid.UUID, lowerEmail string) (string, error) {
	email := clause.Column{Name: "email"}
	match := clause.Expr{SQL: "LOWER(?) = ?", Vars: []any{email, lowerEmail}}
	if database.IsPostgres(tx) {
		match = clause.Expr{SQL: `LOWER(? COLLATE "C") = ?`, Vars: []any{email, lowerEmail}}
	}
	company := clause.Column{Name: "company_id"}
	var scope clause.Expression = clause.Eq{Column: company, Value: nil}
	if companyID == nil {
		scope = clause.Neq{Column: company, Value: nil}
	}
	var ids []string
	err := tx.Table(database.RECIPIENT_TABLE).
		Where(match).
		Where(scope).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}}).
		Limit(1).
		Pluck("id", &ids).Error
	if err != nil || len(ids) == 0 {
		return "", err
	}
	return ids[0], nil
}

// mergeRecipient repoints every reference from fromID to toID, collapsing any
// membership that would otherwise duplicate, then deletes the fromID recipient.
// references are repointed before the delete so no foreign key is left dangling.
func mergeRecipient(tx *gorm.DB, fromID string, toID string) error {
	// campaign membership is unique on (campaign_id, recipient_id), so first
	// drop the rows that the survivor already has for the same campaign
	if err := tx.Exec(
		"DELETE FROM "+database.CAMPAIGN_RECIPIENT_TABLE_NAME+
			" WHERE recipient_id = ? AND campaign_id IN"+
			" (SELECT campaign_id FROM "+database.CAMPAIGN_RECIPIENT_TABLE_NAME+
			" WHERE recipient_id = ?)",
		fromID, toID,
	).Error; err != nil {
		return err
	}
	if err := tx.Exec(
		"UPDATE "+database.CAMPAIGN_RECIPIENT_TABLE_NAME+
			" SET recipient_id = ? WHERE recipient_id = ?",
		toID, fromID,
	).Error; err != nil {
		return err
	}

	// group membership is unique on (recipient_id, recipient_group_id)
	if err := tx.Exec(
		"DELETE FROM "+database.RECIPIENT_GROUP_RECIPIENT_TABLE+
			" WHERE recipient_id = ? AND recipient_group_id IN"+
			" (SELECT recipient_group_id FROM "+database.RECIPIENT_GROUP_RECIPIENT_TABLE+
			" WHERE recipient_id = ?)",
		fromID, toID,
	).Error; err != nil {
		return err
	}
	if err := tx.Exec(
		"UPDATE "+database.RECIPIENT_GROUP_RECIPIENT_TABLE+
			" SET recipient_id = ? WHERE recipient_id = ?",
		toID, fromID,
	).Error; err != nil {
		return err
	}

	// device codes are unique on (campaign_id, recipient_id)
	if err := tx.Exec(
		"DELETE FROM "+database.MICROSOFT_DEVICE_CODE_TABLE+
			" WHERE recipient_id = ? AND campaign_id IN"+
			" (SELECT campaign_id FROM "+database.MICROSOFT_DEVICE_CODE_TABLE+
			" WHERE recipient_id = ?)",
		fromID, toID,
	).Error; err != nil {
		return err
	}
	if err := tx.Exec(
		"UPDATE "+database.MICROSOFT_DEVICE_CODE_TABLE+
			" SET recipient_id = ? WHERE recipient_id = ?",
		toID, fromID,
	).Error; err != nil {
		return err
	}

	// a recipient is enrolled at most once per program, so the enrollment of
	// the merged recipient is dropped where the survivor is in the same
	// program, and the rest move to the survivor
	survivorPrograms := tx.Model(&database.ProgramEnrollment{}).
		Select("program_id").
		Where("recipient_id = ?", toID)
	if err := tx.
		Where("recipient_id = ?", fromID).
		Where("program_id IN (?)", survivorPrograms).
		Delete(&database.ProgramEnrollment{}).Error; err != nil {
		return err
	}
	if err := tx.Model(&database.ProgramEnrollment{}).
		Where("recipient_id = ?", fromID).
		Update("recipient_id", toID).Error; err != nil {
		return err
	}

	// events have no uniqueness on the recipient, so keep them all and repoint
	if err := tx.Exec(
		"UPDATE "+database.CAMPAIGN_EVENT_TABLE+
			" SET recipient_id = ? WHERE recipient_id = ?",
		toID, fromID,
	).Error; err != nil {
		return err
	}

	// the merged recipient now has no references and can be removed
	if err := tx.Exec(
		"DELETE FROM "+database.RECIPIENT_TABLE+" WHERE id = ?",
		fromID,
	).Error; err != nil {
		return err
	}
	return nil
}
