package registry

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// TestManifestRejectsLoosePaths checks that entry paths with white space, hidden
// characters or case duplicates are refused instead of cleaned.
func TestManifestRejectsLoosePaths(t *testing.T) {
	sha := strings.Repeat("a", 64)
	for _, p := range []string{
		"assets/logo.png ",
		"assets/ logo.png",
		"assets/gnp.\u202egol",
		"assets/lo\u200bgo.png",
		"assets/\xff.png",
		"assets\\logo.png",
	} {
		e := []Entry{{Path: p, SHA256: sha}}
		m := &Manifest{ID: "acme/x", Type: "asset", Version: "1.0.0", Entries: e, ContentHash: ComputeContentHash(e)}
		if err := m.Validate(); err == nil {
			t.Errorf("entry %q accepted", p)
		}
	}
	e := []Entry{{Path: "assets/Logo.png", SHA256: sha}, {Path: "assets/logo.png", SHA256: sha}}
	m := &Manifest{ID: "acme/x", Type: "asset", Version: "1.0.0", Entries: e, ContentHash: ComputeContentHash(e)}
	if err := m.Validate(); err == nil {
		t.Fatal("entries that differ only by case accepted")
	}
}

func TestManifestValidate(t *testing.T) {
	good := func() *Manifest {
		e := []Entry{{Path: "content/a.html", SHA256: strings.Repeat("a", 64)}}
		return &Manifest{ID: "acme/x", Type: "page", Version: "1.2.3", Entries: e, ContentHash: ComputeContentHash(e)}
	}
	if err := good().Validate(); err != nil {
		t.Fatalf("good manifest rejected: %v", err)
	}
	def := "Prod"
	cases := map[string]func(m *Manifest){
		"type":     func(m *Manifest) { m.Type = "evil" },
		"version":  func(m *Manifest) { m.Version = "latest" },
		"abs path": func(m *Manifest) { m.Entries[0].Path = "/content/a.html" },
		"dotdot":   func(m *Manifest) { m.Entries[0].Path = "content/../a.html" },
		"unclean":  func(m *Manifest) { m.Entries[0].Path = "content//a.html" },
		"dot":      func(m *Manifest) { m.Entries[0].Path = "./content/a.html" },
		"dup":      func(m *Manifest) { m.Entries = append(m.Entries, m.Entries[0]) },
		"sha":      func(m *Manifest) { m.Entries[0].SHA256 = "zz" },
		"manifest": func(m *Manifest) { m.Entries[0].Path = ManifestFileName },
		"dup variable": func(m *Manifest) {
			m.Variables = []Variable{{Name: "PROV", Type: "string"}, {Name: "PROV", Type: "string"}}
		},
		"dup pick variable": func(m *Manifest) {
			m.Variables = []Variable{
				{Name: "PROV", Type: "string", Pick: "oauthProvider"},
				{Name: "PROV", Type: "string", Default: &def},
			}
		},
		"pick default": func(m *Manifest) {
			m.Variables = []Variable{{Name: "PROV", Type: "string", Pick: "oauthProvider", Default: &def}}
		},
		"deps": func(m *Manifest) {
			for i := 0; i <= maxDependencies; i++ {
				m.Dependencies = append(m.Dependencies, Dependency{ID: "acme/d" + strconv.Itoa(i), Range: "*"})
			}
		},
	}
	for name, edit := range cases {
		m := good()
		edit(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
	m := good()
	m.Entries[0].Path = "assets/a..b.png"
	if err := m.Validate(); err != nil {
		t.Errorf("double dot inside a segment rejected: %v", err)
	}
	m = good()
	m.Variables = []Variable{
		{Name: "PROV", Type: "string", Pick: "oauthProvider", Required: true},
		{Name: "SUBJECT", Type: "string", Default: &def},
	}
	if err := m.Validate(); err != nil {
		t.Errorf("distinct variables rejected: %v", err)
	}
}

func TestManifestVariableNames(t *testing.T) {
	good := func(name string) *Manifest {
		e := []Entry{{Path: "content/a.html", SHA256: strings.Repeat("a", 64)}}
		return &Manifest{
			ID: "acme/x", Type: "page", Version: "1.2.3", Entries: e, ContentHash: ComputeContentHash(e),
			Variables: []Variable{{Name: name, Type: "string"}},
		}
	}
	for _, name := range []string{"A", "_", "PROV", "SENDER_NAME_2", "_X", strings.Repeat("A", 64)} {
		if err := good(name).Validate(); err != nil {
			t.Errorf("%q rejected: %v", name, err)
		}
		if !ValidVariableName(name) {
			t.Errorf("ValidVariableName(%q) = false", name)
		}
	}
	for _, name := range []string{
		"", "prov", "Prov", "1PROV", "PRO-V", "PRO V", "PRO.V", "@@PROV@@", "PRO@@V",
		"ns/pick\x1fPROVIDER", "PROV\x1f", "PROV\n", "PROV\x00", "ÆBLE", strings.Repeat("A", 65),
	} {
		err := good(name).Validate()
		want := fmt.Sprintf("it declares the variable name %q, which is not valid", name)
		if err == nil || err.Error() != want {
			t.Errorf("%q: got %v, want %q", name, err, want)
		}
		if ValidVariableName(name) {
			t.Errorf("ValidVariableName(%q) = true", name)
		}
	}
}

func TestManifestVariableErrorsArePlain(t *testing.T) {
	def := "Prod"
	e := []Entry{{Path: "content/a.html", SHA256: strings.Repeat("a", 64)}}
	m := &Manifest{ID: "acme/x", Type: "page", Version: "1.2.3", Entries: e, ContentHash: ComputeContentHash(e)}
	m.Variables = []Variable{{Name: "PROV", Type: "string"}, {Name: "PROV", Type: "string"}}
	if err := m.Validate(); err == nil || err.Error() != `it declares the variable "PROV" more than once` {
		t.Errorf("duplicate: got %v", err)
	}
	m.Variables = []Variable{{Name: "PROV", Type: "string", Pick: "oauthProvider", Default: &def}}
	if err := m.Validate(); err == nil || err.Error() != `it gives the pick variable "PROV" a default value` {
		t.Errorf("pick default: got %v", err)
	}
}
