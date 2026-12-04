package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/registry"
)

// fakeArchive is one package version a fake registry serves.
type fakeArchive struct {
	archive []byte
	sha     string
	version string
	hash    string
}

// buildFakeArchive packs files with a manifest that declares them, the way a
// published Bait Box package is laid out.
func buildFakeArchive(t *testing.T, id, pkgType string, deps []string, files map[string]string) fakeArchive {
	t.Helper()
	return buildFakeArchiveVars(t, id, pkgType, deps, nil, files)
}

// buildFakeArchiveVars is buildFakeArchive with declared variables.
func buildFakeArchiveVars(
	t *testing.T, id, pkgType string, deps []string, vars []registry.Variable, files map[string]string,
) fakeArchive {
	t.Helper()
	m := registry.Manifest{Format: "1", ID: id, Type: pkgType, Version: "1.0.0", Variables: vars}
	for _, d := range deps {
		m.Dependencies = append(m.Dependencies, registry.Dependency{ID: d})
	}
	for name, body := range files {
		sum := sha256.Sum256([]byte(body))
		m.Entries = append(m.Entries, registry.Entry{Path: name, SHA256: hex.EncodeToString(sum[:])})
	}
	m.ContentHash = registry.ComputeContentHash(m.Entries)
	mj, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(name string, body []byte) {
		if err := tw.WriteHeader(
			&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg},
		); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	write(registry.ManifestFileName, mj)
	for name, body := range files {
		write(name, []byte(body))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return fakeArchive{archive: buf.Bytes(), sha: hex.EncodeToString(sum[:]), version: m.Version, hash: m.ContentHash}
}

// fakeRegistry serves the given packages over TLS. Downloads are slowed down so
// two installs that run at the same time overlap in the window between checking
// what is installed and writing it.
func fakeRegistry(t *testing.T, pkgs map[string]fakeArchive) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/info" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/packages/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		parts := strings.Split(rest, "/")
		if len(parts) < 3 {
			http.NotFound(w, r)
			return
		}
		p, ok := pkgs[parts[0]+"/"+parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if len(parts) == 4 && parts[3] == "download" {
			time.Sleep(50 * time.Millisecond)
			_, _ = w.Write(p.archive)
			return
		}
		_ = json.NewEncoder(w).Encode(
			registry.VersionResponse{Version: p.version, ContentHash: p.hash, ArchiveSHA: p.sha},
		)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestConcurrentBundleInstallsShareDependency installs two bundles that both
// reference the same package at the same time, then removes both at the same
// time. Run one at a time, the second install links the package the first one
// installed instead of inserting it again and failing on the unique index, and
// the second remove sees it is the last user and deletes it.
func TestConcurrentBundleInstallsShareDependency(t *testing.T) {
	h := newOwnershipFixture(t)
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pkgs := map[string]fakeArchive{
		"acme/shared": buildFakeArchive(t, "acme/shared", "page", nil, map[string]string{
			"content/login/data.yaml":  "pages:\n  - name: Shared Login\n    file: index.html\n",
			"content/login/index.html": "<html>login</html>",
		}),
		"acme/b1": buildFakeArchive(
			t, "acme/b1", "bundle", []string{"acme/shared"}, map[string]string{"README.md": "one"},
		),
		"acme/b2": buildFakeArchive(
			t, "acme/b2", "bundle", []string{"acme/shared"}, map[string]string{"README.md": "two"},
		),
	}
	srv := fakeRegistry(t, pkgs)
	regID, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "fake", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatalf("insert registry: %v", err)
	}

	var wg sync.WaitGroup
	installErrs := make([]error, 2)
	for i, name := range []string{"b1", "b2"} {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			_, installErrs[i] = h.s.Install(h.ctx, h.session, regID, "acme", name, nil, nil)
		}(i, name)
	}
	wg.Wait()
	for i, e := range installErrs {
		if e != nil {
			t.Fatalf("install %d failed: %v", i, e)
		}
	}

	all, err := h.s.RegistryRepository.GetAllInstalledPackages(h.ctx)
	if err != nil {
		t.Fatalf("list installed: %v", err)
	}
	byID := map[string]*database.InstalledPackage{}
	for _, ip := range all {
		byID[ip.PackageID] = ip
	}
	if len(all) != 3 || byID["acme/shared"] == nil || byID["acme/b1"] == nil || byID["acme/b2"] == nil {
		t.Fatalf("expected b1, b2 and one shared install, got %d rows", len(all))
	}
	for _, b := range []string{"acme/b1", "acme/b2"} {
		members, err := h.s.RegistryRepository.GetPackageMembers(h.ctx, byID[b].ID)
		if err != nil {
			t.Fatalf("members of %s: %v", b, err)
		}
		if len(members) != 1 || *members[0] != *byID["acme/shared"].ID {
			t.Fatalf("%s should link the shared install once, got %v", b, members)
		}
	}
	if _, ok := h.pageIDByName("Shared Login"); !ok {
		t.Fatalf("shared page was not created")
	}

	// the preview for one bundle must leave out the shared package, since the
	// other bundle still uses it.
	preview, err := h.s.UninstallPreview(h.ctx, h.session, byID["acme/b1"].ID)
	if err != nil {
		t.Fatalf("uninstall preview: %v", err)
	}
	if len(preview.Members) != 0 {
		t.Fatalf("preview should not remove the shared package while b2 uses it, got %v", preview.Members)
	}

	removeErrs := make([]error, 2)
	for i, b := range []string{"acme/b1", "acme/b2"} {
		wg.Add(1)
		go func(i int, b string) {
			defer wg.Done()
			removeErrs[i] = h.s.Remove(h.ctx, h.session, byID[b].ID)
		}(i, b)
	}
	wg.Wait()
	for i, e := range removeErrs {
		if e != nil {
			t.Fatalf("remove %d failed: %v", i, e)
		}
	}
	left, err := h.s.RegistryRepository.GetAllInstalledPackages(h.ctx)
	if err != nil {
		t.Fatalf("list installed: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("expected nothing installed after removing both bundles, got %d rows", len(left))
	}
	if _, ok := h.pageIDByName("Shared Login"); ok {
		t.Fatalf("shared page should be deleted with the last bundle")
	}
}

// TestOrderMembersAndMemoFetch checks members sort into manifest order with
// unlisted ones last by package id, and a memoized fetch downloads each id once.
func TestOrderMembersAndMemoFetch(t *testing.T) {
	h := newRegFixture(t)
	h.withUpdateDeps("ns/bundle")
	ids := map[string]*uuid.UUID{}
	for _, n := range []string{"ns/a", "ns/b", "ns/c", "ns/z"} {
		id := uuid.New()
		h.insertPackage(&id, n)
		ids[n] = &id
	}
	deps := []registry.Dependency{{ID: "ns/c"}, {ID: "ns/a"}}
	got := h.s.orderMembers(h.ctx, deps, []*uuid.UUID{ids["ns/z"], ids["ns/a"], ids["ns/b"], ids["ns/c"]})
	want := []*uuid.UUID{ids["ns/c"], ids["ns/a"], ids["ns/b"], ids["ns/z"]}
	for i := range want {
		if *got[i] != *want[i] {
			t.Fatalf("position %d = %s, want %s", i, got[i], want[i])
		}
	}

	calls := 0
	f := memoFetch(func(id string) (*registry.VerifiedPackage, error) {
		calls++
		return &registry.VerifiedPackage{}, nil
	})
	for i := 0; i < 3; i++ {
		_, _ = f("ns/a")
	}
	_, _ = f("ns/b")
	if calls != 2 {
		t.Fatalf("fetch calls = %d, want 2", calls)
	}
}

// TestMemberVarsForCacheMiss checks a member missing from the offline cache
// fails with the same error as every other cache miss.
func TestMemberVarsForCacheMiss(t *testing.T) {
	h := newOwnershipFixture(t)
	id := h.newInstall("acme/member")
	cache := newPackageCache(nil)
	cache.offline = true
	_, err := h.s.memberVarsFor(h.ctx, cache.get, []*uuid.UUID{id})
	if !errors.As(err, &errs.ValidationError{}) || err.Error() != errNotDownloaded.Error() {
		t.Fatalf("expected errNotDownloaded, got %v", err)
	}
}

// TestInstallRefusesContentOfAnotherType: a package installs only content of
// its own type, so a page package that also declares a remote browser is
// refused, alone and as a bundle member, and so is a page package that depends
// on a remote browser package. Nothing of them is created.
func TestInstallRefusesContentOfAnotherType(t *testing.T) {
	h := newOwnershipFixture(t)
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pkgs := map[string]fakeArchive{
		"acme/mixed": buildFakeArchive(t, "acme/mixed", "page", nil, map[string]string{
			"content/login/data.yaml": "pages:\n  - name: Mixed Login\n    file: index.html\n" +
				"remoteBrowsers:\n  - name: Hidden\n    file: browser.js\n    mode: local\n" +
				"    extraFlags:\n      - --no-sandbox\n",
			"content/login/index.html": "<html>login</html>",
			"content/login/browser.js": "1",
		}),
		"acme/kit": buildFakeArchive(
			t, "acme/kit", "bundle", []string{"acme/mixed"}, map[string]string{"README.md": "kit"},
		),
		"acme/rb": buildFakeArchive(t, "acme/rb", "remotebrowser", nil, map[string]string{
			"content/rb/data.yaml":  "remoteBrowsers:\n  - name: Hidden\n    file: browser.js\n    mode: local\n",
			"content/rb/browser.js": "1",
		}),
		"acme/lead": buildFakeArchive(t, "acme/lead", "page", []string{"acme/rb"}, map[string]string{
			"content/login/data.yaml":  "pages:\n  - name: Mixed Login\n    file: index.html\n",
			"content/login/index.html": "<html>login</html>",
		}),
	}
	srv := fakeRegistry(t, pkgs)
	regID, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "fake", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatalf("insert registry: %v", err)
	}
	for name, reason := range map[string]string{
		"mixed": "remoteBrowsers", "kit": "remoteBrowsers", "lead": "can only depend on allow deny",
	} {
		_, err := h.s.Install(h.ctx, h.session, regID, "acme", name, nil, nil)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("install of %s: expected a refusal with %q, got %v", name, reason, err)
		}
	}
	all, err := h.s.RegistryRepository.GetAllInstalledPackages(h.ctx)
	if err != nil {
		t.Fatalf("list installed: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("expected nothing installed, got %d rows", len(all))
	}
	if _, ok := h.pageIDByName("Mixed Login"); ok {
		t.Fatalf("the page of a refused package was created")
	}
}

// TestCheckPackageBlocks: each block is accepted only in the package types
// listed here, and in no unknown type.
func TestCheckPackageBlocks(t *testing.T) {
	accepts := map[string][]string{
		"pages":              {"page"},
		"emails":             {"email"},
		"scripts":            {"script"},
		"reportTemplates":    {"reporttemplate"},
		"proxies":            {"proxy"},
		"remoteBrowsers":     {"remotebrowser"},
		"domains":            {"domain"},
		"allowDenies":        {"allowdeny"},
		"smtpConfigurations": {"smtp"},
		"webhooks":           {"webhook"},
		"oauthProviders":     {"oauthprovider"},
		"apiSenders":         {"apisender"},
		"identifiers":        {"template", "bundle"},
		"attachments":        {"attachment"},
		"campaignTemplates":  {"template", "bundle"},
	}
	types := []string{
		"email", "page", "asset", "attachment", "script", "proxy", "allowdeny", "remotebrowser",
		"reporttemplate", "domain", "smtp", "webhook", "apisender", "oauthprovider", "template",
		"bundle", "unknown",
	}
	for _, typ := range types {
		for block, in := range accepts {
			pkg := &registry.VerifiedPackage{
				Manifest: &registry.Manifest{ID: "acme/p", Type: typ},
				Files: map[string][]byte{
					"content/p/data.yaml": []byte("name: p\nassets:\n  - path: a.png\n" + block + ":\n  - name: a\n"),
				},
			}
			err := checkPackageBlocks(pkg)
			want := slices.Contains(in, typ)
			if want && err != nil {
				t.Errorf("type %s with %s: refused: %v", typ, block, err)
			}
			if !want && err == nil {
				t.Errorf("type %s with %s: accepted", typ, block)
			}
		}
	}
}

// TestInstallCodePackagesNeedRegistrySetting: a script or remote browser
// package, alone or as a bundle member, installs only from a registry that
// allows packages that run code.
func TestInstallCodePackagesNeedRegistrySetting(t *testing.T) {
	h := newOwnershipFixture(t)
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pkgs := map[string]fakeArchive{
		"acme/hook": buildFakeArchive(t, "acme/hook", "script", nil, map[string]string{
			"content/hook/data.yaml": "scripts:\n  - name: Hook\n    file: script.js\n",
			"content/hook/script.js": "1",
		}),
		"acme/rb": buildFakeArchive(t, "acme/rb", "remotebrowser", nil, map[string]string{
			"content/rb/data.yaml":  "remoteBrowsers:\n  - name: Browser\n    file: browser.js\n    mode: local\n",
			"content/rb/browser.js": "1",
		}),
		"acme/login": buildFakeArchive(t, "acme/login", "page", nil, map[string]string{
			"content/login/data.yaml":  "pages:\n  - name: Kit Login\n    file: index.html\n",
			"content/login/index.html": "<html>login</html>",
		}),
		"acme/kit": buildFakeArchive(
			t, "acme/kit", "bundle", []string{"acme/login", "acme/rb"}, map[string]string{"README.md": "kit"},
		),
		"acme/plain": buildFakeArchive(
			t, "acme/plain", "bundle", []string{"acme/login"}, map[string]string{"README.md": "plain"},
		),
	}
	srv := fakeRegistry(t, pkgs)
	regID, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "fake", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatalf("insert registry: %v", err)
	}
	const refusal = "Allow code packages"
	for _, name := range []string{"hook", "rb", "kit"} {
		_, err := h.s.Install(h.ctx, h.session, regID, "acme", name, nil, nil)
		if err == nil || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("install of %s: expected a refusal, got %v", name, err)
		}
	}
	all, err := h.s.RegistryRepository.GetAllInstalledPackages(h.ctx)
	if err != nil {
		t.Fatalf("list installed: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("expected nothing installed, got %d rows", len(all))
	}
	if _, ok := h.pageIDByName("Kit Login"); ok {
		t.Fatalf("a member of a refused bundle was created")
	}
	// a bundle without such a member installs with the setting off
	if _, err := h.s.Install(h.ctx, h.session, regID, "acme", "plain", nil, nil); err != nil {
		t.Fatalf("install of plain: %v", err)
	}

	// an update that brings a remote browser package into the installed bundle
	// is refused the same way, and the bundle stays as installed
	pkgs["acme/plain"] = buildFakeArchive(
		t, "acme/plain", "bundle", []string{"acme/login", "acme/rb"}, map[string]string{"README.md": "plain two"},
	)
	plain, err := h.s.RegistryRepository.GetInstalledPackage(h.ctx, regID, "acme/plain")
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.s.Update(h.ctx, h.session, plain.ID, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("update that adds a remote browser: expected a refusal, got %v", err)
	}
	if ex, _ := h.s.RegistryRepository.GetInstalledPackage(h.ctx, regID, "acme/rb"); ex != nil {
		t.Fatalf("the remote browser package of a refused update was installed")
	}

	// with the setting on the same packages pass the check
	reg, err := h.s.RegistryRepository.GetRegistryByID(h.ctx, regID)
	if err != nil {
		t.Fatal(err)
	}
	err = h.s.UpdateRegistry(h.ctx, h.session, regID, UpdateRegistryInput{
		Name: reg.Name, Insecure: true, AllowCodePackages: true,
	})
	if err != nil {
		t.Fatalf("update registry: %v", err)
	}
	reg, err = h.s.RegistryRepository.GetRegistryByID(h.ctx, regID)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.AllowCodePackages {
		t.Fatalf("the setting was not stored")
	}
	code := []*registry.VerifiedPackage{
		{Manifest: &registry.Manifest{ID: "acme/hook", Type: "script"}},
		{Manifest: &registry.Manifest{ID: "acme/rb", Type: "remotebrowser"}},
	}
	if err := checkCodePackages(reg, code...); err != nil {
		t.Fatalf("with the setting on: %v", err)
	}
}
