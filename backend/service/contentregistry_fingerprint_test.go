package service

import (
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/vo"
)

// TestHashParts documents the fingerprint field separation: the parts are joined
// with a NUL so a split cannot be forged by sliding a boundary (a+b must not
// collide with ab), and the hash is deterministic across calls.
func TestHashParts(t *testing.T) {
	// deterministic and stable across calls
	if hashParts("a", "b") != hashParts("a", "b") {
		t.Fatal("hashParts is not deterministic")
	}
	if contentHash("x") != contentHash("x") {
		t.Fatal("contentHash is not deterministic")
	}
	// boundary cannot be slid: ("a","b") != ("ab") and != ("a","b","c") variants
	if hashParts("a", "b") == hashParts("ab") {
		t.Fatal("a+b collides with ab (missing separator)")
	}
	if hashParts("a", "b") == contentHash("ab") {
		t.Fatal("a+b collides with plain ab hash")
	}
	if hashParts("ab", "c") == hashParts("a", "bc") {
		t.Fatal("boundary slid between fields collides")
	}
	// an added empty trailing field is distinguishable from the field being absent
	if hashParts("a", "b") == hashParts("a", "b", "") {
		t.Fatal("trailing empty field collides with its absence")
	}
	// different content differs
	if hashParts("a", "b") == hashParts("a", "c") {
		t.Fatal("different fields hash the same")
	}
}

// TestPageFingerprintSeparation proves the entity level fingerprint keeps name
// and content on opposite sides of the NUL join, so content bleeding into the
// name (or back) is not a false match and reads as drift.
func TestPageFingerprintSeparation(t *testing.T) {
	mk := func(name, content string) *model.Page {
		p := &model.Page{}
		n, err := vo.NewString64(name)
		if err != nil {
			t.Fatalf("name %q: %v", name, err)
		}
		p.Name = nn(*n)
		c, err := vo.NewOptionalString1MB(content)
		if err != nil {
			t.Fatalf("content %q: %v", content, err)
		}
		p.Content = nn(*c)
		return p
	}
	// stable across calls
	if pageFingerprint(mk("Login", "body")) != pageFingerprint(mk("Login", "body")) {
		t.Fatal("pageFingerprint is not deterministic")
	}
	// name="a" content="b" must not collide with name="ab" content=""
	if pageFingerprint(mk("a", "b")) == pageFingerprint(mk("ab", "")) {
		t.Fatal("name/content boundary can be slid")
	}
	// a content edit alone reads as drift
	if pageFingerprint(mk("Login", "v1")) == pageFingerprint(mk("Login", "v2")) {
		t.Fatal("content edit did not change the fingerprint")
	}
	// a rename alone reads as drift
	if pageFingerprint(mk("Login", "v1")) == pageFingerprint(mk("Signin", "v1")) {
		t.Fatal("rename did not change the fingerprint")
	}
}

// TestRemoteBrowserFingerprintSkipsAllowInternal: the allowed internal
// addresses are set by the operator and no package carries them, so setting
// them must not read as an edit of the installed content.
func TestRemoteBrowserFingerprintSkipsAllowInternal(t *testing.T) {
	fp := func(cfg model.RemoteBrowserConfig) string {
		return remoteBrowserFingerprint(&model.RemoteBrowser{Config: nullable.NewNullableWithValue(cfg)})
	}
	plain := model.RemoteBrowserConfig{Mode: "local", Headless: true}
	listed := plain
	listed.AllowInternal = []string{"10.0.0.0/8"}
	if fp(plain) != fp(listed) {
		t.Fatal("the allowed internal addresses changed the fingerprint")
	}
	other := plain
	other.Proxy = "http://proxy:8080"
	if fp(plain) == fp(other) {
		t.Fatal("a changed proxy did not change the fingerprint")
	}
}
