package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/registry"
)

// planManifest is a manifest as the Bait Box version lookup serves it.
func planManifest(id, pkgType string, deps []string, vars ...registry.Variable) registry.Manifest {
	m := registry.Manifest{
		Format: "1", ID: id, Type: pkgType, Version: "1.0.0", Variables: vars,
		Entries: []registry.Entry{{Path: "README.md", SHA256: strings.Repeat("a", 64)}},
	}
	for _, d := range deps {
		m.Dependencies = append(m.Dependencies, registry.Dependency{ID: d})
	}
	m.ContentHash = registry.ComputeContentHash(m.Entries)
	return m
}

// fakePlanRegistry serves the index and the version lookups of manifests. Only
// the ids in listed are in the index. A lookup of acme/locked is refused.
func fakePlanRegistry(t *testing.T, listed []string, manifests []registry.Manifest) *httptest.Server {
	t.Helper()
	byID := map[string]registry.Manifest{}
	for _, m := range manifests {
		byID[m.ID] = m
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/info":
			_, _ = w.Write([]byte(`{}`))
			return
		case "/api/v1/index":
			var pkgs []registry.PackageSummary
			for _, id := range listed {
				ns, nm := splitPackageID(id)
				pkgs = append(pkgs, registry.PackageSummary{
					Namespace: ns, Name: nm, Type: byID[id].Type, Version: "1.0.0",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"packages": pkgs})
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/packages/")
		parts := strings.Split(rest, "/")
		if !ok || len(parts) != 3 {
			http.NotFound(w, r)
			return
		}
		id := parts[0] + "/" + parts[1]
		if id == "acme/locked" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		m, ok := byID[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"version": m.Version, "manifest": m})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestPlanInstallAll: the plan lists what is not installed, bundles first, with
// what each install brings along and reads, and marks what bulk install skips.
func TestPlanInstallAll(t *testing.T) {
	h := newRegFixture(t)
	def := "Acme"
	no := false
	scoped := planManifest("acme/kit-scoped", "bundle", []string{"acme/mail"})
	scoped.ShareVariables = &no
	manifests := []registry.Manifest{
		planManifest("acme/kit", "bundle", []string{"acme/login", "acme/have", "other/shared"},
			registry.Variable{Name: "OWN_SMTP", Required: true, Pick: "smtpConfiguration"}),
		scoped,
		planManifest("acme/kit-broken", "bundle", []string{"acme/gone", "acme/locked"}),
		planManifest("acme/login", "page", []string{"acme/list"},
			registry.Variable{Name: "DOMAIN", Required: true},
			registry.Variable{Name: "COMPANY", Default: &def}),
		planManifest("acme/list", "allowdeny", nil),
		planManifest("acme/mail", "email", nil, registry.Variable{Name: "DOMAIN", Required: true}),
		planManifest("acme/report", "reporttemplate", nil),
		planManifest("acme/have", "page", nil),
		planManifest("other/shared", "page", nil, registry.Variable{Name: "DOMAIN", Required: true}),
		planManifest("other/page", "page", nil),
	}
	listed := []string{
		"acme/mail", "acme/login", "acme/list", "acme/report", "acme/have",
		"acme/kit-broken", "acme/kit-scoped", "acme/kit", "other/page",
	}
	srv := fakePlanRegistry(t, listed, manifests)
	id, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "Box", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.RegistryRepository.InsertInstalledPackage(h.ctx, &database.InstalledPackage{
		RegistryID: id, PackageID: "acme/have", PackageType: "page", Version: "1.0.0",
	}); err != nil {
		t.Fatal(err)
	}

	plan, err := h.s.PlanInstallAll(h.ctx, h.session, id, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Installed != 1 {
		t.Fatalf("installed: %d", plan.Installed)
	}
	var order []string
	byID := map[string]InstallAllPackage{}
	for _, p := range plan.Packages {
		order = append(order, p.ID)
		byID[p.ID] = p
	}
	// bundles first, then the list package, then the rest. other/page is out of
	// the namespace and acme/have is installed.
	want := "acme/kit acme/kit-broken acme/kit-scoped acme/list acme/login acme/mail acme/report"
	if got := strings.Join(order, " "); got != want {
		t.Fatalf("order:\n got %s\nwant %s", got, want)
	}

	// the kit brings its members that are not installed, the list its page uses
	// and the member from another namespace, and reads all of their variables
	// under the shared names.
	kit := byID["acme/kit"]
	if got := strings.Join(kit.Installs, " "); got != "acme/login other/shared acme/list" {
		t.Fatalf("kit installs: %s", got)
	}
	var keys []string
	for _, v := range kit.Variables {
		keys = append(keys, v.PackageID+":"+v.Key)
		if v.Scope != "" {
			t.Fatalf("shared variable has a scope: %+v", v)
		}
	}
	wantKeys := "acme/kit:OWN_SMTP acme/login:DOMAIN acme/login:COMPANY other/shared:DOMAIN"
	if got := strings.Join(keys, " "); got != wantKeys {
		t.Fatalf("kit variables:\n got %s\nwant %s", got, wantKeys)
	}
	if kit.Blocked != "" {
		t.Fatalf("kit blocked: %s", kit.Blocked)
	}

	// a bundle that keeps a value per package gives the scoped key.
	sv := byID["acme/kit-scoped"].Variables
	if len(sv) != 1 || sv[0].Scope != "acme/mail" || sv[0].Key != varKey("acme/mail", "DOMAIN", false) {
		t.Fatalf("scoped variables: %+v", sv)
	}

	// a refused reference is reported before a missing one is, each on its own.
	broken := byID["acme/kit-broken"]
	if broken.Blocked != installAllBroken || strings.Join(broken.BlockedBy, " ") != "acme/gone" {
		t.Fatalf("broken kit: %s %v", broken.Blocked, broken.BlockedBy)
	}
	if rt := byID["acme/report"]; rt.Blocked != installAllReportTemplate {
		t.Fatalf("report template: %q", rt.Blocked)
	}
	// on its own the page brings its list.
	if got := strings.Join(byID["acme/login"].Installs, " "); got != "acme/list" {
		t.Fatalf("login installs: %s", got)
	}

	// without a namespace every listed package is in the plan.
	all, err := h.s.PlanInstallAll(h.ctx, h.session, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Packages) != len(listed)-1 {
		t.Fatalf("all packages: %d", len(all.Packages))
	}
}

// TestPlanInstallAllCodePackages: a package that runs code, and a bundle that
// brings one, is left out of the bulk install unless the registry allows
// packages that run code.
func TestPlanInstallAllCodePackages(t *testing.T) {
	h := newRegFixture(t)
	manifests := []registry.Manifest{
		planManifest("acme/kit", "bundle", []string{"acme/login", "acme/rb"}),
		planManifest("acme/login", "page", nil),
		planManifest("acme/rb", "remotebrowser", nil),
		planManifest("acme/hook", "script", nil),
	}
	listed := []string{"acme/kit", "acme/login", "acme/rb", "acme/hook"}
	srv := fakePlanRegistry(t, listed, manifests)
	for _, allow := range []bool{false, true} {
		name := "Box"
		if allow {
			name = "Open Box"
		}
		id, err := h.s.RegistryRepository.InsertRegistry(
			h.ctx, &database.Registry{Name: name, URL: srv.URL, InsecureTLS: true, AllowCodePackages: allow},
		)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := h.s.PlanInstallAll(h.ctx, h.session, id, "")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"acme/kit": "acme/rb", "acme/rb": "acme/rb", "acme/hook": "acme/hook"}
		for _, p := range plan.Packages {
			by, code := want[p.ID]
			switch {
			case allow || !code:
				if p.Blocked != "" {
					t.Fatalf("allow %v: %s is blocked: %s", allow, p.ID, p.Blocked)
				}
			case p.Blocked != installAllCode || strings.Join(p.BlockedBy, " ") != by:
				t.Fatalf("%s: blocked %q by %v", p.ID, p.Blocked, p.BlockedBy)
			}
		}
		if len(plan.Packages) != len(listed) {
			t.Fatalf("packages: %d", len(plan.Packages))
		}
	}
}

// TestPlanInstallAllStopsWhenUnreachable: when the Bait Box stops answering the
// plan fails, so packages are never reported as unreadable one by one.
func TestPlanInstallAllStopsWhenUnreachable(t *testing.T) {
	h := newRegFixture(t)
	inner := fakePlanRegistry(t, []string{"acme/a"}, []registry.Manifest{planManifest("acme/a", "page", nil)})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/packages/") {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		proxyTo(t, inner, w, r)
	}))
	t.Cleanup(srv.Close)
	id, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "Box", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.PlanInstallAll(h.ctx, h.session, id, ""); err == nil {
		t.Fatal("expected the plan to fail")
	}
}
