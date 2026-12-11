package database

import (
	"time"

	"github.com/google/uuid"
)

const (
	PASSKEY_TABLE = "passkeys"
)

// Passkey is a WebAuthn credential of a user, used as a second factor on the
// admin server or the company portal. A credential works only on the host it
// was registered on, the relying party id.
type Passkey struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null;index"`
	UpdatedAt *time.Time `gorm:"not null"`
	UserID    *uuid.UUID `gorm:"not null;type:uuid;index"`
	// name the user gave it
	Name string `gorm:"not null;type:varchar(64)"`
	// lowercase host name the credential is bound to
	RPID string `gorm:"column:rp_id;not null;type:varchar(253);index"`
	// base64url of the credential id
	CredentialID string `gorm:"not null;uniqueIndex;type:varchar(1400)"`
	// JSON of the webauthn credential record: public key, sign count, flags
	Credential string `gorm:"not null;type:text"`
	LastUsedAt *time.Time
}

func (Passkey) TableName() string {
	return PASSKEY_TABLE
}
