package service

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-errors/errors"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/random"
	"github.com/phishingclub/phishingclub/repository"
)

var (
	// ErrPasskeyInvalid is a passkey answer that failed a check, or a
	// ceremony that is unknown, used or expired
	ErrPasskeyInvalid = errors.New("Invalid passkey")
	// ErrPasskeyHost is a request on an address that can not hold passkeys
	ErrPasskeyHost = errors.New("Passkeys need the address to be a domain name with a dot")
	// ErrPasskeyLimit is a user who has the most passkeys already
	ErrPasskeyLimit = errors.New("The most passkeys a user can have is reached")
	// ErrPasskeyNotFound is a passkey the user does not have
	ErrPasskeyNotFound = errors.New("Passkey not found")
)

const (
	// passkeyCeremonyLife is how long a started ceremony can be finished
	passkeyCeremonyLife = 5 * time.Minute
	// passkeyMaxCeremonies is the most started ceremonies kept at once
	passkeyMaxCeremonies = 10000
	// passkeyMaxResponse is the largest browser answer that is parsed
	passkeyMaxResponse = 32 << 10
)

const (
	passkeyRegister = "register"
	passkeyLogin    = "login"
)

// PasskeyRP is the relying party of a request: the host name passkeys are
// bound to and the origin the browser must report
type PasskeyRP struct {
	ID     string
	Origin string
}

// PasskeyRPFromHost returns the relying party of a request host, which may
// carry a port. An IP address, a name without a dot other than localhost or
// a malformed host gets ErrPasskeyHost, as a passkey can not be bound to it.
func PasskeyRPFromHost(host string) (PasskeyRP, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	name := host
	if h, port, err := net.SplitHostPort(host); err == nil {
		if port == "" {
			return PasskeyRP{}, ErrPasskeyHost
		}
		name = h
	}
	if name == "" || len(name) > 253 || net.ParseIP(strings.Trim(name, "[]")) != nil {
		return PasskeyRP{}, ErrPasskeyHost
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' && r != '.' {
			return PasskeyRP{}, ErrPasskeyHost
		}
	}
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
		return PasskeyRP{}, ErrPasskeyHost
	}
	if err := protocol.ValidateRPID(name); err != nil {
		return PasskeyRP{}, ErrPasskeyHost
	}
	return PasskeyRP{ID: name, Origin: "https://" + host}, nil
}

// webauthnFor returns a relying party config for one request
func webauthnFor(rp PasskeyRP) (*webauthn.WebAuthn, error) {
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          rp.ID,
		RPDisplayName: rp.ID,
		RPOrigins:     []string{rp.Origin},
	})
	if err != nil {
		return nil, ErrPasskeyHost
	}
	return wa, nil
}

// passkeyUser is a user as the webauthn library sees it. The user handle is
// the user id.
type passkeyUser struct {
	id          uuid.UUID
	name        string
	credentials []webauthn.Credential
}

func (u *passkeyUser) WebAuthnID() []byte {
	b := u.id
	return b[:]
}
func (u *passkeyUser) WebAuthnName() string                       { return u.name }
func (u *passkeyUser) WebAuthnDisplayName() string                { return u.name }
func (u *passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

// passkeyCeremony is the server side state of a started ceremony. Bind ties
// it to a portal login step or session, empty on the admin server.
type passkeyCeremony struct {
	kind    string
	userID  uuid.UUID
	bind    string
	rp      PasskeyRP
	session webauthn.SessionData
	expires time.Time
}

// passkeyCeremonies keeps started ceremonies in memory. A ceremony is taken
// once: a second finish with the same id fails.
type passkeyCeremonies struct {
	mu      sync.Mutex
	entries map[string]*passkeyCeremony
}

func newPasskeyCeremonies() *passkeyCeremonies {
	return &passkeyCeremonies{entries: map[string]*passkeyCeremony{}}
}

// put stores a ceremony and returns its id. When the store is full the
// expired ones are removed first; if it is still full the oldest goes.
func (c *passkeyCeremonies) put(pc *passkeyCeremony) (string, error) {
	b, err := random.GenerateRandomBytes(32)
	if err != nil {
		return "", errs.Wrap(err)
	}
	id := base64.RawURLEncoding.EncodeToString(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= passkeyMaxCeremonies {
		now := time.Now()
		var oldestID string
		var oldest time.Time
		for k, v := range c.entries {
			if now.After(v.expires) {
				delete(c.entries, k)
				continue
			}
			if oldestID == "" || v.expires.Before(oldest) {
				oldestID, oldest = k, v.expires
			}
		}
		if len(c.entries) >= passkeyMaxCeremonies && oldestID != "" {
			delete(c.entries, oldestID)
		}
	}
	c.entries[id] = pc
	return id, nil
}

// take removes the ceremony of the id and returns it when it is live and
// was started for the same kind, user, binding and relying party
func (c *passkeyCeremonies) take(id string, kind string, userID uuid.UUID, bind string, rp PasskeyRP) (*passkeyCeremony, bool) {
	if id == "" {
		return nil, false
	}
	c.mu.Lock()
	pc, ok := c.entries[id]
	if ok {
		delete(c.entries, id)
	}
	c.mu.Unlock()
	if !ok || time.Now().After(pc.expires) {
		return nil, false
	}
	if pc.kind != kind || pc.userID != userID || pc.rp != rp ||
		subtle.ConstantTimeCompare([]byte(pc.bind), []byte(bind)) != 1 {
		return nil, false
	}
	return pc, true
}

// Passkey registers and checks the WebAuthn credentials of users. It holds
// no access checks: the admin and portal services that call it do.
type Passkey struct {
	Common
	Repository *repository.Passkey
	ceremonies *passkeyCeremonies
	once       sync.Once
}

func (s *Passkey) store() *passkeyCeremonies {
	s.once.Do(func() {
		if s.ceremonies == nil {
			s.ceremonies = newPasskeyCeremonies()
		}
	})
	return s.ceremonies
}

// credentialsOf decodes the stored credential records
func credentialsOf(rows []*model.Passkey) ([]webauthn.Credential, error) {
	out := make([]webauthn.Credential, 0, len(rows))
	for _, row := range rows {
		var c webauthn.Credential
		if err := json.Unmarshal([]byte(row.Credential), &c); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, c)
	}
	return out, nil
}

// onRP keeps the passkeys bound to the relying party
func onRP(rows []*model.Passkey, rp PasskeyRP) []*model.Passkey {
	out := []*model.Passkey{}
	for _, row := range rows {
		if row.RPID == rp.ID {
			out = append(out, row)
		}
	}
	return out
}

// List returns the passkeys of a user
func (s *Passkey) List(ctx context.Context, userID uuid.UUID) ([]*model.Passkey, error) {
	return s.Repository.ListByUserID(ctx, userID)
}

// Count returns how many passkeys a user has, on any host
func (s *Passkey) Count(ctx context.Context, userID uuid.UUID) (int64, error) {
	return s.Repository.CountByUserID(ctx, userID)
}

// Hosts returns the hosts the passkeys of a user are bound to
func (s *Passkey) Hosts(ctx context.Context, userID uuid.UUID) ([]string, error) {
	rows, err := s.Repository.ListByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := []string{}
	seen := map[string]bool{}
	for _, row := range rows {
		if !seen[row.RPID] {
			seen[row.RPID] = true
			out = append(out, row.RPID)
		}
	}
	return out, nil
}

// HasOnRP reports whether the user has a passkey bound to the relying party
func (s *Passkey) HasOnRP(ctx context.Context, userID uuid.UUID, rp PasskeyRP) (bool, error) {
	rows, err := s.Repository.ListByUserID(ctx, userID)
	if err != nil {
		return false, err
	}
	return len(onRP(rows, rp)) > 0, nil
}

// BeginRegister starts adding a passkey for the user on the relying party.
// The credentials the user has there already are excluded, so one
// authenticator is registered once.
func (s *Passkey) BeginRegister(ctx context.Context, userID uuid.UUID, userName string, rp PasskeyRP, bind string) (*model.PasskeyCeremony, error) {
	wa, err := webauthnFor(rp)
	if err != nil {
		return nil, err
	}
	rows, err := s.Repository.ListByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(rows) >= model.PasskeyMaxPerUser {
		return nil, ErrPasskeyLimit
	}
	creds, err := credentialsOf(onRP(rows, rp))
	if err != nil {
		return nil, err
	}
	user := &passkeyUser{id: userID, name: userName, credentials: creds}
	exclude := webauthn.Credentials(creds).CredentialDescriptors()
	creation, session, err := wa.BeginRegistration(user,
		webauthn.WithExclusions(exclude),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationPreferred,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
	)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	id, err := s.store().put(&passkeyCeremony{
		kind:    passkeyRegister,
		userID:  userID,
		bind:    bind,
		rp:      rp,
		session: *session,
		expires: time.Now().Add(passkeyCeremonyLife),
	})
	if err != nil {
		return nil, err
	}
	return &model.PasskeyCeremony{Ceremony: id, Options: creation}, nil
}

// passkeyName cleans the name a user gave: control characters removed,
// trimmed, at most model.PasskeyMaxName characters, "Passkey" when empty
func passkeyName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > model.PasskeyMaxName {
		name = strings.TrimSpace(string(r[:model.PasskeyMaxName]))
	}
	if name == "" {
		name = "Passkey"
	}
	return name
}

// FinishRegister checks the browser answer of a registration ceremony and
// stores the new passkey
func (s *Passkey) FinishRegister(ctx context.Context, ceremony string, userID uuid.UUID, userName string, rp PasskeyRP, bind string, name string, response json.RawMessage) (*model.Passkey, error) {
	pc, ok := s.store().take(ceremony, passkeyRegister, userID, bind, rp)
	if !ok {
		return nil, ErrPasskeyInvalid
	}
	if len(response) == 0 || len(response) > passkeyMaxResponse {
		return nil, ErrPasskeyInvalid
	}
	wa, err := webauthnFor(rp)
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		s.Logger.Debugw("passkey registration answer refused", "error", err)
		return nil, ErrPasskeyInvalid
	}
	user := &passkeyUser{id: userID, name: userName}
	cred, err := wa.CreateCredential(user, pc.session, parsed)
	if err != nil {
		s.Logger.Debugw("passkey registration refused", "error", err)
		return nil, ErrPasskeyInvalid
	}
	count, err := s.Repository.CountByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if count >= model.PasskeyMaxPerUser {
		return nil, ErrPasskeyLimit
	}
	record, err := json.Marshal(cred)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	p := &model.Passkey{
		ID:           uuid.New(),
		UserID:       userID,
		Name:         passkeyName(name),
		RPID:         rp.ID,
		CredentialID: base64.RawURLEncoding.EncodeToString(cred.ID),
		Credential:   string(record),
	}
	if err := s.Repository.Insert(ctx, p); err != nil {
		// a credential id is stored once, also across users
		s.Logger.Debugw("failed to store a passkey", "error", err)
		return nil, ErrPasskeyInvalid
	}
	return p, nil
}

// BeginLogin starts a login with the passkeys of the user on the relying
// party. It returns nil when the user has none there.
func (s *Passkey) BeginLogin(ctx context.Context, userID uuid.UUID, userName string, rp PasskeyRP, bind string) (*model.PasskeyCeremony, error) {
	wa, err := webauthnFor(rp)
	if err != nil {
		return nil, err
	}
	rows, err := s.Repository.ListByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows = onRP(rows, rp)
	if len(rows) == 0 {
		return nil, nil
	}
	creds, err := credentialsOf(rows)
	if err != nil {
		return nil, err
	}
	user := &passkeyUser{id: userID, name: userName, credentials: creds}
	assertion, session, err := wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationPreferred))
	if err != nil {
		return nil, errs.Wrap(err)
	}
	id, err := s.store().put(&passkeyCeremony{
		kind:    passkeyLogin,
		userID:  userID,
		bind:    bind,
		rp:      rp,
		session: *session,
		expires: time.Now().Add(passkeyCeremonyLife),
	})
	if err != nil {
		return nil, err
	}
	return &model.PasskeyCeremony{Ceremony: id, Options: assertion}, nil
}

// FinishLogin checks the browser answer of a login ceremony against the
// passkeys of the user on the relying party and stores the new sign count.
// A sign count that went back, a sign of a copied authenticator, is refused.
// It returns the passkey that was used.
func (s *Passkey) FinishLogin(ctx context.Context, ceremony string, userID uuid.UUID, rp PasskeyRP, bind string, response json.RawMessage) (*model.Passkey, error) {
	pc, ok := s.store().take(ceremony, passkeyLogin, userID, bind, rp)
	if !ok {
		return nil, ErrPasskeyInvalid
	}
	if len(response) == 0 || len(response) > passkeyMaxResponse {
		return nil, ErrPasskeyInvalid
	}
	wa, err := webauthnFor(rp)
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		s.Logger.Debugw("passkey login answer refused", "error", err)
		return nil, ErrPasskeyInvalid
	}
	rows, err := s.Repository.ListByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows = onRP(rows, rp)
	creds, err := credentialsOf(rows)
	if err != nil {
		return nil, err
	}
	user := &passkeyUser{id: userID, credentials: creds}
	cred, err := wa.ValidateLogin(user, pc.session, parsed)
	if err != nil {
		s.Logger.Debugw("passkey login refused", "error", err)
		return nil, ErrPasskeyInvalid
	}
	if cred.Authenticator.CloneWarning {
		return nil, ErrPasskeyInvalid
	}
	credID := base64.RawURLEncoding.EncodeToString(cred.ID)
	var used *model.Passkey
	for _, row := range rows {
		if row.CredentialID == credID {
			used = row
			break
		}
	}
	if used == nil {
		return nil, ErrPasskeyInvalid
	}
	record, err := json.Marshal(cred)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	now := time.Now().UTC()
	updated, err := s.Repository.UpdateAfterLogin(ctx, used.ID, userID, string(record), now)
	if err != nil {
		return nil, err
	}
	// a passkey removed while the login ran is refused
	if !updated {
		return nil, ErrPasskeyInvalid
	}
	used.LastUsedAt = &now
	return used, nil
}

// Remove removes one passkey of the user
func (s *Passkey) Remove(ctx context.Context, userID uuid.UUID, id uuid.UUID) error {
	removed, err := s.Repository.DeleteByID(ctx, userID, id)
	if err != nil {
		return err
	}
	if !removed {
		return ErrPasskeyNotFound
	}
	return nil
}

// RemoveAll removes every passkey of the user
func (s *Passkey) RemoveAll(ctx context.Context, userID uuid.UUID) (int64, error) {
	return s.Repository.DeleteByUserID(ctx, userID)
}
