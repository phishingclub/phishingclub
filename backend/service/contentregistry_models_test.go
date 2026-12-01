package service

import (
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/model"
)

func TestSingleTokenNames(t *testing.T) {
	for raw, want := range map[string]string{"@@PROV@@": "PROV", " @@_X1@@ ": "_X1"} {
		if got, ok := singleToken(raw); !ok || got != want {
			t.Errorf("%q: got %q %v, want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{
		"@@@@", "@@prov@@", "@@A@@B@@", "@@ns/pick\x1fPROV@@", "@@PROV\n@@", "x@@PROV@@", "@@PROV@@x",
	} {
		if got, ok := singleToken(raw); ok {
			t.Errorf("%q: got %q, want no token", raw, got)
		}
	}
}

func cidrStrings(m *model.AllowDeny) []string {
	var out []string
	if nets, err := m.Cidrs.Get(); err == nil {
		for _, n := range nets {
			out = append(out, n.String())
		}
	}
	return out
}

// TestBuildAllowDenyModelSkipsBlankLines keeps blank lines out of the list.
func TestBuildAllowDenyModelSkipsBlankLines(t *testing.T) {
	m, err := buildAllowDenyModel("List", false, "\n10.0.0.0/8\n\n  \n", "", "", "", "")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if got := strings.Join(cidrStrings(m), ","); got != "10.0.0.0/8" {
		t.Fatalf("cidrs = %q", got)
	}
}
