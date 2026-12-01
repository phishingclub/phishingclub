package database

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	RECIPIENT_TABLE = "recipients"
)

// Recipient is a gorm data model
type Recipient struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null;index;"`
	UpdatedAt *time.Time `gorm:"not null;index"`
	DeletedAt *time.Time `gorm:"index;"`

	// Email is unique within a company, see idx_recipients_company_id_email.
	// A recipient without a company is unique among those, see
	// recipientEmailSharedIndex. Neither index ignores case, the
	// application compares the lowered address before a write.
	Email           *string `gorm:";uniqueIndex:idx_recipients_company_id_email,priority:2"`
	Phone           *string `gorm:";index"`
	ExtraIdentifier *string `gorm:";index"`

	FirstName  string `gorm:";"`
	LastName   string `gorm:";"`
	Position   string `gorm:";"`
	Department string `gorm:";"`
	City       string `gorm:";"`
	Country    string `gorm:";"`
	Misc       string `gorm:";"`
	// Language is a code of the fixed language list (data.Languages), null
	// when not known
	Language     *string `gorm:"type:varchar(16)"`
	ScimUserName string  `gorm:";"`

	// ScimSoftDeletedAt marks a recipient that the IdP has deprovisioned via SCIM
	// but is kept during the retention grace period before being pruned. Null
	// means the recipient is active.
	ScimSoftDeletedAt *time.Time `gorm:"index;"`

	// can belong to
	CompanyID *uuid.UUID `gorm:"type:uuid;index;uniqueIndex:idx_recipients_company_id_email,priority:1"`
	Company   *Company

	// many-to-many
	Groups []RecipientGroup `gorm:"many2many:recipient_group_recipients;"`
}

func (Recipient) TableName() string {
	return RECIPIENT_TABLE
}

// recipientEmailLowerPostgresIndex is the postgres index of the case
// insensitive email lookup. postgres lowers the ASCII letters only, the way
// sqlite LOWER does, under the C collation, and an expression index is used
// only by a query with the same expression, so it indexes
// LOWER(email COLLATE "C").
var recipientEmailLowerPostgresIndex = indexDefinition{
	name: "idx_recipients_email_lower_ascii",
	create: `CREATE INDEX idx_recipients_email_lower_ascii
		ON recipients (LOWER(email COLLATE "C"))`,
	drop: `DROP INDEX IF EXISTS idx_recipients_email_lower_ascii`,
}

// recipientEmailSharedIndex keeps the email of the recipients without a
// company unique. The (company_id, email) index does not, as a unique index
// counts every null company as a different value.
var recipientEmailSharedIndex = indexDefinition{
	name: "idx_recipients_email_shared",
	create: `CREATE UNIQUE INDEX idx_recipients_email_shared
		ON recipients (email)
		WHERE company_id IS NULL`,
	drop: `DROP INDEX IF EXISTS idx_recipients_email_shared`,
}

// recipientEmailGlobalIndexDrop removes the index that kept the email unique
// across every company. gorm named it after the column on both engines.
const recipientEmailGlobalIndexDrop = `DROP INDEX IF EXISTS idx_recipients_email`

// Migrate removes the index that kept the email unique across every company
// and adds the unique index of the recipients without a company. The rows
// were unique across every company, so they are unique within each one.
//
// It also adds an index on LOWER(email). The case insensitive lookup used by
// import and upsert (WHERE LOWER(email) = LOWER(?)) cannot use the plain email
// index because the LOWER() call wraps the column, so without this it scans the
// whole table on every recipient and a large import becomes quadratic.
// postgres gets the index of its own lookup expression instead, and the seq
// column, see ROW_ORDER_COLUMN.
func (Recipient) Migrate(db *gorm.DB) error {
	if err := db.Exec(recipientEmailGlobalIndexDrop).Error; err != nil {
		return err
	}
	if err := ensureIndex(db, recipientEmailSharedIndex); err != nil {
		return err
	}
	if IsPostgres(db) {
		if err := ensureRowOrderColumn(db, RECIPIENT_TABLE); err != nil {
			return err
		}
		return ensureIndex(db, recipientEmailLowerPostgresIndex)
	}
	return db.Exec(`CREATE INDEX IF NOT EXISTS idx_recipients_email_lower ON recipients (LOWER(email))`).Error
}
