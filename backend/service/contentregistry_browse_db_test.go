package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/database"
)

// TestInspectRefusedDependencyIsNotBroken: a referenced package the token may
// not read is reported as refused with the token message, not as a package
// that no longer exists.
func TestInspectRefusedDependencyIsNotBroken(t *testing.T) {
	h := newRegFixture(t)
	pkgs := map[string]fakeArchive{
		"acme/ok": buildFakeArchive(t, "acme/ok", "page", nil, map[string]string{"README.md": "ok"}),
		"acme/bundle": buildFakeArchive(t, "acme/bundle", "bundle",
			[]string{"acme/ok", "acme/locked", "acme/gone"}, map[string]string{"README.md": "b"}),
	}
	srv := fakeDepRegistry(t, pkgs)
	id, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "Box", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.s.Inspect(h.ctx, h.session, id, "acme", "bundle")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.BrokenDependencies) != 1 || res.BrokenDependencies[0] != "acme/gone" {
		t.Fatalf("broken: %v", res.BrokenDependencies)
	}
	if len(res.RefusedDependencies) != 1 || res.RefusedDependencies[0] != "acme/locked" {
		t.Fatalf("refused: %v", res.RefusedDependencies)
	}
	if res.RefusedMessage != tokenRefusedMessage {
		t.Fatalf("refused message: %q", res.RefusedMessage)
	}
}

// TestInspectUnansweredDependencyIsNotBroken: a reference the Bait Box failed
// to answer for, by a server error or a dropped connection, is never reported
// as deleted. The inspect fails with a short reason instead.
func TestInspectUnansweredDependencyIsNotBroken(t *testing.T) {
	pkgs := map[string]fakeArchive{
		"acme/bundle": buildFakeArchive(t, "acme/bundle", "bundle",
			[]string{"acme/flaky", "acme/a", "acme/b", "acme/c", "acme/d", "acme/e"},
			map[string]string{"README.md": "b"}),
	}
	inner := fakeDepRegistry(t, pkgs)
	for _, c := range []struct {
		name, want string
		fail       func(w http.ResponseWriter)
	}{
		{"server error", "HTTP 502", func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }},
		{"dropped connection", "the connection failed", func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRegFixture(t)
			// every dependency lookup fails; the bundle itself is served.
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/api/v1/packages/acme/bundle/") {
					proxyTo(t, inner, w, r)
					return
				}
				c.fail(w)
			}))
			t.Cleanup(srv.Close)
			id, err := h.s.RegistryRepository.InsertRegistry(h.ctx, &database.Registry{
				Name: "Box", URL: srv.URL, InsecureTLS: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := h.s.Inspect(h.ctx, h.session, id, "acme", "bundle")
			if err == nil {
				t.Fatalf("expected the inspect to fail, broken %v", res.BrokenDependencies)
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "could not inspect package: ") || !strings.Contains(msg, c.want) {
				t.Fatalf("unexpected message: %q", msg)
			}
			if strings.Contains(msg, "/api/") || strings.Contains(msg, "no longer") {
				t.Fatalf("message leaks detail or reports a deletion: %q", msg)
			}
		})
	}
}

// proxyTo replays r against srv and copies the answer to w.
func proxyTo(t *testing.T, srv *httptest.Server, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	req, err := http.NewRequestWithContext(r.Context(), r.Method, srv.URL+r.URL.Path, nil)
	if err != nil {
		t.Error(err)
		return
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Error(err)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
