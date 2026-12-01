package model

import (
	"testing"
)

func TestNormalizeLanguageKey(t *testing.T) {
	cases := map[string]string{
		"Denmark":         "denmark",
		"  denmark ":      "denmark",
		"\u00a0Denmark\t": "denmark",
		"\ufeffDenmark":   "denmark",
		"DÄNEMARK":        "dänemark",
		// a decomposed umlaut is the same key as the composed one
		"Da\u0308nemark":    "dänemark",
		"Österreich":        "österreich",
		"ΣΟΦΟΣ":             "σοφος",
		"":                  "",
		"   ":               "",
		"Côte d'Ivoire":     "côte d'ivoire",
		"İstanbul":          "i\u0307stanbul",
		"Straße":            "straße",
		"DEPT / Sales":      "dept / sales",
		"\u3000tokyo\u3000": "tokyo",
	}
	for in, want := range cases {
		if got := NormalizeLanguageKey(in); got != want {
			t.Errorf("NormalizeLanguageKey(%q) = %q, want %q", in, got, want)
		}
	}
}
