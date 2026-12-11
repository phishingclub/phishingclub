package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
)

// softKey is a software authenticator with one credential
type softKey struct {
	t      *testing.T
	id     []byte
	key    *ecdsa.PrivateKey
	count  uint32
	userID []byte
}

func newSoftKey(t *testing.T) *softKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	return &softKey{t: t, id: id, key: key}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (k *softKey) authData(rpID string, attested bool) []byte {
	rpHash := sha256.Sum256([]byte(rpID))
	out := append([]byte{}, rpHash[:]...)
	flags := byte(0x01 | 0x04)
	if attested {
		flags |= 0x40
	}
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, k.count)
	if !attested {
		return out
	}
	out = append(out, make([]byte, 16)...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(k.id)))
	out = append(out, k.id...)
	pub, err := cbor.Marshal(map[int]any{
		1:  2,
		3:  -7,
		-1: 1,
		-2: k.key.X.FillBytes(make([]byte, 32)),
		-3: k.key.Y.FillBytes(make([]byte, 32)),
	})
	if err != nil {
		k.t.Fatal(err)
	}
	return append(out, pub...)
}

func clientData(t *testing.T, kind string, challenge []byte, origin string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": kind, "challenge": b64(challenge), "origin": origin, "crossOrigin": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// create answers a registration ceremony as the browser on origin would
func (k *softKey) create(c *model.PasskeyCeremony, rpID string, origin string) json.RawMessage {
	k.t.Helper()
	opts := c.Options.(*protocol.CredentialCreation)
	k.userID = opts.Response.User.ID.(protocol.URLEncodedBase64)
	att, err := cbor.Marshal(map[string]any{
		"fmt": "none", "attStmt": map[string]any{}, "authData": k.authData(rpID, true),
	})
	if err != nil {
		k.t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{
		"id": b64(k.id), "rawId": b64(k.id), "type": "public-key", "clientExtensionResults": map[string]any{},
		"response": map[string]any{
			"clientDataJSON":    b64(clientData(k.t, "webauthn.create", opts.Response.Challenge, origin)),
			"attestationObject": b64(att),
		},
	})
	return b
}

// get answers a login ceremony as the browser on origin would
func (k *softKey) get(c *model.PasskeyCeremony, rpID string, origin string) json.RawMessage {
	k.t.Helper()
	opts := c.Options.(*protocol.CredentialAssertion)
	k.count++
	ad := k.authData(rpID, false)
	cd := clientData(k.t, "webauthn.get", opts.Response.Challenge, origin)
	cdHash := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), cdHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, k.key, digest[:])
	if err != nil {
		k.t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{
		"id": b64(k.id), "rawId": b64(k.id), "type": "public-key", "clientExtensionResults": map[string]any{},
		"response": map[string]any{
			"clientDataJSON":    b64(cd),
			"authenticatorData": b64(ad),
			"signature":         b64(sig),
			"userHandle":        b64(k.userID),
		},
	})
	return b
}

func newPasskeyTestService(t *testing.T) *Passkey {
	t.Helper()
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "passkey.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Passkey{}); err != nil {
		t.Fatal(err)
	}
	log := zap.NewNop().Sugar()
	return &Passkey{Common: Common{Logger: log, AuditLogger: log}, Repository: &repository.Passkey{DB: db}}
}

func mustRP(t *testing.T, host string) PasskeyRP {
	t.Helper()
	rp, err := PasskeyRPFromHost(host)
	if err != nil {
		t.Fatalf("%s: %v", host, err)
	}
	return rp
}

// registerSoftKey adds a passkey of the user on the relying party
func registerSoftKey(t *testing.T, s *Passkey, user uuid.UUID, rp PasskeyRP, bind string) *softKey {
	t.Helper()
	ctx := context.Background()
	k := newSoftKey(t)
	c, err := s.BeginRegister(ctx, user, "alice", rp, bind)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRegister(ctx, c.Ceremony, user, "alice", rp, bind, "laptop", k.create(c, rp.ID, rp.Origin)); err != nil {
		t.Fatalf("register: %v", err)
	}
	return k
}

func TestPasskeyRPFromHost(t *testing.T) {
	for host, want := range map[string]PasskeyRP{
		"Admin.Example.com":      {ID: "admin.example.com", Origin: "https://admin.example.com"},
		"admin.example.com:8002": {ID: "admin.example.com", Origin: "https://admin.example.com:8002"},
		"localhost:8003":         {ID: "localhost", Origin: "https://localhost:8003"},
	} {
		if got := mustRP(t, host); got != want {
			t.Errorf("%s: got %+v want %+v", host, got, want)
		}
	}
	for _, host := range []string{"", "10.0.0.1", "10.0.0.1:443", "[::1]:443", "a..b", "bad host", "x.test:", "ex_ample.com", "frontend:8003"} {
		if _, err := PasskeyRPFromHost(host); !errors.Is(err, ErrPasskeyHost) {
			t.Errorf("%q: want ErrPasskeyHost, got %v", host, err)
		}
	}
}

// TestPasskeyLogin checks a registered passkey signs in on its own host only,
// a ceremony is used once and is bound to its user, its binding and the
// origin, and a sign count that goes back is refused
func TestPasskeyLogin(t *testing.T) {
	ctx := context.Background()
	s := newPasskeyTestService(t)
	alice, bob := uuid.New(), uuid.New()
	rp := mustRP(t, "admin.example.com")
	other := mustRP(t, "other.example.com")
	k := registerSoftKey(t, s, alice, rp, "")

	begin := func(user uuid.UUID, on PasskeyRP, bind string) *model.PasskeyCeremony {
		t.Helper()
		c, err := s.BeginLogin(ctx, user, "alice", on, bind)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// the passkey works on its host
	c := begin(alice, rp, "")
	answer := k.get(c, rp.ID, rp.Origin)
	used, err := s.FinishLogin(ctx, c.Ceremony, alice, rp, "", answer)
	if err != nil || used.LastUsedAt == nil {
		t.Fatalf("login: %v", err)
	}
	// the same ceremony and answer again
	if _, err := s.FinishLogin(ctx, c.Ceremony, alice, rp, "", answer); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("replay: %v", err)
	}
	// no passkey is offered on another host
	if c, err := s.BeginLogin(ctx, alice, "alice", other, ""); err != nil || c != nil {
		t.Fatalf("other host: %v %v", c, err)
	}
	// an answer the browser made on another origin
	c = begin(alice, rp, "")
	if _, err := s.FinishLogin(ctx, c.Ceremony, alice, rp, "", k.get(c, rp.ID, "https://evil.example.net")); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("other origin: %v", err)
	}
	// an answer for another relying party id
	c = begin(alice, rp, "")
	if _, err := s.FinishLogin(ctx, c.Ceremony, alice, rp, "", k.get(c, "evil.example.net", rp.Origin)); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("other rp id: %v", err)
	}
	// the ceremony of alice finished as bob, with another binding or on
	// another host
	for name, finish := range map[string]func(c *model.PasskeyCeremony) error{
		"user": func(c *model.PasskeyCeremony) error {
			_, err := s.FinishLogin(ctx, c.Ceremony, bob, rp, "", k.get(c, rp.ID, rp.Origin))
			return err
		},
		"bind": func(c *model.PasskeyCeremony) error {
			_, err := s.FinishLogin(ctx, c.Ceremony, alice, rp, "session", k.get(c, rp.ID, rp.Origin))
			return err
		},
		"host": func(c *model.PasskeyCeremony) error {
			_, err := s.FinishLogin(ctx, c.Ceremony, alice, other, "", k.get(c, rp.ID, rp.Origin))
			return err
		},
	} {
		if err := finish(begin(alice, rp, "")); !errors.Is(err, ErrPasskeyInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a sign count that went back is a copied authenticator
	c = begin(alice, rp, "")
	k.count = 0
	if _, err := s.FinishLogin(ctx, c.Ceremony, alice, rp, "", k.get(c, rp.ID, rp.Origin)); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("counter: %v", err)
	}
	// a removed passkey no longer signs in
	rows, err := s.List(ctx, alice)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list: %v %d", err, len(rows))
	}
	if err := s.Remove(ctx, bob, rows[0].ID); !errors.Is(err, ErrPasskeyNotFound) {
		t.Fatalf("remove as bob: %v", err)
	}
	if err := s.Remove(ctx, alice, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if c, err := s.BeginLogin(ctx, alice, "alice", rp, ""); err != nil || c != nil {
		t.Fatalf("after remove: %v %v", c, err)
	}
}

// TestPasskeyRegister checks a registration ceremony is bound like a login
// one and one authenticator is stored once
func TestPasskeyRegister(t *testing.T) {
	ctx := context.Background()
	s := newPasskeyTestService(t)
	alice := uuid.New()
	rp := mustRP(t, "portal.example.com")
	k := newSoftKey(t)
	c, err := s.BeginRegister(ctx, alice, "alice", rp, "row")
	if err != nil {
		t.Fatal(err)
	}
	// wrong origin, then the used ceremony with a good answer
	if _, err := s.FinishRegister(ctx, c.Ceremony, alice, "alice", rp, "row", "", k.create(c, rp.ID, "https://evil.example.net")); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("other origin: %v", err)
	}
	if _, err := s.FinishRegister(ctx, c.Ceremony, alice, "alice", rp, "row", "", k.create(c, rp.ID, rp.Origin)); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("used ceremony: %v", err)
	}
	c, err = s.BeginRegister(ctx, alice, "alice", rp, "row")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.FinishRegister(ctx, c.Ceremony, alice, "alice", rp, "row", "  \x00 ", k.create(c, rp.ID, rp.Origin))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Passkey" || p.RPID != rp.ID {
		t.Fatalf("stored: %+v", p)
	}
	// the stored credential is excluded from the next registration and a
	// second store of it is refused
	c, err = s.BeginRegister(ctx, alice, "alice", rp, "row")
	if err != nil {
		t.Fatal(err)
	}
	if ex := c.Options.(*protocol.CredentialCreation).Response.CredentialExcludeList; len(ex) != 1 {
		t.Fatalf("exclude list: %d", len(ex))
	}
	if _, err := s.FinishRegister(ctx, c.Ceremony, alice, "alice", rp, "row", "", k.create(c, rp.ID, rp.Origin)); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("same credential twice: %v", err)
	}
}
