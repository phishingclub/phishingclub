package database

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	CAMPAIGN_RECIPIENT_TABLE_NAME = "campaign_recipients"
)

// CampaigReciever is gorm data model
// this model/table is primarily used to keep track of who and when should recieve a campaign
type CampaignRecipient struct {
	ID *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`

	CreatedAt *time.Time `gorm:"not null;index;"`
	UpdatedAt *time.Time `gorm:"not null;index;"`

	Campaign   *Campaign
	CampaignID *uuid.UUID `gorm:"not null;type:uuid;uniqueIndex:idx_campaign_recipients_campaign_id_recipient_id;index:idx_campaign_recipients_campaign_template,priority:1;"`

	// CancelledAt *time.Time `gorm:"index;"`
	CancelledAt *time.Time `gorm:"index;"`

	// when it should be send
	SendAt *time.Time `gorm:"index;"`

	// when it was last attempted send
	LastAttemptAt *time.Time `gorm:"index;"`

	// when it was sent
	SentAt *time.Time `gorm:"index;"`

	// self-managed
	SelfManaged bool `gorm:"not null;default:false;"`

	// AnonymizedID is the stable pseudonym for this recipient in this campaign.
	// For an anonymous campaign it is assigned at materialization and stamped on
	// every event so events carry no identity. For a normal campaign it is
	// assigned at close by the anonymization sweep.
	AnonymizedID *uuid.UUID `gorm:"type:uuid;"`
	Recipient    *Recipient
	// A null recipientID means that the data has been anonymized
	RecipientID *uuid.UUID `gorm:"type:uuid;index;uniqueIndex:idx_campaign_recipients_campaign_id_recipient_id;"`

	// Position and Department are snapshotted from the recipient at
	// materialization so grouped statistics survive after the recipient relation
	// is severed at anonymization. Populated only for anonymous campaigns.
	Position   string `gorm:";"`
	Department string `gorm:";"`

	// CampaignTemplateID is the template this recipient was given from the
	// campaign's template pool. Null on rows created before pools existed, which
	// use campaigns.campaign_template_id instead. Indexed together with the
	// campaign, which serves per campaign reads such as filling rows that have no
	// template and checking how many templates a campaign used.
	CampaignTemplateID *uuid.UUID `gorm:"type:uuid;index:idx_campaign_recipients_campaign_template,priority:2"`

	// Language is the language this recipient is sent and shown, set when the
	// row is planned and never changed after it is sent. Null on older rows,
	// which use the template language. Not indexed, the campaign indexes cover
	// every read.
	Language *string `gorm:"type:varchar(16)"`

	// NotableEventID is the most notable event for this recipient
	NotableEvent   *Event     `gorm:"foreignKey:NotableEventID;references:ID"`
	NotableEventID *uuid.UUID `gorm:"type:uuid;index"`

	// LureCode replaces the campaign recipient UUID in a lure URL, for example
	// https://example.com/4H7K9QM2XR3T. Stored and matched byte for byte, so an
	// operator picking Special-42 gets that link verbatim.
	//
	// Releasing sets this to null rather than flagging it, which keeps a
	// reclaimed code from showing against its former owner and lets the unique
	// index below need nothing but IS NOT NULL.
	LureCode *string `gorm:"type:varchar(64)"`
	// LureCodeCustom marks a code the operator set by hand, which cannot be told
	// apart from a generated one by shape.
	LureCodeCustom bool `gorm:"not null;default:false"`

	// MessageID is the Message-ID header of the email sent to this recipient,
	// without angle brackets. A report inbox matches a reported email on it.
	MessageID *string `gorm:"type:varchar(512);index"`
}

func (CampaignRecipient) TableName() string {
	return CAMPAIGN_RECIPIENT_TABLE_NAME
}

// lureCodeIndex is the partial unique index backing lure code allocation.
var lureCodeIndex = indexDefinition{
	name: "idx_campaign_recipients_lure_code",
	create: `CREATE UNIQUE INDEX idx_campaign_recipients_lure_code
			ON campaign_recipients (lure_code)
			WHERE lure_code IS NOT NULL`,
	drop: `DROP INDEX IF EXISTS idx_campaign_recipients_lure_code`,
}

// lureCodeCustomIndex is the index answering whether a campaign carries any
// operator set code. Only rows with an operator set code enter it, rather than
// every recipient ever created. A partial index is used only where the query
// repeats the predicate, and the literal differs per engine: sqlite stores the
// boolean as an integer and has = 1, which earlier releases stored and which
// must stay so existing installs keep their index, postgres has no integer to
// boolean compare and needs = true. HasCustomLureCodesByCampaignID must write
// the literal of the engine. A bare column predicate would not match.
var lureCodeCustomIndex = indexDefinition{
	name: "idx_campaign_recipients_lure_code_custom",
	create: `CREATE INDEX idx_campaign_recipients_lure_code_custom
		ON campaign_recipients (campaign_id)
		WHERE lure_code_custom = 1`,
	createPostgres: `CREATE INDEX idx_campaign_recipients_lure_code_custom
		ON campaign_recipients (campaign_id)
		WHERE lure_code_custom = true`,
	drop: `DROP INDEX IF EXISTS idx_campaign_recipients_lure_code_custom`,
}

// unlinkedCodePostgresIndex holds the rows of a campaign that name no person
// and still carry a lure code or a message id, in id order. The last pass of
// AnonymizeRowsOfCampaign walks those rows by id, and on postgres no other
// index serves both the campaign and the id order, so every chunk would read
// the rest of the campaign again. A written row leaves the index. sqlite
// walks by rowid, which its campaign and person index holds, and has no such
// index. The query repeats the predicate.
var unlinkedCodePostgresIndex = indexDefinition{
	name: "idx_campaign_recipients_unlinked_code",
	create: `CREATE INDEX idx_campaign_recipients_unlinked_code
		ON campaign_recipients (campaign_id, id)
		WHERE recipient_id IS NULL AND (lure_code IS NOT NULL OR message_id IS NOT NULL)`,
	drop: `DROP INDEX IF EXISTS idx_campaign_recipients_unlinked_code`,
}

// Migrate creates the indexes the lure code feature reads.
//
// The unique predicate must exclude rows carrying no code, or every recipient in
// a query mode campaign enters the index under the same value and the second
// insert fails. It covers reuse too, since releasing a code nulls it and the row
// leaves the index.
//
// Raw SQL rather than gorm index tags, because the generic migrator drops the
// WHERE clause and would silently build a full unique index.
func (CampaignRecipient) Migrate(db *gorm.DB) error {
	if err := ensureIndex(db, lureCodeIndex); err != nil {
		// creation fails when two rows already hold the same code. keep the first
		// row for each and release the rest. only after a failure, because the
		// scan and grouping are too costly to pay on every startup.
		if dedupErr := db.Exec(lureCodeDedupSQL(db)).Error; dedupErr != nil {
			return dedupErr
		}
		if err := ensureIndex(db, lureCodeIndex); err != nil {
			return err
		}
	}

	if err := ensureIndex(db, lureCodeCustomIndex); err != nil {
		return err
	}

	if IsPostgres(db) {
		if err := ensureIndex(db, unlinkedCodePostgresIndex); err != nil {
			return err
		}
	}

	// a program finds the sends of a person by pseudonym when the recipient link
	// is gone. Only rows with a pseudonym enter the index, a lookup by value
	// implies the IS NOT NULL predicate so sqlite can use it.
	if err := ensureIndex(db, indexDefinition{
		name: "idx_campaign_recipients_anonymized_id",
		create: `CREATE INDEX idx_campaign_recipients_anonymized_id
		ON campaign_recipients (anonymized_id)
		WHERE anonymized_id IS NOT NULL`,
		drop: `DROP INDEX IF EXISTS idx_campaign_recipients_anonymized_id`,
	}); err != nil {
		return err
	}

	// the identity removal of anonymous programs looks for sent rows that still
	// carry both the person and the pseudonym. RemoveIdentityOfSendsBefore
	// repeats both predicates so sqlite uses this index.
	if err := ensureIndex(db, indexDefinition{
		name: "idx_campaign_recipients_identity_sent",
		create: `CREATE INDEX idx_campaign_recipients_identity_sent
		ON campaign_recipients (sent_at)
		WHERE recipient_id IS NOT NULL AND anonymized_id IS NOT NULL`,
		drop: `DROP INDEX IF EXISTS idx_campaign_recipients_identity_sent`,
	}); err != nil {
		return err
	}

	// the sender reads the rows waiting to be sent. Only those rows enter the
	// index, so the read does not walk every row sent in the past.
	// GetUnsendRecipientsForSending repeats both predicates.
	if err := ensureIndex(db, indexDefinition{
		name: "idx_campaign_recipients_unsent",
		create: `CREATE INDEX idx_campaign_recipients_unsent
		ON campaign_recipients (send_at)
		WHERE sent_at IS NULL AND cancelled_at IS NULL`,
		drop: `DROP INDEX IF EXISTS idx_campaign_recipients_unsent`,
	}); err != nil {
		return err
	}

	// a program cancels and moves the rows of its campaigns that are neither
	// sent nor cancelled, of all its people or of some. Only those rows enter
	// the index. sent_at and cancelled_at lead the key although they are always
	// null in it: a query that states both as IS NULL then matches two key
	// columns, so sqlite picks this index over the single column sent_at and
	// cancelled_at indexes, which hold every row, even without statistics. The
	// recipient follows the campaign, so the rows of some people are found
	// without reading the table.
	if err := ensureIndex(db, indexDefinition{
		name: "idx_campaign_recipients_unsent_campaign",
		create: `CREATE INDEX idx_campaign_recipients_unsent_campaign
		ON campaign_recipients (sent_at, cancelled_at, campaign_id, recipient_id)
		WHERE sent_at IS NULL AND cancelled_at IS NULL`,
		drop: `DROP INDEX IF EXISTS idx_campaign_recipients_unsent_campaign`,
	}); err != nil {
		return err
	}

	// the sent rows of a campaign that name a person, by when they were sent.
	// The facts of a program count them to find a removed send, and the
	// program timeline counts them per day within a time range of each
	// campaign. Both reads repeat the predicates, so they read this index only
	// and not the table rows. A send that names nobody is not counted by
	// either. The program code keeps a pseudonym on every send whose person
	// link it clears, so such rows come only from older data.
	if err := db.Exec(`DROP INDEX IF EXISTS idx_campaign_recipients_campaign_sent`).Error; err != nil {
		return err
	}
	if err := ensureIndex(db, indexDefinition{
		name: "idx_campaign_recipients_campaign_sent_at",
		create: `CREATE INDEX idx_campaign_recipients_campaign_sent_at
		ON campaign_recipients (campaign_id, sent_at)
		WHERE sent_at IS NOT NULL AND (recipient_id IS NOT NULL OR anonymized_id IS NOT NULL)`,
		drop: `DROP INDEX IF EXISTS idx_campaign_recipients_campaign_sent_at`,
	}); err != nil {
		return err
	}

	// the template mixing of a program counts the sends of its campaigns
	// planned in a time window. The read repeats the cancelled_at IS NULL
	// predicate, so it reads only the rows in the window of each campaign.
	return ensureIndex(db, indexDefinition{
		name: "idx_campaign_recipients_campaign_send_at",
		create: `CREATE INDEX idx_campaign_recipients_campaign_send_at
		ON campaign_recipients (campaign_id, send_at)
		WHERE cancelled_at IS NULL`,
		drop: `DROP INDEX IF EXISTS idx_campaign_recipients_campaign_send_at`,
	})
}

// indexDefinition is an index kept by ensureIndex. Every statement is one
// whole constant, no name or fragment is joined into SQL.
type indexDefinition struct {
	// name is the index name, only bound as a parameter
	name string
	// create makes the index. The ddl must omit IF NOT EXISTS, because sqlite
	// drops those words before storing the statement and the two would never
	// compare equal.
	create string
	// createPostgres replaces create on postgres when set
	createPostgres string
	// drop removes the index
	drop string
}

// validate checks that every statement names the index, so a typo in one of
// the constants fails the migration instead of dropping another index
func (idx indexDefinition) validate() error {
	names := func(stmt string, at int) bool {
		f := strings.Fields(stmt)
		return len(f) > at && f[at] == idx.name
	}
	createAt := 2
	if strings.HasPrefix(idx.create, "CREATE UNIQUE INDEX") {
		createAt = 3
	}
	if idx.name == "" || !names(idx.create, createAt) || !names(idx.drop, 4) ||
		(idx.createPostgres != "" && !names(idx.createPostgres, createAt)) {
		return errors.New("index definition statements do not name the index " + idx.name)
	}
	return nil
}

// createFor returns the create statement of the engine of db
func (idx indexDefinition) createFor(db *gorm.DB) string {
	if IsPostgres(db) && idx.createPostgres != "" {
		return idx.createPostgres
	}
	return idx.create
}

// ensureIndex creates an index, replacing whatever carries the name when its
// definition differs.
//
// The whole definition is compared, not just existence: an index left by an
// earlier release keeps working and goes unnoticed, while a predicate that no
// longer matches the query stops the planner using it at all.
func ensureIndex(db *gorm.DB, idx indexDefinition) error {
	if err := idx.validate(); err != nil {
		return err
	}
	if IsPostgres(db) {
		return ensureIndexPostgres(db, idx)
	}
	// through the underlying pool rather than gorm, whose Row returns nil when it
	// could not build the statement and would panic here during startup
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	var definition sql.NullString
	err = sqlDB.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`,
		idx.name,
	).Scan(&definition)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		// an index sqlite created for itself carries no definition and is not ours
		if !definition.Valid {
			return nil
		}
		if normalizeSQL(definition.String) == normalizeSQL(idx.create) {
			return nil
		}
		if err := db.Exec(idx.drop).Error; err != nil {
			return err
		}
	}
	return db.Exec(idx.create).Error
}

// normalizeSQL collapses whitespace so a statement read back from sqlite_master
// compares equal to the indented literal it was created from.
func normalizeSQL(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// lureCodeDedupSQL releases every lure code held by more than one row except
// on the first row holding it. sqlite keeps the lowest rowid, postgres has no
// rowid and keeps the oldest row.
func lureCodeDedupSQL(db *gorm.DB) string {
	if IsPostgres(db) {
		return `UPDATE campaign_recipients SET lure_code = NULL
			WHERE lure_code IS NOT NULL
			  AND id NOT IN (
			    SELECT DISTINCT ON (lure_code) id FROM campaign_recipients
			    WHERE lure_code IS NOT NULL
			    ORDER BY lure_code, created_at, id
			  )`
	}
	return `UPDATE campaign_recipients SET lure_code = NULL
			WHERE lure_code IS NOT NULL
			  AND rowid NOT IN (
			    SELECT MIN(rowid) FROM campaign_recipients
			    WHERE lure_code IS NOT NULL
			    GROUP BY lure_code
			  )`
}
