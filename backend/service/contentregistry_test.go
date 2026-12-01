package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/registry"
)

func TestIsDowngrade(t *testing.T) {
	cases := []struct {
		installed, latest string
		want              bool
	}{
		{"1.2.0", "1.1.9", true},
		{"1.2.0", "1.2.0", false},
		{"1.2.0", "1.3.0", false},
		{"2.0.0", "2.0.0-rc.1", true},
		{"dev", "1.0.0", false},
	}
	for _, c := range cases {
		if got := isDowngrade(c.installed, c.latest); got != c.want {
			t.Errorf("isDowngrade(%q, %q) = %v, want %v", c.installed, c.latest, got, c.want)
		}
	}
}

// TestResolveVersionsStopsWhenUnreachable: a registry that drops every
// connection is not asked again for the lookups not yet started.
func TestResolveVersionsStopsWhenUnreachable(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("no hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer srv.Close()
	ids := make([]string, 50)
	for i := range ids {
		ids[i] = "acme/p" + strconv.Itoa(i)
	}
	s := &ContentRegistry{}
	got := s.resolveVersions(context.Background(), registry.NewClient(srv.URL, "", true), ids)
	if len(got) != len(ids) {
		t.Fatalf("expected an entry per id, got %d", len(got))
	}
	for id, lk := range got {
		if lk.vr != nil {
			t.Fatalf("%s resolved against a failing registry", id)
		}
	}
	if n := hits.Load(); n > registryLookupConcurrency {
		t.Fatalf("expected at most %d lookups after the first failure, got %d", registryLookupConcurrency, n)
	}
}

// TestResolveVersionsKeepsGoingOnAnswers: a refused or missing package is an
// answer, not an outage, so every other package is still looked up and each
// keeps its own result.
func TestResolveVersionsKeepsGoingOnAnswers(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/acme/locked/"):
			w.WriteHeader(http.StatusForbidden)
		case strings.Contains(r.URL.Path, "/acme/gone/"):
			http.NotFound(w, r)
		case strings.Contains(r.URL.Path, "/acme/broken/"):
			w.WriteHeader(http.StatusBadGateway)
		default:
			_, _ = w.Write([]byte(`{"version":"1.0.0","contentHash":"aa","archiveSha":"bb"}`))
		}
	}))
	defer srv.Close()
	ids := []string{"acme/locked", "acme/gone", "acme/broken"}
	for i := 0; i < 20; i++ {
		ids = append(ids, "acme/ok"+strconv.Itoa(i))
	}
	s := &ContentRegistry{}
	got := s.resolveVersions(context.Background(), registry.NewClient(srv.URL, "", true), ids)
	if !errors.Is(got["acme/locked"].err, registry.ErrUnauthorized) {
		t.Fatalf("locked: %v", got["acme/locked"].err)
	}
	var se *registry.StatusError
	if !errors.As(got["acme/gone"].err, &se) || se.Code != http.StatusNotFound {
		t.Fatalf("gone: %v", got["acme/gone"].err)
	}
	if got["acme/broken"].vr != nil || got["acme/broken"].err == nil {
		t.Fatalf("broken: %+v", got["acme/broken"])
	}
	for _, id := range ids[3:] {
		if got[id].vr == nil || got[id].err != nil {
			t.Fatalf("%s not resolved: %v", id, got[id].err)
		}
	}
}

// TestResolutionForDefault checks the defaulting: an unspecified or unknown
// resolution falls back to keep so an unresolved conflict never silently
// destroys a local edit, and a specified valid value is returned as is.
func TestResolutionForDefault(t *testing.T) {
	cases := []struct {
		name        string
		resolutions map[string]string
		want        string
	}{
		{"nil map defaults to keep", nil, resolveKeep},
		{"missing key defaults to keep", map[string]string{"email:Other": resolveOverwrite}, resolveKeep},
		{"unknown value defaults to keep", map[string]string{"page:Login": "garbage"}, resolveKeep},
		{"explicit keep", map[string]string{"page:Login": resolveKeep}, resolveKeep},
		{"explicit overwrite", map[string]string{"page:Login": resolveOverwrite}, resolveOverwrite},
		{"explicit both", map[string]string{"page:Login": resolveBoth}, resolveBoth},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolutionFor(tc.resolutions, "page", "Login"); got != tc.want {
				t.Fatalf("resolutionFor = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRegistryErrorMapping(t *testing.T) {
	if got := connErrReason(registry.ErrUnauthorized); got != tokenRefusedMessage {
		t.Fatalf("connErrReason: %q", got)
	}
	err := registryError("could not fetch the package", registry.ErrUnauthorized)
	if err.Error() != tokenRefusedMessage {
		t.Fatalf("registryError: %v", err)
	}
	other := registryError("could not fetch the package", errors.New("boom"))
	if !strings.Contains(other.Error(), "boom") {
		t.Fatalf("registryError lost the cause: %v", other)
	}
	transport := func(msg string) error {
		return &neturl.Error{Op: "Get", URL: "https://box.example/api/v1/info", Err: errors.New(msg)}
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{transport("EOF"), "the connection failed"},
		{transport("read tcp 10.0.0.1:5555->10.0.0.2:443: connection reset by peer"), "the connection failed"},
		{transport("remote error: tls: handshake failure"), "TLS handshake failed"},
		{errors.New("unexpected EOF"), "the connection failed"},
		{registry.ErrUnexpectedAnswer, registry.ErrUnexpectedAnswer.Error()},
		{timeoutErr{}, "timed out"},
		{&registry.StatusError{What: "a lookup", Code: 502}, "the Bait Box answered a lookup with HTTP 502"},
	} {
		if got := connErrReason(c.err); got != c.want {
			t.Errorf("connErrReason(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// timeoutErr is a net.Error like the one a body read returns when the client
// timeout passes.
type timeoutErr struct{}

func (timeoutErr) Error() string {
	return "net/http: request canceled (Client.Timeout or context cancellation while reading body)"
}

func (timeoutErr) Timeout() bool { return true }

func (timeoutErr) Temporary() bool { return true }

// TestRegistryErrorHidesReaderText: a body read timeout, an early end of the
// body and a corrupt archive reach the user as short plain reasons.
func TestRegistryErrorHidesReaderText(t *testing.T) {
	var _ net.Error = timeoutErr{}
	for _, c := range []struct {
		err       error
		want, bad string
	}{
		{timeoutErr{}, "could not fetch the package: timed out", "Client.Timeout"},
		{
			fmt.Errorf("read body: %w", io.ErrUnexpectedEOF),
			"could not fetch the package: the connection failed", "read body",
		},
		{context.DeadlineExceeded, "could not fetch the package: timed out", "deadline"},
		{registry.ErrBadArchive, "could not fetch the package: the package archive could not be read", "gzip"},
		{registry.ErrBadManifest, "could not fetch the package: the package manifest could not be read", "invalid character"},
	} {
		got := registryError("could not fetch the package", c.err)
		if got.Error() != c.want || strings.Contains(got.Error(), c.bad) {
			t.Errorf("registryError(%v) = %q, want %q", c.err, got, c.want)
		}
		var ve errs.ValidationError
		if !errors.As(got, &ve) {
			t.Errorf("registryError(%v) is not a validation error", c.err)
		}
	}
}
