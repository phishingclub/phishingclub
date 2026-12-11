package model

import (
	"time"

	"github.com/google/uuid"
)

// PasskeyMaxPerUser is the most passkeys one user can register
const PasskeyMaxPerUser = 20

// PasskeyMaxName is the longest passkey name
const PasskeyMaxName = 64

// Passkey is a stored WebAuthn credential of a user. Credential is the JSON
// of the credential record and is never sent to a client.
type Passkey struct {
	ID           uuid.UUID
	CreatedAt    time.Time
	UserID       uuid.UUID
	Name         string
	RPID         string
	CredentialID string
	Credential   string
	LastUsedAt   *time.Time
}

// PasskeyView is a passkey as its owner sees it
type PasskeyView struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	RPID       string     `json:"rpId"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

// View returns the passkey without the credential record
func (p *Passkey) View() PasskeyView {
	return PasskeyView{
		ID:         p.ID,
		Name:       p.Name,
		RPID:       p.RPID,
		CreatedAt:  p.CreatedAt,
		LastUsedAt: p.LastUsedAt,
	}
}

// PasskeyCeremony is what a client gets to start a passkey ceremony: the id
// of the server side state and the options for the browser
type PasskeyCeremony struct {
	Ceremony string `json:"ceremony"`
	Options  any    `json:"options"`
}
